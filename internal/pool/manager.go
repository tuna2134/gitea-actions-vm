package pool

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gitea-actions-vm/internal/boltstore"
	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/cloudinit"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/imagefetch"
	"gitea-actions-vm/internal/ipam"
	"gitea-actions-vm/internal/osdb"
	"gitea-actions-vm/internal/seed"
	"gitea-actions-vm/internal/storage"
	"gitea-actions-vm/internal/vm"

	"github.com/tuna2134/osinfo-go/osinfo"
)

// Manager owns the VM fleet: it provisions runner VMs for every catalog
// profile, reaps the ones that have finished their single job (the guest
// powers itself off after the ephemeral runner exits), and replaces them to
// keep each profile's pool size warm.
type Manager struct {
	cfg    *config.Config
	logger *slog.Logger

	store        *Store
	bolt         *boltstore.Store
	backend      *vm.Backend
	alloc        *ipam.Allocator
	catalog      *catalog.Store
	imageFetcher *imagefetch.Fetcher

	mu         sync.Mutex
	storage    *storage.Manager
	db         *osinfo.DB
	osinfoPath string
	prepared   bool
}

// New connects to libvirt and loads the persisted state and catalog.  Storage
// and the osinfo database are opened lazily by Create/Reconcile (or eagerly
// with Prepare), so read-only commands like `list` do not need them.
func New(cfg *config.Config, logger *slog.Logger) (*Manager, error) {
	if cfg == nil {
		return nil, errors.New("pool: nil config")
	}
	if logger == nil {
		logger = slog.Default()
	}
	var alloc *ipam.Allocator
	if cfg.IPCIDR != "" || cfg.IPRange != "" || cfg.IPGateway != "" {
		var err error
		alloc, err = ipam.NewAllocator(cfg.IPRange, cfg.IPCIDR, cfg.IPGateway, cfg.MACPrefix, cfg.IPExclude)
		if err != nil {
			return nil, fmt.Errorf("IP configuration: %w", err)
		}
	}
	bolt, err := boltstore.Open(cfg.DBFile)
	if err != nil {
		return nil, err
	}
	store, err := OpenStoreBolt(bolt, filepath.Join(cfg.StateDir, "state.json"))
	if err != nil {
		bolt.Close()
		return nil, err
	}
	fallback := catalog.DefaultFromConfig(cfg)
	cat, err := catalog.OpenBolt(bolt, cfg.CatalogFile, &fallback)
	if err != nil {
		bolt.Close()
		return nil, err
	}
	backend, err := vm.Connect(cfg.LibvirtURI)
	if err != nil {
		bolt.Close()
		return nil, err
	}

	return &Manager{
		cfg:          cfg,
		logger:       logger,
		store:        store,
		bolt:         bolt,
		backend:      backend,
		alloc:        alloc,
		catalog:      cat,
		imageFetcher: imagefetch.New(cfg.ImageCacheDir),
	}, nil
}

func runnerFromConfig(cfg *config.Config, arch string) *cloudinit.Runner {
	homeDir := cfg.RunnerWorkDir
	if cfg.RunnerUser == "root" {
		homeDir = "/root"
	}
	downloadURL := cfg.RunnerDownloadURL
	if downloadURL == "" {
		// The UI-managed Gitea settings do not populate the environment-backed
		// cfg.RunnerDownloadURL, so derive it from the guest architecture.
		if url, err := config.DefaultRunnerDownloadURL(cfg.RunnerVersion, arch); err == nil {
			downloadURL = url
		}
	}
	return &cloudinit.Runner{
		InstanceURL:       cfg.GiteaURL,
		RegistrationToken: cfg.RegistrationToken,
		Binary:            cfg.RunnerBinary,
		InstallDir:        cfg.RunnerInstallDir,
		DownloadURL:       downloadURL,
		SHA256:            cfg.RunnerSHA256,
		User:              cfg.RunnerUser,
		HomeDir:           homeDir,
		WorkDir:           cfg.RunnerWorkDir,
		Labels:            cfg.RunnerLabels,
		Timeout:           cfg.RunnerTimeout,
		Ephemeral:         cfg.RunnerEphemeral,
		Insecure:          cfg.RunnerInsecure,
		DisableCache:      cfg.RunnerDisableCache,
		ExtraArgs:         cfg.RunnerExtraArgs,
	}
}

// Gitea returns the effective Gitea connection settings: catalog values
// (managed by the UI) override the environment fallback field by field.
func (m *Manager) Gitea() catalog.Gitea {
	g := m.catalog.Snapshot().Gitea
	if g.URL == "" {
		g.URL = m.cfg.GiteaURL
	}
	if g.RegistrationToken == "" {
		g.RegistrationToken = m.cfg.RegistrationToken
	}
	if g.WebhookSecret == "" {
		g.WebhookSecret = m.cfg.GiteaWebhookSecret
	}
	if g.WebhookURL == "" {
		g.WebhookURL = m.cfg.WebhookPublicURL
	}
	return g
}

// WebhookURL returns the public webhook URL shown to Gitea: the UI-managed
// value, GAV_WEBHOOK_URL, or a URL derived from GAV_WEBHOOK_ADDR.
func (m *Manager) WebhookURL() string {
	if g := m.Gitea(); g.WebhookURL != "" {
		return g.WebhookURL
	}
	return m.cfg.WebhookURL()
}

// GiteaConfigured reports whether a VM can register a Gitea runner.
func (m *Manager) GiteaConfigured() bool {
	g := m.Gitea()
	return g.URL != "" && g.RegistrationToken != ""
}

// runnerFor builds the in-guest runner description for a profile's labels.
// It returns nil when the VM should stay idle (no Gitea configured, no
// labels, or job-script mode).
func (m *Manager) runnerFor(labels []string, arch string) *cloudinit.Runner {
	if m.cfg.JobEnabled() || len(labels) == 0 {
		return nil
	}
	g := m.Gitea()
	if g.URL == "" || g.RegistrationToken == "" {
		return nil
	}
	cfg := *m.cfg
	cfg.GiteaURL = g.URL
	cfg.RegistrationToken = g.RegistrationToken
	runner := runnerFromConfig(&cfg, arch)
	runner.Labels = append([]string(nil), labels...)
	return runner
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
	if m.bolt != nil {
		_ = m.bolt.Close()
		m.bolt = nil
	}
}

// Store exposes the state store for read-only commands.
func (m *Manager) Store() *Store { return m.store }

// Allocator exposes the IP pool for diagnostics.
func (m *Manager) Allocator() *ipam.Allocator { return m.alloc }

// UsableIPs returns the size of the global static IP pool (0 for DHCP-only
// configurations).
func (m *Manager) UsableIPs() int {
	if m.alloc == nil {
		return 0
	}
	return m.alloc.Usable()
}

// Catalog exposes the image/profile catalog.
func (m *Manager) Catalog() *catalog.Store { return m.catalog }

// Prepare opens the libvirt storage pool, loads the osinfo database and
// validates every catalog image.  It is safe to call repeatedly.
func (m *Manager) Prepare() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prepareLocked()
}

func (m *Manager) ensureImageLocked(ctx context.Context, image catalog.Image) (catalog.Image, error) {
	if image.Path != "" && fileExists(image.Path) {
		return image, nil
	}
	if image.URL == "" {
		return image, fmt.Errorf("image %q: path %q is missing and no url is configured", image.ID, image.Path)
	}
	if m.imageFetcher == nil {
		return image, errors.New("image cache is not configured")
	}
	path, err := m.imageFetcher.Download(ctx, image.URL)
	if err != nil {
		return image, fmt.Errorf("image %q: %w", image.ID, err)
	}
	image.Path = path
	if err := m.catalog.UpsertImage(image); err != nil {
		return image, fmt.Errorf("image %q: saving downloaded path: %w", image.ID, err)
	}
	m.logger.Info("downloaded catalog image", "image", image.ID, "url", image.URL, "path", path)
	return image, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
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
	cat := m.catalog.Snapshot()
	for _, image := range cat.Images {
		image, err = m.ensureImageLocked(context.Background(), image)
		if err != nil {
			return err
		}
		if _, err := db.Lookup(image.OSID); err != nil {
			return fmt.Errorf("image %q: OS %q not found in osinfo database %s: %w", image.ID, image.OSID, path, err)
		}
		if _, err := storage.InspectImage(image.Path); err != nil {
			return fmt.Errorf("image %q: %w", image.ID, err)
		}
	}
	for _, profile := range cat.Profiles {
		net, err := ResolveNetwork(m.cfg, profile)
		if err != nil {
			return fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		if net.DHCP {
			continue
		}
		alloc, err := net.Allocator(m.cfg.MACPrefix)
		if err != nil {
			return fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		if profile.PoolSize > alloc.Usable() {
			return fmt.Errorf("profile %q requests %d VMs but its IP range only has %d usable addresses", profile.Name, profile.PoolSize, alloc.Usable())
		}
	}
	m.db = db
	m.osinfoPath = path
	m.prepared = true
	m.logger.Info("storage ready",
		"pool", m.cfg.StoragePool,
		"dir", m.cfg.StorageDir,
		"osinfo_db", path,
		"images", len(cat.Images),
		"profiles", len(cat.Profiles),
	)
	for _, image := range cat.Images {
		m.logger.Info("catalog image", "id", image.ID, "os", image.OSID, "arch", image.Arch, "path", image.Path)
	}
	for _, profile := range cat.Profiles {
		m.logger.Info("catalog profile",
			"name", profile.Name,
			"labels", strings.Join(profile.Labels, ","),
			"image", profile.ImageID,
			"vcpus", profile.VCPUs,
			"memory_mb", profile.MemoryMB,
			"disk_gb", profile.DiskGB,
			"pool_size", profile.PoolSize,
		)
	}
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

// Create provisions one VM for the named profile.  An empty profile selects
// the first catalog profile.
func (m *Manager) Create(ctx context.Context, profileName string) (Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareLocked(); err != nil {
		return Instance{}, err
	}
	profile, err := m.selectProfileLocked(profileName)
	if err != nil {
		return Instance{}, err
	}
	return m.createLocked(ctx, profile, nil)
}

func (m *Manager) selectProfileLocked(name string) (catalog.Profile, error) {
	cat := m.catalog.Snapshot()
	if strings.TrimSpace(name) != "" {
		profile, ok := cat.Profile(strings.TrimSpace(name))
		if !ok {
			return catalog.Profile{}, fmt.Errorf("%w: profile %q", catalog.ErrNotFound, name)
		}
		return profile, nil
	}
	if len(cat.Profiles) == 0 {
		return catalog.Profile{}, errors.New("no profiles are configured; add one in the management UI")
	}
	return cat.Profiles[0], nil
}

func (m *Manager) createLocked(ctx context.Context, profile catalog.Profile, job *JobRequest) (Instance, error) {
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}

	cat := m.catalog.Snapshot()
	if cat.MaxVMs > 0 && len(m.store.List()) >= cat.MaxVMs {
		return Instance{}, fmt.Errorf("%w: max %d", ErrMaxVMs, cat.MaxVMs)
	}
	if job != nil && cat.Mode == catalog.ModeOnDemand && profile.PoolSize > 0 && m.profileCountLocked(profile.Name) >= profile.PoolSize {
		return Instance{}, fmt.Errorf("%w: profile %s allows %d", ErrProfileCapacity, profile.Name, profile.PoolSize)
	}
	image, ok := cat.Image(profile.ImageID)
	if !ok {
		return Instance{}, fmt.Errorf("profile %q references unknown image %q", profile.Name, profile.ImageID)
	}
	image, err := m.ensureImageLocked(ctx, image)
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
	net, err := ResolveNetwork(m.cfg, profile)
	if err != nil {
		return Instance{}, err
	}
	var (
		ip        netip.Addr
		mac       string
		address   string
		gateway   string
		prefixLen int
	)
	if net.DHCP {
		mac, err = ipam.MACFromSeed(m.cfg.MACPrefix, name)
		if err != nil {
			return Instance{}, err
		}
	} else {
		alloc, err := net.Allocator(m.cfg.MACPrefix)
		if err != nil {
			return Instance{}, err
		}
		ip, err = alloc.Allocate(m.usedIPsFor(net))
		if err != nil {
			return Instance{}, err
		}
		mac, err = alloc.MAC(ip)
		if err != nil {
			return Instance{}, err
		}
		address = alloc.AddressCIDR(ip)
		gateway = net.Gateway
		prefixLen = alloc.PrefixLen()
	}

	rootVolume := name + "-root.qcow2"
	seedVolume := name + "-seed.iso"

	arch := image.Arch
	if arch == "" {
		arch = m.cfg.ArchForOSInfo()
	}
	memoryMB := profile.MemoryMB
	if memoryMB == 0 {
		memoryMB = m.cfg.MemoryMB
	}
	vcpus := profile.VCPUs
	if vcpus == 0 {
		vcpus = m.cfg.VCPUs
	}
	diskGB := profile.DiskGB
	if diskGB == 0 {
		diskGB = m.cfg.DiskGB
	}

	spec := vm.Spec{
		Name:        name,
		UUID:        uuid,
		OSID:        image.OSID,
		Arch:        arch,
		DomainType:  m.cfg.DomainType,
		Bridge:      net.Bridge,
		Network:     net.Network,
		NICModel:    m.cfg.NICModel,
		MAC:         mac,
		MTU:         m.cfg.MTU,
		MemoryBytes: memoryMB << 20,
		VCPUs:       vcpus,
		DiskBytes:   diskGB << 30,
		StoragePool: m.cfg.StoragePool,
		RootVolume:  rootVolume,
		SeedVolume:  seedVolume,
	}

	osProfile, err := vm.ResolveProfile(m.db, spec)
	if err != nil {
		return Instance{}, err
	}
	diskBytes := osProfile.DiskSize
	if diskGB > 0 {
		diskBytes = diskGB << 30
		if diskBytes < osProfile.DiskSize {
			m.logger.Warn("configured disk is smaller than the osinfo recommendation",
				"vm", name, "configured", humanBytes(diskBytes), "osinfo", humanBytes(osProfile.DiskSize))
		}
	}

	base, err := m.storage.EnsureBase(image.Path, image.OSID, arch)
	if err != nil {
		return Instance{}, err
	}

	runner := m.runnerFor(profile.Labels, arch)
	packages := image.Packages
	if packages == nil {
		packages = m.cfg.CloudInitPackages
	}
	files, err := m.seedFiles(name, uuid, net, address, mac, runner, packages, image.Installers, image.PreInstallScript, image.SetupScript)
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
	built, err := vm.BuildProfile(osProfile, spec)
	if err != nil {
		m.deleteVolumes(seedVolumeInfo.Name, rootVolumeInfo.Name)
		return Instance{}, err
	}

	info, err := m.backend.DefineStart(built.XML)
	if err != nil {
		m.deleteVolumes(seedVolumeInfo.Name, rootVolumeInfo.Name)
		return Instance{}, fmt.Errorf("starting runner VM: %w", err)
	}

	ipString := ""
	if ip.IsValid() {
		ipString = ip.String()
	}
	inst := Instance{
		Name:       name,
		UUID:       info.UUID,
		IP:         ipString,
		MAC:        mac,
		PrefixLen:  prefixLen,
		Gateway:    gateway,
		DHCP:       net.DHCP,
		OSID:       image.OSID,
		JobID:      jobID(job),
		RunID:      runID(job),
		Repo:       repo(job),
		ImageID:    image.ID,
		Profile:    profile.Name,
		Bridge:     net.Bridge,
		Network:    net.Network,
		Labels:     append([]string(nil), profile.Labels...),
		VCPUs:      osProfile.VCPUs,
		MemoryMB:   osProfile.Memory >> 20,
		DiskGB:     diskBytes >> 30,
		Pool:       m.cfg.StoragePool,
		RootVolume: rootVolumeInfo.Name,
		SeedVolume: seedVolumeInfo.Name,
		CreatedAt:  time.Now().UTC(),
		Runner:     runner != nil,
	}
	if err := m.store.Add(inst); err != nil {
		_ = m.backend.DestroyAndUndefine(ctx, name, 0)
		m.deleteVolumes(seedVolumeInfo.Name, rootVolumeInfo.Name)
		return Instance{}, err
	}

	m.logger.Info("created runner VM",
		"vm", inst.Name,
		"profile", inst.Profile,
		"image", inst.ImageID,
		"ip", inst.IP,
		"mac", inst.MAC,
		"os", inst.OSID,
		"disk", humanBytes(diskBytes),
		"memory", humanBytes(osProfile.Memory),
		"vcpus", osProfile.VCPUs,
		"labels", strings.Join(inst.Labels, ","),
		"bridge", inst.Bridge,
		"network", inst.Network,
		"runner", inst.Runner,
	)
	return inst, nil
}

func (m *Manager) seedFiles(name, uuid string, net ProfileNetwork, address, mac string, runner *cloudinit.Runner, packages, installers []string, preInstallScript, setupScript string) (map[string][]byte, error) {
	opts := &cloudinit.Options{
		Hostname:         name,
		InstanceID:       "gav-" + uuid,
		SSHKeys:          m.cfg.SSHAuthorizedKeys,
		MAC:              mac,
		DHCP:             net.DHCP,
		Address:          address,
		Gateway:          net.Gateway,
		DNS:              net.DNS,
		MTU:              m.cfg.MTU,
		RunnerSudo:       m.cfg.RunnerSudo,
		DebugHold:        m.cfg.DebugHold,
		Packages:         packages,
		PackageUpdate:    m.cfg.CloudInitPackageUpdate,
		Installers:       installers,
		PreInstallScript: preInstallScript,
		SetupScript:      setupScript,
	}
	if m.cfg.JobEnabled() {
		opts.JobScript = m.cfg.JobScriptContent
	} else if runner != nil {
		opts.Runner = runner
	}
	return opts.Files()
}

// Reconcile reaps finished/expired VMs and creates replacements so that every
// profile has its PoolSize of VMs.  A failed reap is retried on the next tick
// instead of being forgotten, so the state file never leaks volumes silently.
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

	cat := m.catalog.Snapshot()
	counts := make(map[string]int, len(cat.Profiles))
	for _, inst := range m.store.List() {
		profile := inst.Profile
		if profile == "" {
			profile = "default"
		}
		counts[profile]++
	}

	switch cat.Mode {
	case catalog.ModePool:
		for _, profile := range cat.Profiles {
			for counts[profile.Name] < profile.PoolSize {
				if err := ctx.Err(); err != nil {
					return nil
				}
				if cat.MaxVMs > 0 && len(m.store.List()) >= cat.MaxVMs {
					return nil
				}
				net, err := ResolveNetwork(m.cfg, profile)
				if err != nil {
					m.logger.Error("could not resolve profile network", "profile", profile.Name, "error", err)
					break
				}
				if !net.DHCP {
					alloc, err := net.Allocator(m.cfg.MACPrefix)
					if err != nil {
						m.logger.Error("could not build profile IP pool", "profile", profile.Name, "error", err)
						break
					}
					if counts[profile.Name] >= alloc.Usable() {
						m.logger.Warn("profile IP range exhausted", "profile", profile.Name, "usable", alloc.Usable())
						break
					}
				}
				inst, err := m.createLocked(ctx, profile, nil)
				if err != nil {
					m.logger.Error("could not create runner VM", "profile", profile.Name, "error", err)
					break
				}
				counts[profile.Name]++
				m.logger.Info("pool replenished", "vm", inst.Name, "profile", profile.Name, "ip", inst.IP)
			}
		}
	default:
		m.processPendingLocked(ctx)
	}
	return nil
}

// RequestJob queues a queued Gitea job.  It returns quickly; Reconcile creates
// the VM on the next tick (or as soon as capacity allows).
func (m *Manager) RequestJob(ctx context.Context, request JobRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareLocked(); err != nil {
		return err
	}
	cat := m.catalog.Snapshot()
	if cat.Mode != catalog.ModeOnDemand {
		return ErrNotOnDemand
	}
	if request.ID == 0 {
		return errors.New("job id is required")
	}
	for _, inst := range m.store.List() {
		if inst.JobID == request.ID {
			return nil
		}
	}
	for _, pending := range m.store.Pending() {
		if pending.ID == request.ID {
			return nil
		}
	}
	if _, ok := matchProfile(cat.Profiles, request.Labels); !ok {
		return fmt.Errorf("%w: labels %s", ErrNoProfile, strings.Join(request.Labels, ","))
	}
	request.EnqueuedAt = time.Now().UTC()
	if err := m.store.AddPending(request); err != nil {
		return err
	}
	m.logger.Info("queued job for a new VM",
		"job_id", request.ID,
		"run_id", request.RunID,
		"repo", request.Repo,
		"labels", strings.Join(request.Labels, ","),
	)
	return nil
}

// CompleteJob removes any pending request and destroys the VM that ran the
// job.  It is safe to call for jobs without a VM.
func (m *Manager) CompleteJob(ctx context.Context, jobID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ensureStorageLocked(); err != nil {
		return err
	}

	if err := m.store.RemovePending(jobID); err != nil {
		return err
	}
	m.logger.Info("removed queued job", "job_id", jobID)

	for _, inst := range m.store.List() {
		if inst.JobID != jobID {
			continue
		}
		if err := m.backend.DestroyAndUndefine(ctx, inst.Name, m.cfg.ShutdownGrace); err != nil {
			return err
		}
		if err := m.cleanupInstance(inst); err != nil {
			return err
		}
		m.logger.Info("deleted VM for completed job", "job_id", jobID, "vm", inst.Name)
		return nil
	}
	return nil
}

// processPendingLocked creates VMs for queued jobs while capacity allows.
func (m *Manager) processPendingLocked(ctx context.Context) {
	pending := m.store.Pending()
	if len(pending) == 0 {
		return
	}
	cat := m.catalog.Snapshot()
	for _, request := range pending {
		if err := ctx.Err(); err != nil {
			return
		}
		// The job may already be running in a VM (e.g. after a restart).
		alreadyRunning := false
		for _, inst := range m.store.List() {
			if inst.JobID == request.ID {
				alreadyRunning = true
				break
			}
		}
		if alreadyRunning {
			_ = m.store.RemovePending(request.ID)
			continue
		}
		profile, ok := matchProfile(cat.Profiles, request.Labels)
		if !ok {
			m.logger.Warn("dropping queued job: no matching profile", "job_id", request.ID, "labels", strings.Join(request.Labels, ","))
			_ = m.store.RemovePending(request.ID)
			continue
		}
		if cat.MaxVMs > 0 && len(m.store.List()) >= cat.MaxVMs {
			return
		}
		if cat.Mode == catalog.ModeOnDemand && profile.PoolSize > 0 && m.profileCountLocked(profile.Name) >= profile.PoolSize {
			continue
		}
		job := request
		inst, err := m.createLocked(ctx, profile, &job)
		if err != nil {
			if errors.Is(err, ErrMaxVMs) || errors.Is(err, ErrProfileCapacity) {
				continue
			}
			m.logger.Error("could not create VM for queued job", "job_id", request.ID, "error", err)
			continue
		}
		if err := m.store.RemovePending(request.ID); err != nil {
			m.logger.Error("could not remove queued job", "job_id", request.ID, "error", err)
		}
		m.logger.Info("created on-demand VM for job",
			"vm", inst.Name,
			"job_id", request.ID,
			"profile", profile.Name,
			"labels", strings.Join(inst.Labels, ","),
		)
	}
}

// PendingJobs returns the queued job requests (for the API/UI).
func (m *Manager) PendingJobs() []JobRequest {
	return m.store.Pending()
}

func (m *Manager) profileCountLocked(name string) int {
	count := 0
	for _, inst := range m.store.List() {
		if inst.Profile == name {
			count++
		}
	}
	return count
}

func jobID(job *JobRequest) int64 {
	if job == nil {
		return 0
	}
	return job.ID
}

func runID(job *JobRequest) int64 {
	if job == nil {
		return 0
	}
	return job.RunID
}

func repo(job *JobRequest) string {
	if job == nil {
		return ""
	}
	return job.Repo
}

// matchProfile returns the first profile whose labels intersect the job's
// labels.  Gitea sends bare labels (ubuntu-24.04); profiles store the
// host-mode form (ubuntu-24.04:host).
func matchProfile(profiles []catalog.Profile, jobLabels []string) (catalog.Profile, bool) {
	wanted := make(map[string]struct{}, len(jobLabels))
	for _, label := range jobLabels {
		label = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(label), ":host")))
		if label != "" {
			wanted[label] = struct{}{}
		}
	}
	for _, profile := range profiles {
		for _, label := range profile.Labels {
			name := strings.ToLower(strings.TrimSuffix(label, ":host"))
			if _, ok := wanted[name]; ok {
				return profile, true
			}
		}
	}
	return catalog.Profile{}, false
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
			return fmt.Errorf("%w: %q", ErrInstanceNotFound, name)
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
	cat := m.catalog.Snapshot()
	attrs := []any{
		"network", m.cfg.NetworkDescription(),
		"ip_range", m.cfg.IPRange,
		"ip_cidr", m.cfg.IPCIDR,
		"gateway", m.cfg.IPGateway,
		"dns", strings.Join(m.cfg.DNS(), ","),
		"images", len(cat.Images),
		"profiles", len(cat.Profiles),
		"mode", cat.Mode,
		"max_vms", cat.MaxVMs,
		"max_lifetime", m.cfg.MaxLifetime.String(),
		"catalog", m.catalog.Path(),
	}
	if m.cfg.RunnerEnabled() {
		attrs = append(attrs,
			"gitea_url", m.cfg.GiteaURL,
			"runner_version", m.cfg.RunnerVersion,
		)
	}
	if m.cfg.JobEnabled() {
		attrs = append(attrs, "job_script", m.cfg.JobScript)
	}
	m.logger.Info("fleet configuration", attrs...)
	for _, profile := range cat.Profiles {
		m.logger.Info("profile",
			"name", profile.Name,
			"labels", strings.Join(profile.Labels, ","),
			"image", profile.ImageID,
			"pool_size", profile.PoolSize,
		)
	}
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
func RunnerFromConfig(cfg *config.Config, arch ...string) *cloudinit.Runner {
	guestArch := cfg.ArchForOSInfo()
	if len(arch) > 0 && arch[0] != "" {
		guestArch = arch[0]
	}
	return runnerFromConfig(cfg, guestArch)
}

// ErrInstanceNotFound is returned when a destroy request names a VM that is
// not managed by this controller.
var ErrInstanceNotFound = errors.New("instance not found")

// ErrMaxVMs is returned when GAV_MAX_VMS (or the catalog maxVms) is reached.
var ErrMaxVMs = errors.New("maximum number of VMs reached")

// ErrProfileCapacity is returned when an on-demand profile already has its
// per-profile concurrency limit of VMs.
var ErrProfileCapacity = errors.New("profile concurrency limit reached")

// ErrNoProfile is returned when a job's labels do not match any profile.
var ErrNoProfile = errors.New("no profile matches the job labels")

// ErrNotOnDemand is returned when a job webhook arrives in pool mode.
var ErrNotOnDemand = errors.New("job webhooks are only used in on-demand mode")

// JobRequest describes a queued Gitea Actions job that needs a VM.  VMs are
// created on demand and are associated with the job so a completion webhook
// can always delete them.
type JobRequest struct {
	ID         int64     `json:"id"`
	RunID      int64     `json:"runId,omitempty"`
	Repo       string    `json:"repo,omitempty"`
	Labels     []string  `json:"labels,omitempty"`
	EnqueuedAt time.Time `json:"enqueuedAt,omitempty"`
}

// Instances returns a snapshot of the managed instances.
func (m *Manager) Instances() []Instance {
	return m.store.List()
}
