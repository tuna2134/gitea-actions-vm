// Package domain turns entries of the libosinfo database into libvirt guest
// domains.
//
// A Profile resolves the osinfo data (recommended resources, firmware,
// chipset, supported devices) together with the caller's Options, and
// Domain() renders the result as a libvirtxml.Domain from
// libvirt.org/libvirt-go-xml.
package domain
