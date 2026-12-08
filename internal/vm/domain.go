// Package vm renders libvirt domain XML for runner VMs (using osinfo-go and
// libvirt-go-xml) and wraps the libvirt-go domain lifecycle calls.
package vm

import (
	"encoding/xml"
	"fmt"

	"github.com/tuna2134/osinfo-go/domain"
	"github.com/tuna2134/osinfo-go/osinfo"
	"libvirt.org/libvirt-go-xml"
)

// Spec is everything needed to render one runner domain.
type Spec struct {
	Name       string
	UUID       string
	OSID       string
	Arch       string
	DomainType string
	Bridge     string
	Network    string
	NICModel   string
	MAC        string
	MTU        int

	MemoryBytes uint64
	VCPUs       int
	DiskBytes   uint64

	StoragePool string
	RootVolume  string
	SeedVolume  string

	// RootPath and SeedPath are the host paths of the libvirt storage
	// volumes.  They are referenced as file-backed disks so libvirt's
	// AppArmor profile includes the qcow2 backing chain (the base volume);
	// with <disk type='volume'> the backing file would not be allowed by the
	// per-domain profile on AppArmor-enabled hosts.
	RootPath string
	SeedPath string
}

// Built is a rendered domain together with the resolved osinfo profile (the
// profile exposes the recommended memory/CPU/disk sizes used for logging).
type Built struct {
	XML     string
	Profile *domain.Profile
}

// placeholder is a syntactically valid path used to make osinfo-go allocate
// the disk and CD-ROM devices; the sources are replaced with libvirt storage
// volumes when the domain is rendered.
const placeholder = "/dev/null"

// ResolveProfile resolves the OS profile with osinfo-go.  It is separate from
// Build because the caller needs the recommended disk size before it can
// create the resized storage volume.
func ResolveProfile(db *osinfo.DB, spec Spec) (*domain.Profile, error) {
	if db == nil {
		return nil, fmt.Errorf("vm: nil osinfo database")
	}
	if spec.Name == "" || spec.OSID == "" {
		return nil, fmt.Errorf("vm: name and OS id are required")
	}

	domainType := spec.DomainType
	if domainType == "" {
		domainType = "kvm"
	}

	opts := domain.Options{
		Name:       spec.Name,
		UUID:       spec.UUID,
		DomainType: domainType,
		Arch:       spec.Arch,
		Firmware:   domain.FirmwareBIOS,
		SecureBoot: "off",
		TPM:        "off",
		Memory:     spec.MemoryBytes,
		VCPUs:      spec.VCPUs,
		DiskSize:   spec.DiskBytes,
		DiskPath:   placeholder,
		DiskFormat: "qcow2",
		CDROM:      placeholder,
		Interfaces: []domain.Interface{nicSpec(spec)},
		Graphics:   domain.GraphicsNone,
		SoundModel: "none",
	}

	profile, err := domain.New(db, spec.OSID, opts)
	if err != nil {
		return nil, fmt.Errorf("vm: resolving %q with osinfo: %w", spec.OSID, err)
	}
	return profile, nil
}

// nicSpec picks the bridge when one is configured and falls back to the
// libvirt network.  osinfo-go rejects an interface that names both.
func nicSpec(spec Spec) domain.Interface {
	nic := domain.Interface{
		Model: spec.NICModel,
		MAC:   spec.MAC,
		MTU:   uint(spec.MTU),
	}
	if spec.Bridge != "" {
		nic.Bridge = spec.Bridge
	} else {
		nic.Network = spec.Network
	}
	return nic
}

// BuildProfile renders the domain XML from an already resolved profile.
//
// Both the root disk and the cloud-init seed are referenced as libvirt
// storage volumes, so libvirt owns their paths, permissions and backing
// chain.  A bridged NIC uses <interface type="bridge">; otherwise the
// configured libvirt network is used.
func BuildProfile(profile *domain.Profile, spec Spec) (Built, error) {
	if profile == nil {
		return Built{}, fmt.Errorf("vm: nil profile")
	}
	if spec.RootPath == "" || spec.SeedPath == "" {
		return Built{}, fmt.Errorf("vm: root and seed volume paths are required")
	}
	if spec.Bridge == "" && spec.Network == "" {
		return Built{}, fmt.Errorf("vm: either a bridge or a libvirt network is required")
	}

	dom := profile.Domain()
	if dom.Devices == nil || len(dom.Devices.Disks) < 2 {
		return Built{}, fmt.Errorf("vm: osinfo profile produced %d disks, want root disk + seed CD-ROM", len(dom.Devices.Disks))
	}

	// Root disk from the resized libvirt volume.
	root := &dom.Devices.Disks[0]
	root.Device = "disk"
	root.Source = &libvirtxml.DomainDiskSource{
		File: &libvirtxml.DomainDiskSourceFile{File: spec.RootPath},
	}

	// Cloud-init seed (NoCloud) from the uploaded ISO volume.  It is
	// attached as a read-only virtio disk instead of a SATA CD-ROM: the
	// Debian/Ubuntu "cloud" kernels deliberately ship without AHCI support,
	// so a SATA CD-ROM is invisible to the guest, while virtio-blk is
	// always available.  cloud-init's NoCloud datasource scans every block
	// device for the "cidata" label, so an ISO9660 virtio disk works.
	seed := &dom.Devices.Disks[1]
	seed.Device = "disk"
	seed.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"}
	seed.Source = &libvirtxml.DomainDiskSource{
		File: &libvirtxml.DomainDiskSourceFile{File: spec.SeedPath},
	}
	seed.Target = &libvirtxml.DomainDiskTarget{Dev: "vdb", Bus: "virtio"}
	seed.ReadOnly = &libvirtxml.DomainDiskReadOnly{}

	// Boot from the root disk; the seed is not bootable and probing it only
	// wastes boot time.
	dom.OS.BootDevices = []libvirtxml.DomainBootDevice{{Dev: "hd"}}
	dom.OnPoweroff = "destroy"
	dom.OnCrash = "destroy"
	dom.Description = fmt.Sprintf("gitea-actions-vm runner (os=%s, root-volume=%s, seed-volume=%s)",
		spec.OSID, spec.RootVolume, spec.SeedVolume)

	body, err := xml.MarshalIndent(dom, "", "  ")
	if err != nil {
		return Built{}, fmt.Errorf("vm: rendering domain XML: %w", err)
	}
	return Built{
		XML:     xml.Header + string(body) + "\n",
		Profile: profile,
	}, nil
}

// Build resolves the OS profile and renders the domain XML.
func Build(db *osinfo.DB, spec Spec) (Built, error) {
	profile, err := ResolveProfile(db, spec)
	if err != nil {
		return Built{}, err
	}
	return BuildProfile(profile, spec)
}
