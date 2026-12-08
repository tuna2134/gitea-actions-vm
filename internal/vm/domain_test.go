package vm

import (
	"encoding/xml"
	"strings"
	"testing"

	"github.com/tuna2134/osinfo-go/osinfo"
	"libvirt.org/libvirt-go-xml"
)

func testDB(t *testing.T) *osinfo.DB {
	t.Helper()
	db, err := osinfo.Load("testdata/osinfo-db")
	if err != nil {
		t.Fatalf("loading fixture osinfo database: %v", err)
	}
	return db
}

func baseSpec() Spec {
	return Spec{
		Name:        "gav-test",
		UUID:        "11111111-2222-4333-8444-555555555555",
		OSID:        "testos",
		Bridge:      "br0",
		MAC:         "52:54:00:a8:7a:96",
		StoragePool: "gav-pool",
		RootVolume:  "gav-test-root.qcow2",
		SeedVolume:  "gav-test-seed.iso",
		RootPath:    "/var/lib/libvirt/images/gav-test-root.qcow2",
		SeedPath:    "/var/lib/libvirt/images/gav-test-seed.iso",
	}
}

func TestBuildUsesStorageVolumesAndBridge(t *testing.T) {
	built, err := Build(testDB(t), baseSpec())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	var dom libvirtxml.Domain
	if err := xml.Unmarshal([]byte(built.XML), &dom); err != nil {
		t.Fatalf("parsing generated domain XML: %v\n%s", err, built.XML)
	}
	if dom.Type != "kvm" {
		t.Errorf("domain type = %q", dom.Type)
	}
	if dom.Devices == nil || len(dom.Devices.Disks) != 2 {
		t.Fatalf("generated %d disks, want 2", len(dom.Devices.Disks))
	}

	root := dom.Devices.Disks[0]
	if root.Device != "disk" || root.Source == nil || root.Source.File == nil {
		t.Fatalf("root disk is not a file-backed disk: %+v", root)
	}
	if root.Source.File.File != "/var/lib/libvirt/images/gav-test-root.qcow2" {
		t.Errorf("root path = %+v", root.Source.File)
	}
	if root.Driver == nil || root.Driver.Type != "qcow2" {
		t.Errorf("root driver = %+v", root.Driver)
	}

	seed := dom.Devices.Disks[1]
	if seed.Device != "disk" || seed.Source == nil || seed.Source.File == nil {
		t.Fatalf("seed is not a file-backed virtio disk: %+v", seed)
	}
	if seed.Target == nil || seed.Target.Dev != "vdb" || seed.Target.Bus != "virtio" {
		t.Errorf("seed target = %+v", seed.Target)
	}
	if seed.Source.File.File != "/var/lib/libvirt/images/gav-test-seed.iso" {
		t.Errorf("seed path = %+v", seed.Source.File)
	}
	if seed.ReadOnly == nil {
		t.Error("seed disk is not read-only")
	}

	if len(dom.Devices.Interfaces) != 1 {
		t.Fatalf("generated %d interfaces", len(dom.Devices.Interfaces))
	}
	iface := dom.Devices.Interfaces[0]
	if iface.Source == nil || iface.Source.Bridge == nil || iface.Source.Bridge.Bridge != "br0" {
		t.Errorf("interface is not bridged: %+v", iface.Source)
	}
	if iface.MAC == nil || iface.MAC.Address != "52:54:00:a8:7a:96" {
		t.Errorf("MAC = %+v", iface.MAC)
	}

	if len(dom.OS.BootDevices) != 1 || dom.OS.BootDevices[0].Dev != "hd" {
		t.Errorf("boot devices = %+v", dom.OS.BootDevices)
	}

	// Recommended osinfo resources are used when the caller does not
	// override them.
	if built.Profile.VCPUs != 2 || built.Profile.Memory != 2<<30 || built.Profile.DiskSize != 25<<30 {
		t.Errorf("profile resources = vcpus %d memory %d disk %d",
			built.Profile.VCPUs, built.Profile.Memory, built.Profile.DiskSize)
	}
	if dom.Memory == nil || dom.Memory.Value != 2048 || dom.Memory.Unit != "MiB" {
		t.Errorf("domain memory = %+v", dom.Memory)
	}
}

func TestBridgeWinsWhenNetworkIsAlsoSet(t *testing.T) {
	// The manager always fills in GAV_NETWORK (default "default"), so a
	// bridge configuration passes both values.  The bridge must win.
	spec := baseSpec()
	spec.Network = "default"
	built, err := Build(testDB(t), spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	var dom libvirtxml.Domain
	if err := xml.Unmarshal([]byte(built.XML), &dom); err != nil {
		t.Fatal(err)
	}
	iface := dom.Devices.Interfaces[0]
	if iface.Source == nil || iface.Source.Bridge == nil || iface.Source.Bridge.Bridge != "br0" {
		t.Fatalf("interface is not bridged: %+v", iface.Source)
	}
	if iface.Source.Network != nil {
		t.Fatalf("interface unexpectedly also has a network source: %+v", iface.Source)
	}
}

func TestBuildWithoutBridgeUsesLibvirtNetwork(t *testing.T) {
	spec := baseSpec()
	spec.Bridge = ""
	spec.Network = "runner-net"
	built, err := Build(testDB(t), spec)
	if err != nil {
		t.Fatal(err)
	}
	var dom libvirtxml.Domain
	if err := xml.Unmarshal([]byte(built.XML), &dom); err != nil {
		t.Fatal(err)
	}
	iface := dom.Devices.Interfaces[0]
	if iface.Source == nil || iface.Source.Network == nil || iface.Source.Network.Network != "runner-net" {
		t.Fatalf("interface is not attached to a libvirt network: %+v", iface.Source)
	}
}

func TestBuildHonoursOverrides(t *testing.T) {
	spec := baseSpec()
	spec.MemoryBytes = 4 << 30
	spec.VCPUs = 4
	spec.DiskBytes = 50 << 30
	built, err := Build(testDB(t), spec)
	if err != nil {
		t.Fatal(err)
	}
	if built.Profile.Memory != 4<<30 || built.Profile.VCPUs != 4 || built.Profile.DiskSize != 50<<30 {
		t.Fatalf("profile = %+v", built.Profile)
	}
}

func TestBuildRejectsMissingPaths(t *testing.T) {
	spec := baseSpec()
	spec.RootPath = ""
	if _, err := Build(testDB(t), spec); err == nil {
		t.Fatal("Build accepted an empty root path")
	}
}

func TestBuildRejectsUnknownOS(t *testing.T) {
	spec := baseSpec()
	spec.OSID = "does-not-exist"
	if _, err := Build(testDB(t), spec); err == nil || !strings.Contains(err.Error(), "osinfo") {
		t.Fatalf("Build error = %v", err)
	}
}
