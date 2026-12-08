package pool

import (
	"testing"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
)

func testNetworkConfig() *config.Config {
	return &config.Config{
		Bridge:    "br-global",
		IPCIDR:    "192.168.122.0/24",
		IPRange:   "192.168.122.150-192.168.122.160",
		IPGateway: "192.168.122.1",
		IPExclude: []string{"192.168.122.155"},
		MACPrefix: "52:54:00",
		MaxVMs:    4,
		IPDNS:     []string{"192.168.122.1"},
	}
}

func TestResolveNetworkFallback(t *testing.T) {
	cfg := testNetworkConfig()
	profile := catalog.Profile{Name: "default"}
	net, err := ResolveNetwork(cfg, profile)
	if err != nil {
		t.Fatal(err)
	}
	if net.Bridge != "br-global" || net.DHCP || net.CIDR != cfg.IPCIDR || net.Gateway != cfg.IPGateway {
		t.Fatalf("net = %+v", net)
	}
	if len(net.DNS) != 1 || net.DNS[0] != "192.168.122.1" {
		t.Fatalf("dns = %v", net.DNS)
	}
}

func TestResolveNetworkProfileOverride(t *testing.T) {
	cfg := testNetworkConfig()
	profile := catalog.Profile{
		Name:      "vlan20",
		Bridge:    "br20",
		IPCIDR:    "10.20.0.0/24",
		IPRange:   "10.20.0.100-10.20.0.110",
		IPGateway: "10.20.0.1",
		IPDNS:     []string{"10.20.0.53"},
	}
	net, err := ResolveNetwork(cfg, profile)
	if err != nil {
		t.Fatal(err)
	}
	if net.Bridge != "br20" || net.Network != "" || net.CIDR != "10.20.0.0/24" || net.Range != "10.20.0.100-10.20.0.110" {
		t.Fatalf("net = %+v", net)
	}
	if len(net.Excludes) != 0 {
		t.Fatalf("profile inherited global exclusions: %v", net.Excludes)
	}
	alloc, err := net.Allocator(cfg.MACPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if alloc.PrefixLen() != 24 {
		t.Fatalf("prefix len = %d", alloc.PrefixLen())
	}

	dhcp := catalog.Profile{Name: "dhcp", Bridge: "br30", DHCP: true}
	net, err = ResolveNetwork(cfg, dhcp)
	if err != nil {
		t.Fatal(err)
	}
	if !net.DHCP || net.Bridge != "br30" {
		t.Fatalf("dhcp net = %+v", net)
	}
}

func TestResolveNetworkGlobalDHCP(t *testing.T) {
	cfg := testNetworkConfig()
	cfg.DHCP = true
	cfg.IPCIDR, cfg.IPRange, cfg.IPGateway = "", "", ""
	net, err := ResolveNetwork(cfg, catalog.Profile{Name: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if !net.DHCP {
		t.Fatalf("net = %+v", net)
	}
	if _, err := ResolveNetwork(cfg, catalog.Profile{Name: "static", IPCIDR: "10.0.0.0/24", IPRange: "10.0.0.10-10.0.0.20", IPGateway: "10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
}

func TestValidateProfileCapacity(t *testing.T) {
	cfg := testNetworkConfig()
	manager := &Manager{cfg: cfg}
	username := catalog.Profile{
		Name: "small", IPCIDR: "10.0.0.0/30", IPRange: "10.0.0.1-10.0.0.2", IPGateway: "10.0.0.1", PoolSize: 2,
	}
	if err := manager.ValidateProfile(username); err == nil {
		t.Fatal("accepted a profile larger than its IP pool")
	}
	username.PoolSize = 0
	if err := manager.ValidateProfile(username); err != nil {
		t.Fatalf("poolSize 0 should be unlimited: %v", err)
	}
	username.PoolSize = 1
	if err := manager.ValidateProfile(username); err != nil {
		t.Fatal(err)
	}
}
