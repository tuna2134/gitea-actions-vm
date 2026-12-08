// Package ipam implements the tiny IPv4 address pool used for runner VMs.
//
// Addresses are handed out from an explicit inclusive range (GAV_IP_RANGE)
// inside an IPv4 subnet (GAV_IP_CIDR).  The gateway and any explicitly
// excluded addresses are never allocated, and the network/broadcast
// addresses are skipped.
//
// A deterministic MAC address is derived from each IPv4 address, so a VM
// keeps its hardware address for as long as it owns the IP.  The MAC is
// unicast and locally administered (the QEMU 52:54:00 prefix by default).
package ipam

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Allocator is a configured, immutable address pool.
type Allocator struct {
	start    netip.Addr
	end      netip.Addr
	prefix   netip.Prefix
	gateway  netip.Addr
	excluded map[netip.Addr]struct{}
	macOLast [3]byte
	count    int
}

// NewAllocator builds an allocator from the configured strings.
//
//	rangeSpec  "192.168.122.100-192.168.122.199" or "192.168.122.0/24"
//	cidr       "192.168.122.0/24" (also used when rangeSpec is host addresses)
//	gateway    "192.168.122.1"
//	macPrefix  "52:54:00" (three octets)
//	excludes   extra addresses that must not be handed out
func NewAllocator(rangeSpec, cidr, gateway, macPrefix string, excludes []string) (*Allocator, error) {
	if strings.TrimSpace(cidr) == "" {
		return nil, fmt.Errorf("empty CIDR")
	}
	prefix, err := parsePrefix(cidr)
	if err != nil {
		return nil, err
	}

	start, end, err := parseRange(rangeSpec, prefix)
	if err != nil {
		return nil, err
	}
	if start.Compare(end) > 0 {
		return nil, fmt.Errorf("IP range start %s is after end %s", start, end)
	}
	if !prefix.Contains(start) || !prefix.Contains(end) {
		return nil, fmt.Errorf("IP range %s-%s is not inside %s", start, end, prefix)
	}

	gw, err := parseIPv4(gateway)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	if !prefix.Contains(gw) {
		return nil, fmt.Errorf("gateway %s is not inside %s", gw, prefix)
	}

	prefixBytes, err := parseMACPrefix(macPrefix)
	if err != nil {
		return nil, err
	}

	excluded := map[netip.Addr]struct{}{gw: {}}
	for _, raw := range excludes {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		addr, err := parseIPv4(raw)
		if err != nil {
			return nil, fmt.Errorf("excluded address: %w", err)
		}
		if !prefix.Contains(addr) {
			return nil, fmt.Errorf("excluded address %s is not inside %s", addr, prefix)
		}
		excluded[addr] = struct{}{}
	}

	count := countAddresses(start, end)
	if count <= 0 {
		return nil, fmt.Errorf("empty IP range %s-%s", start, end)
	}

	return &Allocator{
		start:    start,
		end:      end,
		prefix:   prefix,
		gateway:  gw,
		excluded: excluded,
		macOLast: prefixBytes,
		count:    count,
	}, nil
}

// Prefix returns the configured subnet.
func (a *Allocator) Prefix() netip.Prefix { return a.prefix }

// PrefixLen returns the CIDR prefix length, for web/cloud-init formatting.
func (a *Allocator) PrefixLen() int { return a.prefix.Bits() }

// Gateway returns the configured default gateway.
func (a *Allocator) Gateway() netip.Addr { return a.gateway }

// Range returns the inclusive first and last allocatable addresses.
func (a *Allocator) Range() (netip.Addr, netip.Addr) { return a.start, a.end }

// Size returns the number of addresses in the range (before exclusions).
func (a *Allocator) Size() int { return a.count }

// Usable returns the number of addresses that can actually be allocated.
// It is computed arithmetically, so it is cheap even for large ranges.
func (a *Allocator) Usable() int {
	network := a.prefix.Masked().Addr()
	broadcast := broadcastAddr(a.prefix)

	usable := a.count
	if a.InRange(network) {
		usable--
	}
	if a.prefix.Bits() < 31 && a.InRange(broadcast) {
		usable--
	}
	for addr := range a.excluded {
		if !a.InRange(addr) {
			continue
		}
		if addr == network || (a.prefix.Bits() < 31 && addr == broadcast) {
			continue
		}
		usable--
	}
	if usable < 0 {
		return 0
	}
	return usable
}

// Contains reports whether addr is inside the configured subnet.
func (a *Allocator) Contains(addr netip.Addr) bool { return a.prefix.Contains(addr) }

// InRange reports whether addr is inside the explicitly configured range.
func (a *Allocator) InRange(addr netip.Addr) bool {
	return addr.Is4() && addr.Compare(a.start) >= 0 && addr.Compare(a.end) <= 0
}

// AddressCIDR formats an address with the subnet prefix, for netplan.
func (a *Allocator) AddressCIDR(addr netip.Addr) string {
	return fmt.Sprintf("%s/%d", addr, a.prefix.Bits())
}

// Allocate returns the lowest address in the range that is neither reserved
// nor present in used.  used may be nil.
func (a *Allocator) Allocate(used map[netip.Addr]struct{}) (netip.Addr, error) {
	for addr := a.start; addr.IsValid() && addr.Compare(a.end) <= 0; addr = addr.Next() {
		if a.allocatable(addr, used) {
			return addr, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("IP range %s-%s is exhausted", a.start, a.end)
}

// MAC derives a deterministic unicast, locally administered MAC address for
// an IPv4 address: the configured prefix followed by the last three octets of
// the address.  Addresses inside one subnet therefore get unique MACs.
func (a *Allocator) MAC(addr netip.Addr) (string, error) {
	if !addr.Is4() {
		return "", fmt.Errorf("%s is not an IPv4 address", addr)
	}
	octets := addr.As4()
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
		a.macOLast[0], a.macOLast[1], a.macOLast[2],
		octets[1], octets[2], octets[3]), nil
}

// MACFromSeed derives a deterministic MAC address from a seed (usually the
// VM name or UUID).  It is used for DHCP profiles, where no static IP exists
// to derive the address from.
func MACFromSeed(prefix, seed string) (string, error) {
	prefixBytes, err := parseMACPrefix(prefix)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(seed))
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
		prefixBytes[0], prefixBytes[1], prefixBytes[2],
		sum[0], sum[1], sum[2]), nil
}

func (a *Allocator) allocatable(addr netip.Addr, used map[netip.Addr]struct{}) bool {
	if !addr.Is4() {
		return false
	}
	// Network and broadcast addresses.
	if addr == a.prefix.Masked().Addr() {
		return false
	}
	if a.prefix.Bits() < 31 {
		broadcast := broadcastAddr(a.prefix)
		if addr == broadcast {
			return false
		}
	}
	if _, ok := a.excluded[addr]; ok {
		return false
	}
	if used != nil {
		if _, ok := used[addr]; ok {
			return false
		}
	}
	return true
}

func broadcastAddr(prefix netip.Prefix) netip.Addr {
	bytes := prefix.Masked().Addr().As4()
	bits := prefix.Bits()
	total := 32
	hostBits := total - bits
	value := uint32(bytes[0])<<24 | uint32(bytes[1])<<16 | uint32(bytes[2])<<8 | uint32(bytes[3])
	value |= uint32(1)<<hostBits - 1
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)})
}

func countAddresses(start, end netip.Addr) int {
	if !start.Is4() || !end.Is4() || start.Compare(end) > 0 {
		return 0
	}
	s := start.As4()
	e := end.As4()
	startValue := uint32(s[0])<<24 | uint32(s[1])<<16 | uint32(s[2])<<8 | uint32(s[3])
	endValue := uint32(e[0])<<24 | uint32(e[1])<<16 | uint32(e[2])<<8 | uint32(e[3])
	diff := uint64(endValue) - uint64(startValue) + 1
	if diff > uint64(^uint32(0)) {
		return 0
	}
	return int(diff)
}

func parseIPv4(raw string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("invalid IPv4 address %q", raw)
	}
	if !addr.Is4() {
		return netip.Addr{}, fmt.Errorf("only IPv4 is supported (got %q)", raw)
	}
	return addr, nil
}

func parsePrefix(raw string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid CIDR %q", raw)
	}
	if !prefix.Addr().Is4() {
		return netip.Prefix{}, fmt.Errorf("only IPv4 is supported (got %q)", raw)
	}
	return prefix.Masked(), nil
}

func parseRange(raw string, prefix netip.Prefix) (netip.Addr, netip.Addr, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("empty IP range")
	}
	if strings.Contains(raw, "/") {
		rangePrefix, err := parsePrefix(raw)
		if err != nil {
			return netip.Addr{}, netip.Addr{}, err
		}
		if rangePrefix != prefix {
			return netip.Addr{}, netip.Addr{}, fmt.Errorf("GAV_IP_RANGE prefix %s does not match GAV_IP_CIDR %s", rangePrefix, prefix)
		}
		first := rangePrefix.Masked().Addr()
		last := broadcastAddr(rangePrefix)
		start := first.Next()
		end := last.Prev()
		if !start.IsValid() || !end.IsValid() || start.Compare(end) > 0 {
			return netip.Addr{}, netip.Addr{}, fmt.Errorf("CIDR %s has no usable addresses", rangePrefix)
		}
		return start, end, nil
	}

	parts := strings.Split(raw, "-")
	if len(parts) != 2 {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("IP range must look like 10.0.0.10-10.0.0.20 (got %q)", raw)
	}
	start, err := parseIPv4(parts[0])
	if err != nil {
		return netip.Addr{}, netip.Addr{}, err
	}
	end, err := parseIPv4(parts[1])
	if err != nil {
		return netip.Addr{}, netip.Addr{}, err
	}
	return start, end, nil
}

func parseMACPrefix(raw string) ([3]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "52:54:00"
	}
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return [3]byte{}, fmt.Errorf("MAC prefix must be three octets such as 52:54:00 (got %q)", raw)
	}
	var out [3]byte
	for i, part := range parts {
		value, err := strconv.ParseUint(strings.TrimSpace(part), 16, 8)
		if err != nil {
			return [3]byte{}, fmt.Errorf("invalid MAC prefix octet %q", part)
		}
		out[i] = byte(value)
	}
	// Ensure the result is a unicast, locally administered address.
	if out[0]&0x01 != 0 {
		return [3]byte{}, fmt.Errorf("MAC prefix %s is multicast", raw)
	}
	out[0] |= 0x02
	return out, nil
}
