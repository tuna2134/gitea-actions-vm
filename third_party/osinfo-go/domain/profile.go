package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/tuna2134/osinfo-go/osinfo"
)

const (
	// DefaultMemory is used when neither the user nor osinfo specify memory.
	DefaultMemory = 1 << 30 // 1 GiB
	// DefaultDiskSize is used when neither the user nor osinfo specify a
	// disk size.
	DefaultDiskSize = 10 << 30 // 10 GiB

	miB = 1 << 20
	giB = 1 << 30

	defaultImagesDir = "/var/lib/libvirt/images"
)

// Profile is the fully resolved description of a guest: osinfo data merged
// with the caller's Options.  Domain() turns it into libvirt XML.
type Profile struct {
	// OS is the osinfo entry the profile was derived from.
	OS *osinfo.OS

	Name       string
	UUID       string
	DomainType string
	Arch       string
	Machine    string
	Firmware   string // "bios" or "efi"
	// SecureBoot is true when UEFI secure boot is requested.
	SecureBoot bool
	// TPM is true when an emulated TPM 2.0 device is requested.
	TPM bool

	VCPUs    int
	Memory   uint64 // bytes
	DiskSize uint64 // bytes

	MAC string
	// Interfaces holds the resolved NICs (MACs, models and defaults filled
	// in).  The first entry also populates MAC for convenience.
	Interfaces []Interface
	CPUModel   string
	DiskPath   string
	DiskFormat string
	DiskBus    string
	CDROM      string
	CDROMBus   string

	NICModel   string
	VideoModel string
	SoundModel string
	Graphics   string // "spice", "vnc" or "none"

	VirtioNet     bool
	VirtioDisk    bool
	VirtioBalloon bool
	VirtioRNG     bool
	VirtioConsole bool
	VirtioGPU     bool

	// USBController is the USB controller model, or "" for the default.
	USBController string

	// Notes explains the decisions that were taken while resolving the
	// profile (for example when falling back to emulated devices).
	Notes []string

	opts Options
}

// New resolves an OS name against the database and applies the osinfo
// defaults.  It only fails for unknown OSes and invalid options.
func New(db *osinfo.DB, osQuery string, opts Options) (*Profile, error) {
	if db == nil {
		return nil, errors.New("domain: nil osinfo database")
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}
	entry, err := db.Lookup(osQuery)
	if err != nil {
		return nil, err
	}

	p := &Profile{OS: entry, opts: opts, Graphics: resolveGraphicsChoice(opts.Graphics)}
	p.resolveName()
	p.DomainType = strings.TrimSpace(opts.DomainType)
	if p.DomainType == "" {
		p.DomainType = "kvm"
	}
	uuid, err := resolveUUID(opts.UUID)
	if err != nil {
		return nil, err
	}
	p.UUID = uuid
	p.CPUModel = strings.TrimSpace(opts.CPUModel)
	if p.CPUModel == "" {
		p.CPUModel = "host-passthrough"
	}

	p.Arch = p.resolveArch()
	p.Firmware = p.resolveFirmware()
	p.SecureBoot = p.resolveSecureBoot()
	p.TPM = p.resolveTPM()
	p.Machine = p.resolveMachine()
	p.resolveResources()
	p.resolveStorage()
	p.resolveDevices()
	if err := p.resolveInterfaces(); err != nil {
		return nil, err
	}
	return p, nil
}

func (o *Options) validate() error {
	check := func(name, value string, allowed ...string) error {
		if value == "" {
			return nil
		}
		value = normaliseChoice(value)
		for _, candidate := range allowed {
			if value == candidate {
				return nil
			}
		}
		return fmt.Errorf("invalid %s %q (want one of: %s)", name, value, strings.Join(allowed, ", "))
	}
	if err := check("firmware", o.Firmware, Auto, FirmwareBIOS, FirmwareEFI); err != nil {
		return err
	}
	if err := check("graphics", o.Graphics, Auto, GraphicsSpice, GraphicsVNC, GraphicsNone); err != nil {
		return err
	}
	if err := check("secure boot", o.SecureBoot, Auto, "on", "off"); err != nil {
		return err
	}
	if err := check("tpm", o.TPM, Auto, "on", "off"); err != nil {
		return err
	}
	if o.VCPUs < 0 {
		return fmt.Errorf("invalid vcpu count %d", o.VCPUs)
	}
	if o.Memory > 1<<50 || o.DiskSize > 1<<50 {
		return errors.New("memory or disk size is unreasonably large")
	}
	return nil
}

func resolveGraphicsChoice(value string) string {
	switch normaliseChoice(value) {
	case "", Auto:
		return GraphicsSpice
	case GraphicsVNC:
		return GraphicsVNC
	case GraphicsNone:
		return GraphicsNone
	default:
		return GraphicsSpice
	}
}

func (p *Profile) note(format string, args ...any) {
	p.Notes = append(p.Notes, fmt.Sprintf(format, args...))
}

func (p *Profile) resolveName() {
	name := strings.TrimSpace(p.opts.Name)
	if name == "" {
		name = sanitizeName(p.OS.ShortID())
	}
	p.Name = name
}

func (p *Profile) resolveArch() string {
	if arch := strings.TrimSpace(p.opts.Arch); arch != "" {
		arch = osinfo.NormalizeArch(arch)
		if !p.OS.SupportsArch(arch) {
			p.note("arch: %s is not listed by osinfo for %s; generating anyway", arch, p.OS.ShortID())
		}
		return arch
	}
	arches := p.OS.Arches()
	if len(arches) == 0 {
		return "x86_64"
	}
	for _, preferred := range []string{"x86_64", "aarch64"} {
		for _, arch := range arches {
			if arch == preferred {
				return arch
			}
		}
	}
	return arches[0]
}

func (p *Profile) resolveFirmware() string {
	switch normaliseChoice(p.opts.Firmware) {
	case FirmwareEFI:
		if !p.OS.SupportsFirmwareType(p.Arch, FirmwareEFI) {
			p.note("firmware: EFI is not advertised by osinfo for %s; using it anyway", p.Arch)
		}
		return FirmwareEFI
	case FirmwareBIOS:
		if !p.OS.SupportsFirmwareType(p.Arch, FirmwareBIOS) {
			p.note("firmware: BIOS is marked unsupported by osinfo for %s; using it anyway", p.Arch)
		}
		return FirmwareBIOS
	}
	if p.OS.RequiresEFI(p.Arch) {
		p.note("firmware: EFI (osinfo marks BIOS unsupported for this OS)")
		return FirmwareEFI
	}
	return FirmwareBIOS
}

func (p *Profile) resolveSecureBoot() bool {
	switch normaliseChoice(p.opts.SecureBoot) {
	case "on":
		if p.Firmware != FirmwareEFI {
			p.note("secure boot: ignored because the guest does not use EFI")
			return false
		}
		return true
	case "off":
		return false
	}
	if p.Firmware == FirmwareEFI && isWindowsOS(p.OS) && versionMajor(p.OS) >= 11 {
		p.note("secure boot: enabled (required by Windows 11)")
		return true
	}
	return false
}

func (p *Profile) resolveTPM() bool {
	switch normaliseChoice(p.opts.TPM) {
	case "on":
		return true
	case "off":
		return false
	}
	if isWindowsOS(p.OS) && versionMajor(p.OS) >= 11 {
		p.note("tpm: emulated TPM 2.0 (required by Windows 11)")
		return true
	}
	return false
}

func (p *Profile) resolveMachine() string {
	if machine := strings.TrimSpace(p.opts.Machine); machine != "" {
		return machine
	}
	if isX86(p.Arch) {
		if p.OS.SupportsDeviceNamed("qemu-x86-q35") {
			p.note("machine: q35 (advertised by osinfo)")
			return "q35"
		}
		if isWindowsOS(p.OS) && versionMajor(p.OS) >= 10 {
			return "q35"
		}
		return "pc"
	}
	if machine := defaultMachine(p.Arch); machine != "" {
		p.note("machine: %s (default for %s)", machine, p.Arch)
		return machine
	}
	return ""
}

func (p *Profile) resolveResources() {
	minimum := p.OS.ResourcesFor(osinfo.Minimum, p.Arch)
	recommended := p.OS.ResourcesFor(osinfo.Recommended, p.Arch)

	// Memory: explicit option > recommended > minimum > fallback.
	memory := recommended.RAM
	source := "recommended"
	if memory == 0 {
		memory = minimum.RAM
		source = "minimum"
	}
	if p.opts.Memory > 0 {
		if minimum.RAM > 0 && p.opts.Memory < minimum.RAM {
			p.note("memory: %s is below the osinfo minimum of %s", humanBytes(p.opts.Memory), humanBytes(minimum.RAM))
		}
		memory = p.opts.Memory
	} else if memory == 0 {
		memory = DefaultMemory
		p.note("memory: %s (no osinfo resource data)", humanBytes(memory))
	} else {
		p.note("memory: %s (osinfo %s resources)", humanBytes(memory), source)
	}
	p.Memory = memory

	// vCPUs.
	vcpus := recommended.NCPUs
	source = "recommended"
	if vcpus == 0 {
		vcpus = minimum.NCPUs
		source = "minimum"
	}
	if p.opts.VCPUs > 0 {
		if minimum.NCPUs > 0 && p.opts.VCPUs < minimum.NCPUs {
			p.note("vcpus: %d is below the osinfo minimum of %d", p.opts.VCPUs, minimum.NCPUs)
		}
		vcpus = p.opts.VCPUs
	} else if vcpus == 0 {
		vcpus = 1
		p.note("vcpus: 1 (no osinfo resource data)")
	} else {
		p.note("vcpus: %d (osinfo %s resources)", vcpus, source)
	}
	p.VCPUs = vcpus

	// Disk size.
	diskSize := recommended.Storage
	source = "recommended"
	if diskSize == 0 {
		diskSize = minimum.Storage
		source = "minimum"
	}
	if p.opts.DiskSize > 0 {
		if minimum.Storage > 0 && p.opts.DiskSize < minimum.Storage {
			p.note("disk: %s is below the osinfo minimum of %s", humanBytes(p.opts.DiskSize), humanBytes(minimum.Storage))
		}
		diskSize = p.opts.DiskSize
	} else if diskSize == 0 {
		diskSize = DefaultDiskSize
		p.note("disk: %s (no osinfo resource data)", humanBytes(diskSize))
	} else {
		p.note("disk: %s (osinfo %s resources)", humanBytes(diskSize), source)
	}
	p.DiskSize = diskSize
}

func (p *Profile) resolveStorage() {
	p.DiskPath = strings.TrimSpace(p.opts.DiskPath)
	if p.DiskPath == "" {
		p.DiskPath = filepath.Join(defaultImagesDir, p.Name+".qcow2")
	}
	p.DiskFormat = strings.TrimSpace(p.opts.DiskFormat)
	if p.DiskFormat == "" {
		switch strings.ToLower(filepath.Ext(p.DiskPath)) {
		case ".qcow2":
			p.DiskFormat = "qcow2"
		case ".raw", ".img":
			p.DiskFormat = "raw"
		default:
			p.DiskFormat = "qcow2"
		}
	}
	p.CDROM = strings.TrimSpace(p.opts.CDROM)
	p.CDROMBus = "ide"
	if p.Machine == "q35" || !isX86(p.Arch) {
		p.CDROMBus = "sata"
	}
}

func (p *Profile) resolveDevices() {
	linux := isLinuxLike(p.OS)

	p.VirtioNet = !p.opts.NoVirtio && (p.OS.SupportsVirtio("net") || linux)
	p.VirtioDisk = !p.opts.NoVirtio && (p.OS.SupportsVirtio("block") || linux)
	p.VirtioBalloon = !p.opts.NoVirtio && (p.OS.SupportsVirtio("memory.balloon") || linux)
	p.VirtioRNG = !p.opts.NoVirtio && (p.OS.SupportsVirtio("rng") || linux)
	p.VirtioConsole = !p.opts.NoVirtio && (p.OS.SupportsVirtio("console") || linux)
	p.VirtioGPU = !p.opts.NoVirtio && p.OS.SupportsVirtio("video")

	p.resolveNIC()
	p.resolveDiskBus()
	p.resolveVideo()
	p.resolveSound()

	if p.OS.SupportsDeviceNamed("qemu-xhci") || p.OS.SupportsDeviceNamed("nec-xhci") {
		p.USBController = "qemu-xhci"
	}
}

func (p *Profile) resolveNIC() {
	if model := strings.TrimSpace(p.opts.NICModel); model != "" {
		p.NICModel = model
		return
	}
	if p.VirtioNet {
		p.NICModel = "virtio"
		return
	}
	for _, candidate := range []string{"e1000e", "e1000", "rtl8139", "pcnet"} {
		if p.OS.SupportsDeviceNamed(candidate) {
			p.NICModel = candidate
			p.note("network: %s model (virtio-net is not advertised by osinfo)", candidate)
			return
		}
	}
	p.NICModel = "e1000"
	p.note("network: e1000 model (virtio-net is not advertised by osinfo)")
}

func (p *Profile) resolveDiskBus() {
	switch {
	case p.VirtioDisk:
		p.DiskBus = "virtio"
	case p.Machine == "q35" || !isX86(p.Arch):
		p.DiskBus = "sata"
	default:
		p.DiskBus = "ide"
	}
	if !p.VirtioDisk {
		p.note("disk: %s bus (virtio-block is not advertised by osinfo)", p.DiskBus)
	}
}

func (p *Profile) resolveVideo() {
	if p.Graphics == GraphicsNone {
		p.VideoModel = ""
		return
	}
	if model := strings.TrimSpace(p.opts.VideoModel); model != "" {
		p.VideoModel = model
		return
	}
	switch {
	case p.OS.SupportsDeviceNamed("qxl"):
		p.VideoModel = "qxl"
	case p.VirtioGPU:
		p.VideoModel = "virtio"
	default:
		p.VideoModel = "vga"
	}
}

func (p *Profile) resolveSound() {
	switch model := normaliseChoice(p.opts.SoundModel); model {
	case "none":
		p.SoundModel = ""
	case "":
		for _, candidate := range []string{"ich9-hda", "ich9", "ac97", "ich6", "es1370"} {
			if !p.OS.SupportsDeviceNamed(candidate) {
				continue
			}
			if candidate == "ich9-hda" || candidate == "ich9" {
				p.SoundModel = "ich9"
			} else {
				p.SoundModel = candidate
			}
			return
		}
	default:
		p.SoundModel = model
	}
}

// resolveInterfaces expands Options.Interfaces (or the single-NIC shorthand)
// into fully specified interfaces.  MAC addresses are derived from the domain
// UUID and the interface index, so re-defining a guest keeps its addresses,
// unlike libvirt's random default.
func (p *Profile) resolveInterfaces() error {
	if len(p.opts.Interfaces) > 0 {
		if p.opts.Network != "" || p.opts.Bridge != "" || p.opts.MAC != "" {
			return errors.New("domain: set either Interfaces or Network/Bridge/MAC, not both")
		}
	}
	specs := p.opts.Interfaces
	if len(specs) == 0 {
		specs = []Interface{{
			Network: p.opts.Network,
			Bridge:  p.opts.Bridge,
			Model:   p.opts.NICModel,
			MAC:     p.opts.MAC,
		}}
	}

	resolved := make([]Interface, 0, len(specs))
	seenMAC := map[string]int{}
	for index, spec := range specs {
		if spec.Network != "" && spec.Bridge != "" {
			return fmt.Errorf("domain: interface %d sets both network and bridge", index)
		}
		if spec.Network == "" && spec.Bridge == "" {
			spec.Network = "default"
		}
		if spec.Model == "" {
			spec.Model = p.NICModel
		}
		spec.Model = strings.ToLower(spec.Model)

		if spec.MAC == "" {
			spec.MAC = macFromUUID(p.UUID, index)
		} else {
			mac, err := normalizeMAC(spec.MAC)
			if err != nil {
				return fmt.Errorf("domain: interface %d: %w", index, err)
			}
			spec.MAC = mac
		}
		if other, exists := seenMAC[spec.MAC]; exists {
			return fmt.Errorf("domain: interfaces %d and %d use the same MAC address %s", other, index, spec.MAC)
		}
		seenMAC[spec.MAC] = index

		if spec.LinkState != "" {
			state := strings.ToLower(strings.TrimSpace(spec.LinkState))
			if state != "up" && state != "down" {
				return fmt.Errorf("domain: interface %d: invalid link state %q (want up or down)", index, spec.LinkState)
			}
			spec.LinkState = state
		}
		for _, vlan := range spec.VLANs {
			if vlan > 4094 {
				return fmt.Errorf("domain: interface %d: invalid VLAN id %d", index, vlan)
			}
		}
		if spec.Queues > 0 && spec.Model != "virtio" {
			return fmt.Errorf("domain: interface %d: multiqueue requires the virtio model, not %q", index, spec.Model)
		}
		if err := validateBandwidth(spec.Inbound); err != nil {
			return fmt.Errorf("domain: interface %d inbound bandwidth: %w", index, err)
		}
		if err := validateBandwidth(spec.Outbound); err != nil {
			return fmt.Errorf("domain: interface %d outbound bandwidth: %w", index, err)
		}
		resolved = append(resolved, spec)
	}

	p.Interfaces = resolved
	p.MAC = resolved[0].MAC
	return nil
}

// macFromUUID derives a unicast, locally administered MAC address in QEMU's
// 52:54:00 range.  The interface index is mixed in so that guests with
// several NICs get distinct, stable addresses.
func macFromUUID(uuid string, index int) string {
	seed := strings.ToLower(strings.TrimSpace(uuid))
	if index > 0 {
		seed = fmt.Sprintf("%s:%d", seed, index)
	}
	sum := sha256.Sum256([]byte(seed))
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", sum[0], sum[1], sum[2])
}

const maxBandwidthValue = 1<<31 - 1

func validateBandwidth(bandwidth *Bandwidth) error {
	if bandwidth == nil {
		return nil
	}
	if bandwidth.Average == 0 {
		return errors.New("average is required")
	}
	for name, value := range map[string]uint{
		"average": bandwidth.Average,
		"peak":    bandwidth.Peak,
		"burst":   bandwidth.Burst,
	} {
		if value > maxBandwidthValue {
			return fmt.Errorf("%s value %d is too large", name, value)
		}
	}
	return nil
}

func normalizeMAC(value string) (string, error) {
	cleaned := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(value), "-", ":"))
	parts := strings.Split(cleaned, ":")
	if len(parts) != 6 {
		return "", fmt.Errorf("invalid MAC address %q (want 6 colon separated octets)", value)
	}
	for _, part := range parts {
		if len(part) != 2 {
			return "", fmt.Errorf("invalid MAC address %q", value)
		}
		if _, err := hex.DecodeString(part); err != nil {
			return "", fmt.Errorf("invalid MAC address %q", value)
		}
	}
	return cleaned, nil
}

func resolveUUID(uuid string) (string, error) {
	if uuid = strings.TrimSpace(uuid); uuid != "" {
		return uuid, nil
	}
	return newUUID()
}

func newUUID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generating UUID: %w", err)
	}
	raw[6] = (raw[6] & 0x0f) | 0x40 // version 4
	raw[8] = (raw[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16]), nil
}

func sanitizeName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == ':':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "guest"
	}
	return out
}
