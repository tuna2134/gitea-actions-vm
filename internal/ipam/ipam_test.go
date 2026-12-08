package ipam

import (
	"net/netip"
	"strings"
	"testing"
)

func mustAllocator(t *testing.T, ipRange, cidr, gateway, macPrefix string, excludes []string) *Allocator {
	t.Helper()
	alloc, err := NewAllocator(ipRange, cidr, gateway, macPrefix, excludes)
	if err != nil {
		t.Fatalf("NewAllocator: %v", err)
	}
	return alloc
}

func TestAllocateSkipsUsedAndReserved(t *testing.T) {
	alloc := mustAllocator(t, "192.168.122.100-192.168.122.105", "192.168.122.0/24", "192.168.122.1", "52:54:00", nil)

	used := map[netip.Addr]struct{}{
		netip.MustParseAddr("192.168.122.100"): {},
		netip.MustParseAddr("192.168.122.101"): {},
	}
	ip, err := alloc.Allocate(used)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if ip.String() != "192.168.122.102" {
		t.Fatalf("Allocate() = %s, want 192.168.122.102", ip)
	}

	// Exhaust the pool.
	for _, last := range []string{"102", "103", "104", "105"} {
		used[netip.MustParseAddr("192.168.122."+last)] = struct{}{}
	}
	if _, err := alloc.Allocate(used); err == nil {
		t.Fatal("Allocate succeeded on an exhausted pool")
	}
}

func TestExcludedAddressesAndGatewayAreNeverHandedOut(t *testing.T) {
	alloc := mustAllocator(t, "192.168.122.2-192.168.122.5", "192.168.122.0/24", "192.168.122.1", "52:54:00",
		[]string{"192.168.122.2", "192.168.122.4"})

	first, err := alloc.Allocate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.String() != "192.168.122.3" {
		t.Fatalf("first allocation = %s, want 192.168.122.3", first)
	}
	second, err := alloc.Allocate(map[netip.Addr]struct{}{first: {}})
	if err != nil {
		t.Fatal(err)
	}
	if second.String() != "192.168.122.5" {
		t.Fatalf("second allocation = %s, want 192.168.122.5", second)
	}
	if _, err := alloc.Allocate(map[netip.Addr]struct{}{first: {}, second: {}}); err == nil {
		t.Fatal("allocated an excluded address")
	}
}

func TestCIDRRangeExcludesNetworkBroadcastAndGateway(t *testing.T) {
	alloc := mustAllocator(t, "192.168.122.0/24", "192.168.122.0/24", "192.168.122.1", "52:54:00", nil)
	if got := alloc.Usable(); got != 253 {
		t.Fatalf("Usable() = %d, want 253", got)
	}
	if alloc.Size() != 254 {
		t.Fatalf("Size() = %d, want 254", alloc.Size())
	}
	ip, err := alloc.Allocate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if ip.String() != "192.168.122.2" {
		t.Fatalf("first allocation = %s, want 192.168.122.2", ip)
	}
}

func TestMACIsDerivedFromAddress(t *testing.T) {
	alloc := mustAllocator(t, "192.168.122.100-192.168.122.110", "192.168.122.0/24", "192.168.122.1", "52:54:00", nil)
	mac, err := alloc.MAC(netip.MustParseAddr("192.168.122.102"))
	if err != nil {
		t.Fatal(err)
	}
	if mac != "52:54:00:a8:7a:66" {
		t.Fatalf("MAC() = %s, want 52:54:00:a8:7a:66", mac)
	}

	seen := map[string]bool{}
	for i := 100; i <= 110; i++ {
		addr := netip.MustParseAddr("192.168.122." + itoa(i))
		mac, err := alloc.MAC(addr)
		if err != nil {
			t.Fatal(err)
		}
		if seen[mac] {
			t.Fatalf("duplicate MAC %s for %s", mac, addr)
		}
		seen[mac] = true
	}
}

func TestCustomMACPrefixIsLocallyAdministered(t *testing.T) {
	alloc := mustAllocator(t, "10.0.0.10-10.0.0.20", "10.0.0.0/24", "10.0.0.1", "02:00:00", nil)
	mac, err := alloc.MAC(netip.MustParseAddr("10.0.0.10"))
	if err != nil {
		t.Fatal(err)
	}
	if mac != "02:00:00:00:00:0a" {
		t.Fatalf("MAC() = %s", mac)
	}
}

func TestInvalidConfigurationsAreRejected(t *testing.T) {
	cases := []struct {
		name                   string
		ipRange, cidr, gateway string
		macPrefix              string
		excludes               []string
	}{
		{name: "range after end", ipRange: "10.0.0.20-10.0.0.10", cidr: "10.0.0.0/24", gateway: "10.0.0.1", macPrefix: "52:54:00"},
		{name: "range outside cidr", ipRange: "10.1.0.10-10.1.0.20", cidr: "10.0.0.0/24", gateway: "10.0.0.1", macPrefix: "52:54:00"},
		{name: "gateway outside cidr", ipRange: "10.0.0.10-10.0.0.20", cidr: "10.0.0.0/24", gateway: "10.9.0.1", macPrefix: "52:54:00"},
		{name: "bad mac", ipRange: "10.0.0.10-10.0.0.20", cidr: "10.0.0.0/24", gateway: "10.0.0.1", macPrefix: "zz:54:00"},
		{name: "ipv6", ipRange: "fd00::10-fd00::20", cidr: "fd00::/64", gateway: "fd00::1", macPrefix: "52:54:00"},
		{name: "exclude outside cidr", ipRange: "10.0.0.10-10.0.0.20", cidr: "10.0.0.0/24", gateway: "10.0.0.1", macPrefix: "52:54:00", excludes: []string{"10.2.0.1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewAllocator(tc.ipRange, tc.cidr, tc.gateway, tc.macPrefix, tc.excludes); err == nil {
				t.Fatal("NewAllocator accepted an invalid configuration")
			}
		})
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var buf [3]byte
	i := len(buf)
	for value > 0 {
		i--
		buf[i] = byte('0' + value%10)
		value /= 10
	}
	return string(buf[i:])
}

func TestMACFromSeed(t *testing.T) {
	first, err := MACFromSeed("52:54:00", "gav-1234")
	if err != nil {
		t.Fatal(err)
	}
	second, err := MACFromSeed("52:54:00", "gav-1234")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("MAC is not deterministic: %s != %s", first, second)
	}
	if !strings.HasPrefix(first, "52:54:00:") {
		t.Fatalf("MAC prefix not applied: %s", first)
	}
	other, err := MACFromSeed("52:54:00", "gav-5678")
	if err != nil {
		t.Fatal(err)
	}
	if first == other {
		t.Fatalf("different seeds produced the same MAC: %s", first)
	}
}
