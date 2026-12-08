package domain

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/tuna2134/osinfo-go/osinfo"
	"libvirt.org/libvirt-go-xml"
)

// Domain renders the resolved profile as a libvirt domain.
func (p *Profile) Domain() *libvirtxml.Domain {
	memoryMiB := (p.Memory + miB - 1) / miB

	domain := &libvirtxml.Domain{
		Type:          p.DomainType,
		Name:          p.Name,
		UUID:          p.UUID,
		Title:         p.OS.Name,
		Description:   fmt.Sprintf("%s (%s) generated from osinfo-db", p.OS.Name, p.OS.ID),
		Metadata:      &libvirtxml.DomainMetadata{XML: libosinfoMetadata(p.OS.ID)},
		Memory:        &libvirtxml.DomainMemory{Value: uint(memoryMiB), Unit: "MiB"},
		CurrentMemory: &libvirtxml.DomainCurrentMemory{Value: uint(memoryMiB), Unit: "MiB"},
		VCPU:          &libvirtxml.DomainVCPU{Value: uint(p.VCPUs), Placement: "static"},
		OS:            p.osElement(),
		Features:      p.featuresElement(),
		CPU:           p.cpuElement(),
		Clock:         p.clockElement(),
		OnPoweroff:    "destroy",
		OnReboot:      "restart",
		OnCrash:       "preserve",
		Devices:       p.devicesElement(),
	}
	return domain
}

// Generate loads nothing and simply resolves an OS and renders its domain XML.
// It is a convenience wrapper around New and XML for callers that do not need
// the resolved Profile.
func Generate(db *osinfo.DB, osQuery string, opts Options) (string, error) {
	profile, err := New(db, osQuery, opts)
	if err != nil {
		return "", err
	}
	return profile.XML()
}

// MarshalDocument renders the domain XML as bytes for callers that pass the
// document to libvirt (for example go-libvirt's DomainDefineXML).
func (p *Profile) MarshalDocument() ([]byte, error) {
	document, err := p.XML()
	if err != nil {
		return nil, err
	}
	return []byte(document), nil
}

// XML renders a complete domain XML document, including the XML declaration.
func (p *Profile) XML() (string, error) {
	body, err := p.Domain().Marshal()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(body)
	b.WriteString("\n")
	return b.String(), nil
}

func (p *Profile) osElement() *libvirtxml.DomainOS {
	osElement := &libvirtxml.DomainOS{
		Type: &libvirtxml.DomainOSType{
			Type:    "hvm",
			Arch:    p.Arch,
			Machine: p.Machine,
		},
	}
	if p.Firmware == FirmwareEFI {
		osElement.Firmware = FirmwareEFI
	}
	if p.SecureBoot {
		osElement.FirmwareInfo = &libvirtxml.DomainOSFirmwareInfo{
			Features: []libvirtxml.DomainOSFirmwareFeature{{
				Enabled: "yes",
				Name:    "secure-boot",
			}},
		}
	}
	if p.CDROM != "" {
		osElement.BootDevices = []libvirtxml.DomainBootDevice{
			{Dev: "cdrom"},
			{Dev: "hd"},
		}
	} else {
		osElement.BootDevices = []libvirtxml.DomainBootDevice{{Dev: "hd"}}
	}
	return osElement
}

// cpuElement maps the requested CPU model to libvirt's <cpu> element.  Named
// models use mode="custom" so the guest CPU stays identical across hosts,
// which is what migration friendly VPS platforms normally want.
func (p *Profile) cpuElement() *libvirtxml.DomainCPU {
	switch strings.ToLower(p.CPUModel) {
	case "host-passthrough", "host-model", "maximum":
		return &libvirtxml.DomainCPU{Mode: strings.ToLower(p.CPUModel)}
	}
	return &libvirtxml.DomainCPU{
		Mode:  "custom",
		Model: &libvirtxml.DomainCPUModel{Value: p.CPUModel},
	}
}

func (p *Profile) featuresElement() *libvirtxml.DomainFeatureList {
	features := &libvirtxml.DomainFeatureList{
		ACPI: &libvirtxml.DomainFeature{},
		APIC: &libvirtxml.DomainFeatureAPIC{},
	}
	if is32BitX86(p.Arch) {
		features.PAE = &libvirtxml.DomainFeature{}
	}
	// Hyper-V enlightenments only exist for Windows Vista/Server 2008 and
	// newer; enabling them for XP or 2000 confuses the guest.
	if isWindowsOS(p.OS) && versionMajor(p.OS) >= 6 {
		features.HyperV = hyperVFeatures()
	}
	if p.SecureBoot {
		features.SMM = &libvirtxml.DomainFeatureSMM{State: "on"}
	}
	return features
}

func hyperVFeatures() *libvirtxml.DomainFeatureHyperV {
	on := func() *libvirtxml.DomainFeatureState {
		return &libvirtxml.DomainFeatureState{State: "on"}
	}
	return &libvirtxml.DomainFeatureHyperV{
		Relaxed: on(),
		VAPIC:   on(),
		Spinlocks: &libvirtxml.DomainFeatureHyperVSpinlocks{
			DomainFeatureState: libvirtxml.DomainFeatureState{State: "on"},
			Retries:            8191,
		},
		VPIndex:         on(),
		Runtime:         on(),
		Synic:           on(),
		STimer:          &libvirtxml.DomainFeatureHyperVSTimer{DomainFeatureState: libvirtxml.DomainFeatureState{State: "on"}},
		Reset:           on(),
		Frequencies:     on(),
		ReEnlightenment: on(),
		TLBFlush:        on(),
		IPI:             on(),
	}
}

func (p *Profile) clockElement() *libvirtxml.DomainClock {
	clock := &libvirtxml.DomainClock{Offset: "utc"}
	if isWindowsOS(p.OS) {
		clock.Offset = "localtime"
	}
	clock.Timer = append(clock.Timer, libvirtxml.DomainTimer{Name: "rtc", TickPolicy: "catchup"})
	if isX86(p.Arch) {
		clock.Timer = append(clock.Timer,
			libvirtxml.DomainTimer{Name: "pit", TickPolicy: "delay"},
			libvirtxml.DomainTimer{Name: "hpet", Present: "no"},
		)
	}
	return clock
}

func (p *Profile) devicesElement() *libvirtxml.DomainDeviceList {
	devices := &libvirtxml.DomainDeviceList{Emulator: p.Emulator()}

	devices.Disks = append(devices.Disks, p.systemDisk())
	if p.CDROM != "" {
		devices.Disks = append(devices.Disks, p.cdromDisk())
	}

	// A virtio-serial controller is needed by the guest agent and by the
	// SPICE agent channel.
	if p.VirtioConsole {
		index := uint(0)
		devices.Controllers = append(devices.Controllers, libvirtxml.DomainController{
			Type:  "virtio-serial",
			Index: &index,
		})
	}
	if p.USBController != "" {
		index := uint(0)
		devices.Controllers = append(devices.Controllers, libvirtxml.DomainController{
			Type:  "usb",
			Index: &index,
			Model: p.USBController,
		})
	}

	for _, spec := range p.Interfaces {
		devices.Interfaces = append(devices.Interfaces, p.interfaceElement(spec))
	}

	if isLinuxLike(p.OS) {
		port := uint(0)
		devices.Serials = append(devices.Serials, libvirtxml.DomainSerial{
			Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}},
			Target: &libvirtxml.DomainSerialTarget{Port: &port},
		})
		devices.Consoles = append(devices.Consoles, libvirtxml.DomainConsole{
			Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}},
			Target: &libvirtxml.DomainConsoleTarget{Type: "serial", Port: &port},
		})
	}

	if p.VirtioConsole {
		devices.Channels = append(devices.Channels, guestAgentChannel())
		if p.Graphics == GraphicsSpice {
			devices.Channels = append(devices.Channels, spiceChannel())
		}
	}

	if p.Graphics != GraphicsNone {
		devices.Inputs = append(devices.Inputs, libvirtxml.DomainInput{Type: "tablet", Bus: "usb"})
	}

	if p.TPM {
		devices.TPMs = append(devices.TPMs, libvirtxml.DomainTPM{
			Model: "tpm-crb",
			Backend: &libvirtxml.DomainTPMBackend{
				Emulator: &libvirtxml.DomainTPMBackendEmulator{Version: "2.0"},
			},
		})
	}

	switch p.Graphics {
	case GraphicsSpice:
		devices.Graphics = append(devices.Graphics, libvirtxml.DomainGraphic{
			Spice: &libvirtxml.DomainGraphicSpice{AutoPort: "yes", Listen: "127.0.0.1"},
		})
	case GraphicsVNC:
		devices.Graphics = append(devices.Graphics, libvirtxml.DomainGraphic{
			VNC: &libvirtxml.DomainGraphicVNC{AutoPort: "yes", Listen: "127.0.0.1"},
		})
	}

	if p.SoundModel != "" {
		devices.Sounds = append(devices.Sounds, libvirtxml.DomainSound{Model: p.SoundModel})
	}
	if p.VideoModel != "" {
		devices.Videos = append(devices.Videos, libvirtxml.DomainVideo{
			Model: libvirtxml.DomainVideoModel{Type: p.VideoModel},
		})
	}
	if p.VirtioBalloon {
		devices.MemBalloon = &libvirtxml.DomainMemBalloon{Model: "virtio"}
	}
	if p.VirtioRNG {
		devices.RNGs = append(devices.RNGs, libvirtxml.DomainRNG{
			Model: "virtio",
			Backend: &libvirtxml.DomainRNGBackend{
				Random: &libvirtxml.DomainRNGBackendRandom{Device: "/dev/urandom"},
			},
		})
	}
	return devices
}

func (p *Profile) systemDisk() libvirtxml.DomainDisk {
	disk := libvirtxml.DomainDisk{
		Device: "disk",
		Source: &libvirtxml.DomainDiskSource{
			File: &libvirtxml.DomainDiskSourceFile{File: p.DiskPath},
		},
		Target: &libvirtxml.DomainDiskTarget{
			Dev: diskDeviceName(p.DiskBus, 0),
			Bus: p.DiskBus,
		},
	}
	driver := &libvirtxml.DomainDiskDriver{Name: "qemu", Type: p.DiskFormat}
	if p.DiskBus == "virtio" {
		driver.Discard = "unmap"
	}
	disk.Driver = driver
	return disk
}

func (p *Profile) cdromDisk() libvirtxml.DomainDisk {
	// The guest device name only has to be unique per bus.  IDE uses the
	// secondary channel, SATA starts at "sda" unless the system disk
	// already occupies it.
	index := 0
	switch {
	case p.CDROMBus == "ide":
		index = 2
	case p.DiskBus == p.CDROMBus:
		index = 1
	}
	return libvirtxml.DomainDisk{
		Device: "cdrom",
		Source: &libvirtxml.DomainDiskSource{
			File: &libvirtxml.DomainDiskSourceFile{File: p.CDROM},
		},
		Target: &libvirtxml.DomainDiskTarget{
			Dev: diskDeviceName(p.CDROMBus, index),
			Bus: p.CDROMBus,
		},
		ReadOnly: &libvirtxml.DomainDiskReadOnly{},
	}
}

func (p *Profile) interfaceElement(spec Interface) libvirtxml.DomainInterface {
	iface := libvirtxml.DomainInterface{
		MAC:   &libvirtxml.DomainInterfaceMAC{Address: spec.MAC},
		Model: &libvirtxml.DomainInterfaceModel{Type: spec.Model},
	}
	if spec.Bridge != "" {
		iface.Source = &libvirtxml.DomainInterfaceSource{
			Bridge: &libvirtxml.DomainInterfaceSourceBridge{Bridge: spec.Bridge},
		}
	} else {
		network := &libvirtxml.DomainInterfaceSourceNetwork{Network: spec.Network}
		if spec.PortGroup != "" {
			network.PortGroup = spec.PortGroup
		}
		iface.Source = &libvirtxml.DomainInterfaceSource{Network: network}
	}
	if spec.MTU > 0 {
		iface.MTU = &libvirtxml.DomainInterfaceMTU{Size: spec.MTU}
	}
	if len(spec.VLANs) > 0 {
		tags := make([]libvirtxml.DomainInterfaceVLanTag, 0, len(spec.VLANs))
		for _, id := range spec.VLANs {
			tags = append(tags, libvirtxml.DomainInterfaceVLanTag{ID: id})
		}
		iface.VLan = &libvirtxml.DomainInterfaceVLan{Tags: tags}
	}
	if spec.TargetDev != "" {
		iface.Target = &libvirtxml.DomainInterfaceTarget{Dev: spec.TargetDev}
	}
	if spec.LinkState != "" {
		iface.Link = &libvirtxml.DomainInterfaceLink{State: spec.LinkState}
	}
	if spec.Queues > 1 {
		// vhost-net multiqueue: one queue per vCPU is the usual setup.
		iface.Driver = &libvirtxml.DomainInterfaceDriver{Name: "vhost", Queues: spec.Queues}
	}
	if spec.Inbound != nil || spec.Outbound != nil {
		iface.Bandwidth = &libvirtxml.DomainInterfaceBandwidth{
			Inbound:  bandwidthParams(spec.Inbound),
			Outbound: bandwidthParams(spec.Outbound),
		}
	}
	return iface
}

func bandwidthParams(bandwidth *Bandwidth) *libvirtxml.DomainInterfaceBandwidthParams {
	if bandwidth == nil {
		return nil
	}
	params := &libvirtxml.DomainInterfaceBandwidthParams{}
	if bandwidth.Average > 0 {
		params.Average = uintPtr(bandwidth.Average)
	}
	if bandwidth.Peak > 0 {
		params.Peak = uintPtr(bandwidth.Peak)
	}
	if bandwidth.Burst > 0 {
		params.Burst = uintPtr(bandwidth.Burst)
	}
	return params
}

func uintPtr(value uint) *int {
	converted := int(value)
	return &converted
}

func guestAgentChannel() libvirtxml.DomainChannel {
	return libvirtxml.DomainChannel{
		Source: &libvirtxml.DomainChardevSource{UNIX: &libvirtxml.DomainChardevSourceUNIX{Mode: "bind"}},
		Target: &libvirtxml.DomainChannelTarget{
			VirtIO: &libvirtxml.DomainChannelTargetVirtIO{Name: "org.qemu.guest_agent.0"},
		},
	}
}

func spiceChannel() libvirtxml.DomainChannel {
	return libvirtxml.DomainChannel{
		Source: &libvirtxml.DomainChardevSource{SpiceVMC: &libvirtxml.DomainChardevSourceSpiceVMC{}},
		Target: &libvirtxml.DomainChannelTarget{
			VirtIO: &libvirtxml.DomainChannelTargetVirtIO{Name: "com.redhat.spice.0"},
		},
	}
}

// diskDeviceName maps a disk bus and index to the guest device name.
func diskDeviceName(bus string, index int) string {
	switch bus {
	case "virtio":
		return fmt.Sprintf("vd%c", 'a'+index)
	case "sata", "scsi", "usb":
		return fmt.Sprintf("sd%c", 'a'+index)
	case "ide":
		names := []string{"hda", "hdb", "hdc", "hdd"}
		return names[index%len(names)]
	default:
		return fmt.Sprintf("sd%c", 'a'+index)
	}
}

// libosinfoMetadata records the osinfo id in the domain metadata, which is
// what virt-install and libosinfo based tools use to recognise a guest.
func libosinfoMetadata(osID string) string {
	const xmlns = "http://libosinfo.org/xmlns/libvirt/domain/1.0"
	var buf bytes.Buffer
	buf.WriteString(`<libosinfo:libosinfo xmlns:libosinfo="`)
	buf.WriteString(xmlns)
	buf.WriteString(`"><libosinfo:os id="`)
	_ = xml.EscapeText(&buf, []byte(osID))
	buf.WriteString(`"/></libosinfo:libosinfo>`)
	return buf.String()
}

// Emulator returns the QEMU binary path override, if any.
func (p *Profile) Emulator() string {
	return strings.TrimSpace(p.opts.Emulator)
}
