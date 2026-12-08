package pool

import (
	"fmt"
	"net/netip"
	"strings"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/ipam"
)

// ProfileNetwork is the resolved host connection and addressing mode for one
// catalog profile.
type ProfileNetwork struct {
	Bridge   string
	Network  string
	DHCP     bool
	CIDR     string
	Range    string
	Gateway  string
	DNS      []string
	Excludes []string
}

// ResolveNetwork merges a profile's network settings with the global
// GAV_BRIDGE / GAV_NETWORK / GAV_IP_* / GAV_DHCP defaults.
func ResolveNetwork(cfg *config.Config, profile catalog.Profile) (ProfileNetwork, error) {
	net := ProfileNetwork{
		Bridge:  strings.TrimSpace(profile.Bridge),
		Network: "",
	}
	if net.Bridge == "" {
		net.Bridge = cfg.Bridge
		net.Network = cfg.Network
	}
	if net.Bridge != "" {
		net.Network = ""
	}
	if net.Bridge == "" && net.Network == "" {
		return ProfileNetwork{}, fmt.Errorf("profile %q: no bridge or libvirt network configured (set the profile bridge, GAV_BRIDGE or GAV_NETWORK)", profile.Name)
	}

	hasProfileIP := profile.IPCIDR != "" || profile.IPRange != "" || profile.IPGateway != ""
	switch {
	case profile.DHCP:
		net.DHCP = true
	case hasProfileIP:
		if profile.IPCIDR == "" || profile.IPRange == "" || profile.IPGateway == "" {
			return ProfileNetwork{}, fmt.Errorf("profile %q: ipCidr, ipRange and ipGateway must be set together", profile.Name)
		}
		net.CIDR = profile.IPCIDR
		net.Range = profile.IPRange
		net.Gateway = profile.IPGateway
	default:
		net.DHCP = cfg.DHCP
		if !net.DHCP {
			net.CIDR = cfg.IPCIDR
			net.Range = cfg.IPRange
			net.Gateway = cfg.IPGateway
			net.Excludes = append([]string{}, cfg.IPExclude...)
		}
	}
	switch {
	case len(profile.IPDNS) > 0:
		net.DNS = append([]string{}, profile.IPDNS...)
	case len(cfg.IPDNS) > 0:
		net.DNS = append([]string{}, cfg.IPDNS...)
	case !net.DHCP && net.Gateway != "":
		// A profile with its own subnet should not inherit the global
		// gateway as its resolver.
		net.DNS = []string{net.Gateway}
	}
	if !net.DHCP {
		if net.CIDR == "" || net.Range == "" || net.Gateway == "" {
			return ProfileNetwork{}, fmt.Errorf("profile %q: no static IP configuration (set ipCidr/ipRange/ipGateway or GAV_IP_*)", profile.Name)
		}
	}
	return net, nil
}

// Allocator builds the static allocator for this network.  DHCP networks do
// not have one.
func (n ProfileNetwork) Allocator(macPrefix string) (*ipam.Allocator, error) {
	if n.DHCP {
		return nil, nil
	}
	return ipam.NewAllocator(n.Range, n.CIDR, n.Gateway, macPrefix, n.Excludes)
}

// Connection returns the bridge/network name for logs.
func (n ProfileNetwork) Connection() string {
	if n.Bridge != "" {
		return "bridge " + n.Bridge
	}
	return "network " + n.Network
}

func (m *Manager) usedIPsFor(net ProfileNetwork) map[netip.Addr]struct{} {
	used := make(map[netip.Addr]struct{})
	for _, inst := range m.store.List() {
		if inst.IP == "" {
			continue
		}
		if net.Bridge != "" {
			if inst.Bridge != "" && inst.Bridge != net.Bridge {
				continue
			}
		} else if net.Network != "" {
			if inst.Network != "" && inst.Network != net.Network {
				continue
			}
		}
		addr, err := netip.ParseAddr(inst.IP)
		if err == nil {
			used[addr] = struct{}{}
		}
	}
	return used
}

// ValidateProfile checks that the profile can allocate poolSize static
// addresses.  DHCP profiles are only limited by the global maxVms.
func (m *Manager) ValidateProfile(profile catalog.Profile) error {
	net, err := ResolveNetwork(m.cfg, profile)
	if err != nil {
		return err
	}
	if net.DHCP {
		return nil
	}
	alloc, err := net.Allocator(m.cfg.MACPrefix)
	if err != nil {
		return err
	}
	if profile.PoolSize > alloc.Usable() {
		return fmt.Errorf("profile %q requests %d VMs but its IP range only has %d usable addresses", profile.Name, profile.PoolSize, alloc.Usable())
	}
	return nil
}
