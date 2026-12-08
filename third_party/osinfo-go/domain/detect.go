package domain

import (
	"fmt"
	"strings"

	"github.com/tuna2134/osinfo-go/osinfo"
)

// isWindowsOS reports whether the OS is some flavour of Microsoft Windows.
func isWindowsOS(o *osinfo.OS) bool {
	return isWindowsFamily(o.Family)
}

// isLinuxLike reports whether the OS is a Linux distribution.  The osinfo
// database is inconsistent here: many distributions set family to the vendor
// or distribution name ("Fedora", "Red Hat Enterprise Linux", ...) instead of
// the generic "linux" value, so the distro field and the family string are
// both taken into account.
func isLinuxLike(o *osinfo.OS) bool {
	family := strings.ToLower(strings.TrimSpace(o.Family))
	distro := strings.ToLower(strings.TrimSpace(o.Distro))
	if strings.Contains(family, "linux") || strings.Contains(distro, "linux") {
		return true
	}
	switch family {
	case "winnt", "win9x", "win16", "msdos", "dos",
		"freebsd", "netbsd", "openbsd", "dragonflybsd",
		"solaris", "illumos", "darwin", "haiku", "netware", "hurd", "os2", "zos":
		return false
	}
	switch distro {
	case "win", "windows", "msdos", "dos", "freebsd", "netbsd", "openbsd",
		"darwin", "solaris", "haiku", "netware":
		return false
	}
	// Remaining entries with an explicit distro are distributions of Linux.
	return distro != ""
}

// versionMajor extracts the leading numeric component of an OS version
// ("10.0" -> 10, "7" -> 7, "3.19" -> 3).
func versionMajor(o *osinfo.OS) int {
	version := strings.TrimSpace(o.Version)
	if version == "" {
		return 0
	}
	major := 0
	digits := 0
	for _, r := range version {
		if r < '0' || r > '9' {
			if digits > 0 {
				break
			}
			continue
		}
		digits++
		major = major*10 + int(r-'0')
	}
	return major
}

func isX86(arch string) bool {
	switch osinfo.NormalizeArch(arch) {
	case "x86_64", "i686":
		return true
	}
	return false
}

func is32BitX86(arch string) bool {
	return osinfo.NormalizeArch(arch) == "i686"
}

// defaultMachine returns the machine type libvirt uses for architectures
// that are not x86.
func defaultMachine(arch string) string {
	switch osinfo.NormalizeArch(arch) {
	case "aarch64", "armv7l", "riscv64", "loongarch64":
		return "virt"
	case "ppc64le", "ppc64":
		return "pseries"
	case "s390x":
		return "s390-ccw-virtio"
	}
	return ""
}

// humanBytes formats a byte count using binary units.
func humanBytes(value uint64) string {
	const unit = 1024
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	size := float64(value)
	idx := -1
	for size >= unit && idx < len(units)-1 {
		size /= unit
		idx++
	}
	return fmt.Sprintf("%.4g %s", size, units[idx])
}
