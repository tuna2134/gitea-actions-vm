package pool

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"gitea-actions-vm/internal/cloudinit"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/ipam"
	"gitea-actions-vm/internal/osdb"
	"gitea-actions-vm/internal/seed"
	"gitea-actions-vm/internal/storage"
	"gitea-actions-vm/internal/vm"

	"github.com/tuna2134/osinfo-go/osinfo"
)

// Manager owns the VM fleet: it provisions runner VMs, reaps the ones that
// have finished their single job (the guest powers itself off after the
// ephemeral runner exits), and replaces them to keep GAV_POOL_SIZE warm.
type Manager struct {
	cfg    *config.Config
	logger *slog.Logger

	store   *Store
	backend *vm.Backend
	alloc   *ipam.Allocator

	runner *cloudinit.Runner

	mu         sync.Mutex
	storage    *storage.Manager
	db         *osinfo.DB
	osinfoPath string
	baseInfo   storage.ImageInfo
	prepared   bool
}

// New connects to libvirt and loads the persisted state.  Storage and the
// osinfo database are opened lazily by Create/Reconcile (or eagerly with
// Prepare), so read-only commands like `list` do not need them.
func New(cfg *config.Config, logger *slog.Logger) (*Manager, error) {
	if cfg == nil {
		return nil, errors.New("pool: nil config")
	}
	if logger == nil {
		logger = slog.Default()
	}
	alloc, err := ipam.NewAllocator(cfg.IPRange, cfg.IPCIDR, cfg.IPGateway, cfg.MACPrefix, cfg.IPExclude)
	if err != nil {
		return nil, fmt.Errorf("IP configuration: %w", err)
	}
	if cfg.PoolSize > alloc.Usable() {
		return nil, fmt.Errorf("GAV_POOL_SIZE=%d needs %d addresses but GAV_IP_RANGE %s only has %d usable",
			cfg.PoolSize, cfg.PoolSize, cfg.IPRange, alloc.Usable())
	}
	store, err := OpenStore(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	backend, err := vm.Connect(cfg.LibvirtURI)
	if err != nil {
		return nil, err
	}

	m := &Manager{
		cfg:     cfg,
		logger:  logger,
		store:   store,
		backend: backend,
		alloc:   alloc,
	}
	if cfg.RunnerEnabled() {
		m.runner = runnerFromConfig(cfg)
	}
	return m, nil
}

func runnerFromConfig(cfg *config.Config) *cloudinit.Runner {
	return &cloudinit.Runner{
		InstanceURL:       cfg.GiteaURL,
		RegistrationToken: cfg.RegistrationToken,
		Binary:            cfg.RunnerBinary,
		InstallDir:        cfg.RunnerInstallDir,
		DownloadURL:       cfg.RunnerDownloadURL,
		SHA256:            cfg.RunnerSHA256,
		User:              cfg.RunnerUser,
		HomeDir:           cfg.RunnerWorkDir,
		WorkDir:           cfg.RunnerWorkDir,
		Labels:            cfg.RunnerLabels,
		Timeout:           cfg.RunnerTimeout,
		Ephemeral:         cfg.RunnerEphemeral,
		Insecure:          cfg.RunnerInsecure,
		DisableCache:      cfg.RunnerDisableCache,
		ExtraArgs:         cfg.RunnerExtraArgs,
	}
}

// Close releases the libvirt connection and the storage pool handle.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.storage != nil {
		m.storage.Close()
		m.storage = nil
	}
	if m.backend != nil {
		m.backend.Close()
		m.backend = nil
	}
}

// Store exposes the state store for read-only commands.
func (m *Manager) Store() *Store { return m.store }

// Allocator exposes the IP pool for diagnostics.
func (m *Manager) Allocator() *ipam.Allocator { return m.alloc }

// Prepare opens the libvirt storage pool, loads the osinfo database and
// validates the base image.  It is safe to call repeatedly.
func (m *Manager) Prepare() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prepareLocked()
}

func (m *Manager) prepareLocked() error {
	if m.prepared {
		return nil
	}
	if err := m.ensureStorageLocked(); err != nil {
		return err
	}
	db, path, err := osdb.Load(m.cfg.OSInfoDB)
	if err != nil {
		return err
	}
	if _, err := db.Lookup(m.cfg.OSID); err != nil {
		return fmt.Errorf("OS %q not found in osinfo database %s: %w", m.cfg.OSID, path, err)
	}
	info, err := storage.InspectImage(m.cfg.BaseImage)
	if err != nil {
		return err
	}
	m.db = db
	m.osinfoPath = path
	m.baseInfo = info
	m.prepared = true
	m.logger.Info("storage ready",
		"pool", m.cfg.StoragePool,
		"dir", m.cfg.StorageDir,
		"osinfo_db", path,
		"base_image", m.cfg.BaseImage,
		"base_format", info.Format,
		"base_virtual_size", humanBytes(info.VirtualSize),
	)
	return nil
}

func (m *Manager) ensureStorageLocked() error {
	if m.storage != nil {
		return nil
	}
	st, err := storage.Open(m.backend.Conn(), m.cfg.StoragePool, m.cfg.StorageDir)
	if err != nil {
		return err
	}
	m.storage = st
	return nil
}

// Create provisions one runner VM immediately and returns it.  The VM has a
// cloud-init seed with a static IP address, and its single-purpose runner
// daemon powers the guest off when its one job has finished.
func (m *Manager) Create(ctx context.Context) (Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareLocked(); err != nil {
		return Instance{}, err
	}
	return m.createLocked(ctx)
}

func (m *Manager) createLocked(ctx context.Context) (Instance, error) {
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}

	ip, err := m.alloc.Allocate(m.usedIPs())
	if err != nil {
		return Instance{}, err
	}
	mac, err := m.alloc.MAC(ip)
	if err != nil {
		return Instance{}, err
	}
	name, err := m.uniqueName()
	if err != nil {
		return Instance{}, err
	}
	uuid, err := newUUID()
	if err != nil {
		return Instance{}, err
	}

	rootVolume := name + "-root.qcow2"
	seedVolume := name + "-seed.iso"

	spec := vm.Spec{
		Name:        name,
		UUID:        uuid,
		OSID:        m.cfg.OSID,
		Arch:        m.cfg.ArchForOSInfo(),
		DomainType:  m.cfg.DomainType,
		Bridge:      m.cfg.Bridge,
		Network:     m.cfg.Network,
		NICModel:    m.cfg.NICModel,
		MAC:         mac,
		MTU:         m.cfg.MTU,
		MemoryBytes: m.cfg.MemoryMB << 20,
		VCPUs:       m.cfg.VCPUs,
		DiskBytes:   m.cfg.DiskGB << 30,
		StoragePool: m.cfg.StoragePool,
		RootVolume:  rootVolume,
		SeedVolume:  seedVolume,
	}

	profile, err := vm.ResolveProfile(m.db, spec)
	if err != nil {
		return Instance{}, err
	}
	diskBytes := profile.DiskSize
	if m.cfg.DiskGB > 0 {
		diskBytes = m.cfg.DiskGB << 30
		if diskBytes < profile.DiskSize {
			m.logger.Warn("configured disk is smaller than the osinfo recommendation",
				"vm", name, "configured", humanBytes(diskBytes), "osinfo", humanBytes(profile.DiskSize))
		}
	}

	base, err := m.storage.EnsureBase(m.cfg.BaseImage, m.cfg.OSID, m.cfg.ArchForOSInfo())
	if err != nil {
		return Instance{}, err
	}

	files, err := m.seedFiles(name, uuid, ip, mac)
	if err != nil {
		return Instance{}, err
	}
	iso, err := seed.Build(files)
	if err != nil {
		return Instance{}, fmt.Errorf("building cloud-init seed: %w", err)
	}
	seedVolumeInfo, err := m.storage.UploadVolume(seedVolume, "raw", uint64(len(iso)), iso)
	if err != nil {
		return Instance{}, err
	}

	rootVolumeInfo, err := m.storage.CreateRootVolume(rootVolume, base, diskBytes)
	if err != nil {
		m.deleteVolumes(seedVolumeInfo.Name)
		return Instance{}, err
	}

	spec.RootPath = rootVolumeInfo.Path
	spec.SeedPath = seedVolumeInfo.Path
	built, err := vm.BuildProfile(profile, spec)
	if err != nil {
		m.deleteVolumes(seedVolumeInfo.Name, rootVolumeInfo.Name)
		return Instance{}, err
	}

	info, err := m.backend.DefineStart(built.XML)
	if err != nil {
		m.deleteVolumes(seedVolumeInfo.Name, rootVolumeInfo.Name)
		return Instance{}, fmt.Errorf("starting runner VM: %w", err)
	}

	inst := Instance{
		Name:       name,
		UUID:       info.UUID,
		IP:         ip.String(),
		MAC:        mac,
		PrefixLen:  m.alloc.PrefixLen(),
		Gateway:    m.cfg.IPGateway,
		OSID:       m.cfg.OSID,
		Pool:       m.cfg.StoragePool,
		RootVolume: rootVolumeInfo.Name,
		SeedVolume: seedVolumeInfo.Name,
		CreatedAt:  time.Now().UTC(),
		Runner:     m.runner != nil && !m.cfg.JobEnabled(),
	}
	if err := m.store.Add(inst); err != nil {
		_ = m.backend.DestroyAndUndefine(ctx, name, 0)
		m.deleteVolumes(seedVolumeInfo.Name, rootVolumeInfo.Name)
		return Instance{}, err
	}

	m.logger.Info("created runner VM",
		"vm", inst.Name,
		"ip", inst.IP,
		"mac", inst.MAC,
		"os", inst.OSID,
		"disk", humanBytes(diskBytes),
		"memory", humanBytes(profile.Memory),
		"vcpus", profile.VCPUs,
		"runner", inst.Runner,
		"root_volume", inst.RootVolume,
		"seed_volume", inst.SeedVolume,
	)
	return inst, nil
}

func (m *Manager) seedFiles(name, uuid string, ip netip.Addr, mac string) (map[string][]byte, error) {
	opts := &cloudinit.Options{
		Hostname:      name,
		InstanceID:    "gav-" + uuid,
		SSHKeys:       m.cfg.SSHAuthorizedKeys,
		MAC:           mac,
		Address:       m.alloc.AddressCIDR(ip),
		Gateway:       m.cfg.IPGateway,
		DNS:           m.cfg.DNS(),
		MTU:           m.cfg.MTU,
		RunnerSudo:    m.cfg.RunnerSudo,
		DebugHold:     m.cfg.DebugHold,
		Packages:      m.cfg.CloudInitPackages,
		PackageUpdate: m.cfg.CloudInitPackageUpdate,
	}
	if m.cfg.JobEnabled() {
		opts.JobScript = m.cfg.JobScriptContent
	} else if m.runner != nil {
		opts.Runner = m.runner
	}
	return opts.Files()
}

// Reconcile reaps finished/expired VMs and creates replacements up to
// GAV_POOL_SIZE.  A failed reap is retried on the next tick instead of being
// forgotten, so the state file never leaks volumes silently.
func (m *Manager) Reconcile(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareLocked(); err != nil {
		return err
	}

	for _, inst := range m.store.List() {
		state, err := m.backend.State(inst.Name)
		switch {
		case errors.Is(err, vm.ErrDomainNotFound):
			m.logger.Warn("domain disappeared, cleaning up its volumes", "vm", inst.Name)
			if err := m.cleanupInstance(inst); err != nil {
				m.logger.Error("cleanup failed", "vm", inst.Name, "error", err)
			}
			continue
		case err != nil:
			m.logger.Error("cannot query domain state", "vm", inst.Name, "error", err)
			continue
		}

		switch state {
		case vm.StateShutoff, vm.StateCrashed:
			m.logger.Info("reaping VM whose job finished", "vm", inst.Name, "state", string(state), "age", inst.AgeString())
			if err := m.reapLocked(ctx, inst); err != nil {
				m.logger.Error("reap failed", "vm", inst.Name, "error", err)
			}
			continue
		}

		if inst.Age() > m.cfg.MaxLifetime {
			m.logger.Warn("reaping VM that exceeded GAV_MAX_LIFETIME",
				"vm", inst.Name, "age", inst.AgeString(), "limit", m.cfg.MaxLifetime.String())
			if err := m.reapLocked(ctx, inst); err != nil {
				m.logger.Error("reap failed", "vm", inst.Name, "error", err)
			}
			continue
		}
	}

	for i := m.store.Len(); i < m.cfg.PoolSize; i++ {
		if err := ctx.Err(); err != nil {
			return nil
		}
		inst, err := m.createLocked(ctx)
		if err != nil {
			m.logger.Error("could not create runner VM", "error", err)
			break
		}
		m.logger.Info("pool replenished", "vm", inst.Name, "ip", inst.IP)
	}
	return nil
}

func (m *Manager) reapLocked(ctx context.Context, inst Instance) error {
	if err := m.backend.DestroyAndUndefine(ctx, inst.Name, m.cfg.ShutdownGrace); err != nil {
		return err
	}
	return m.cleanupInstance(inst)
}

// cleanupInstance deletes the VM's volumes and forgets it.  The domain must
// already be gone.
func (m *Manager) cleanupInstance(inst Instance) error {
	volumes := []string{inst.SeedVolume, inst.RootVolume}
	for _, name := range volumes {
		if strings.TrimSpace(name) == "" {
			continue
		}
		if err := m.storage.DeleteVolume(name); err != nil {
			return err
		}
	}
	return m.store.Remove(inst.Name)
}

func (m *Manager) deleteVolumes(names ...string) {
	if m.storage == nil {
		return
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if err := m.storage.DeleteVolume(name); err != nil {
			m.logger.Warn("could not delete volume", "volume", name, "error", err)
		}
	}
}

// Destroy stops a VM (ACPI shutdown with grace, then destroy), unregisters it
// and deletes its storage volumes.
func (m *Manager) Destroy(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ensureStorageLocked(); err != nil {
		return err
	}

	inst, tracked := m.store.Get(name)
	if !tracked {
		if _, err := m.backend.State(name); errors.Is(err, vm.ErrDomainNotFound) {
			return fmt.Errorf("VM %q is not managed by gitea-actions-vm", name)
		}
		return m.backend.DestroyAndUndefine(ctx, name, m.cfg.ShutdownGrace)
	}

	if err := m.backend.DestroyAndUndefine(ctx, name, m.cfg.ShutdownGrace); err != nil {
		return err
	}
	if err := m.cleanupInstance(inst); err != nil {
		return err
	}
	m.logger.Info("destroyed runner VM", "vm", name, "ip", inst.IP)
	return nil
}

// DestroyAll removes every managed VM.
func (m *Manager) DestroyAll(ctx context.Context) error {
	instances := m.store.List()
	var errs []string
	for _, inst := range instances {
		if err := m.Destroy(ctx, inst.Name); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", inst.Name, err))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Run reconciles until ctx is cancelled.  In-flight VMs are left running so a
// restart adopts them and their jobs can finish.
func (m *Manager) Run(ctx context.Context) error {
	if err := m.Prepare(); err != nil {
		return err
	}
	m.logger.Info("starting runner VM pool controller")
	m.logFleetSettings()

	ticker := time.NewTicker(m.cfg.ReconcileInterval)
	defer ticker.Stop()

	for {
		if err := m.Reconcile(ctx); err != nil {
			m.logger.Error("reconcile failed", "error", err)
		}
		select {
		case <-ctx.Done():
			m.logger.Info("stopping; leaving existing VMs running for adoption")
			return nil
		case <-ticker.C:
		}
	}
}

func (m *Manager) logFleetSettings() {
	attrs := []any{
		"pool_size", m.cfg.PoolSize,
		"network", m.cfg.NetworkDescription(),
		"ip_range", m.cfg.IPRange,
		"ip_cidr", m.cfg.IPCIDR,
		"gateway", m.cfg.IPGateway,
		"dns", strings.Join(m.cfg.DNS(), ","),
		"os", m.cfg.OSID,
		"max_lifetime", m.cfg.MaxLifetime.String(),
	}
	if m.runner != nil {
		attrs = append(attrs,
			"gitea_url", m.runner.InstanceURL,
			"runner_labels", strings.Join(m.runner.Labels, ","),
			"runner_version", m.cfg.RunnerVersion,
			"runner_ephemeral", m.runner.Ephemeral,
		)
	}
	if m.cfg.JobEnabled() {
		attrs = append(attrs, "job_script", m.cfg.JobScript)
	}
	m.logger.Info("fleet configuration", attrs...)
}

func (m *Manager) usedIPs() map[netip.Addr]struct{} {
	used := make(map[netip.Addr]struct{})
	for _, inst := range m.store.List() {
		addr, err := netip.ParseAddr(inst.IP)
		if err == nil {
			used[addr] = struct{}{}
		}
	}
	return used
}

func (m *Manager) uniqueName() (string, error) {
	known := make(map[string]struct{}, m.store.Len())
	for _, inst := range m.store.List() {
		known[inst.Name] = struct{}{}
	}
	for attempt := 0; attempt < 128; attempt++ {
		suffix, err := randomHex(4)
		if err != nil {
			return "", err
		}
		name := m.cfg.DomainPrefix + "-" + suffix
		if _, exists := known[name]; exists {
			continue
		}
		state, err := m.backend.State(name)
		if err == nil && state != vm.StateAbsent {
			continue
		}
		if err != nil && !errors.Is(err, vm.ErrDomainNotFound) {
			return "", err
		}
		return name, nil
	}
	return "", errors.New("could not generate a unique domain name")
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("reading randomness: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func newUUID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("reading randomness: %w", err)
	}
	buf[6] = (buf[6] & 0x0f) | 0x40 // version 4
	buf[8] = (buf[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16]), nil
}

func humanBytes(value uint64) string {
	const (
		kiB = 1024
		miB = kiB * 1024
		giB = miB * 1024
		tiB = giB * 1024
	)
	switch {
	case value >= tiB:
		return fmt.Sprintf("%.1fTiB", float64(value)/float64(tiB))
	case value >= giB:
		return fmt.Sprintf("%.1fGiB", float64(value)/float64(giB))
	case value >= miB:
		return fmt.Sprintf("%.0fMiB", float64(value)/float64(miB))
	case value >= kiB:
		return fmt.Sprintf("%.0fKiB", float64(value)/float64(kiB))
	}
	return fmt.Sprintf("%dB", value)
}

// InstanceState returns the live libvirt state of a managed VM.
func (m *Manager) InstanceState(name string) (vm.State, error) {
	return m.backend.State(name)
}

// NetworkExists reports whether the configured libvirt network exists.
func (m *Manager) NetworkExists(name string) (bool, error) {
	return m.backend.NetworkExists(name)
}

// RunnerFromConfig builds the in-guest runner description from the
// configuration.  It is exported so `render` can show exactly what the guest
// will run.
func RunnerFromConfig(cfg *config.Config) *cloudinit.Runner {
	return runnerFromConfig(cfg)
}
