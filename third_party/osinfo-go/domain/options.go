package domain

import "strings"

// Options control how a libvirt domain is derived from an osinfo entry.
// Zero values mean "let the osinfo database decide".
type Options struct {
	// Name is the libvirt domain name.  Defaults to the OS short id.
	Name string
	// DomainType is the libvirt hypervisor type ("kvm", "qemu", ...).
	// Defaults to "kvm".
	DomainType string
	// UUID is the libvirt domain UUID.  A random one is generated when empty.
	UUID string
	// Arch is the guest architecture.  Defaults to x86_64 when the OS
	// supports it.
	Arch string
	// CPUModel selects the guest CPU configuration: "host-passthrough"
	// (default), "host-model", "maximum", or a named model such as
	// "Skylake-Client" (emitted as mode="custom" with that model).
	CPUModel string
	// Machine is the machine type (pc, q35, virt, pseries, ...).
	Machine string
	// Firmware selects the firmware: "bios", "efi" or "auto".
	Firmware string
	// SecureBoot enables UEFI secure boot: "on", "off" or "auto".
	SecureBoot string
	// TPM adds an emulated TPM 2.0 device: "on", "off" or "auto".
	TPM string
	// Memory is the guest memory in bytes.
	Memory uint64
	// VCPUs is the number of virtual CPUs.
	VCPUs int
	// DiskPath is the path of the system disk image.
	DiskPath string
	// DiskSize is the system disk size in bytes.
	DiskSize uint64
	// DiskFormat is the system disk format ("qcow2", "raw", ...).
	DiskFormat string
	// CDROM is a path or URL of installation media.  No CD-ROM device is
	// added when empty.
	CDROM string
	// Interfaces describes the guest NICs.  When it is empty a single NIC is
	// created from Network, Bridge, NICModel and MAC.
	//
	// Set either Interfaces or Network/Bridge/MAC, not both.
	Interfaces []Interface
	// MAC is the MAC address of the primary interface.  When empty a stable
	// address is derived from the domain UUID, so re-defining a guest keeps
	// its address (DHCP reservations keep working).
	MAC string
	// Network is the libvirt network name (default "default").
	Network string
	// Bridge selects a bridge instead of a libvirt network.
	Bridge string
	// NICModel is the default guest NIC model, also used for interfaces
	// that do not specify their own model.
	NICModel string
	// VideoModel overrides the video model ("virtio", "qxl", "vga", ...).
	VideoModel string
	// Graphics selects the display: "spice", "vnc", "none" or "auto".
	Graphics string
	// SoundModel selects the sound model ("none" disables it).
	SoundModel string
	// Emulator overrides the QEMU binary path.
	Emulator string
	// NoVirtio avoids virtio devices even when the OS supports them.
	NoVirtio bool
}

// Interface describes one guest network interface.  Zero values are filled in
// from the OS definition and the domain UUID.
type Interface struct {
	// Network is a libvirt network name.  Defaults to "default" when neither
	// Network nor Bridge is set.
	Network string
	// Bridge is a host bridge name.  Mutually exclusive with Network.
	Bridge string
	// PortGroup selects a portgroup of a libvirt network.
	PortGroup string
	// Model overrides the NIC model (default: the OS default, usually virtio).
	Model string
	// MAC is the interface MAC address.  A stable address derived from the
	// domain UUID and the interface index is used when empty.
	MAC string
	// MTU sets the guest side MTU (0 leaves it to libvirt).
	MTU uint
	// VLANs adds 802.1Q tags (valid with bridge/direct interfaces).
	VLANs []uint
	// TargetDev requests a specific host tap device name.
	TargetDev string
	// LinkState is "up" or "down" (empty means libvirt's default).
	LinkState string
	// Queues enables vhost-net multiqueue (virtio only).  Values above 1
	// emit <driver name="vhost" queues="N"/>.
	Queues uint
	// Inbound and Outbound limit traffic in bytes per second (optional).
	Inbound  *Bandwidth
	Outbound *Bandwidth
}

// Bandwidth is a libvirt interface traffic shaping limit.  Average is
// mandatory when the struct is set; values are in bytes per second.
type Bandwidth struct {
	Average uint
	Peak    uint
	Burst   uint
}

// Firmware and graphics values accepted by Options.
const (
	FirmwareAuto = "auto"
	FirmwareBIOS = "bios"
	FirmwareEFI  = "efi"

	GraphicsAuto  = "auto"
	GraphicsSpice = "spice"
	GraphicsVNC   = "vnc"
	GraphicsNone  = "none"

	// Auto leaves the decision to the osinfo database.
	Auto = "auto"
)

func normaliseChoice(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// IsWindows reports whether the OS is a Microsoft Windows flavour.  The
// osinfo database uses several family names for different Windows eras.
func IsWindows(o interface {
	FamilyField() string
}) bool {
	return isWindowsFamily(o.FamilyField())
}

func isWindowsFamily(family string) bool {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "winnt", "win9x", "win16", "msdos", "dos":
		return true
	}
	return false
}
