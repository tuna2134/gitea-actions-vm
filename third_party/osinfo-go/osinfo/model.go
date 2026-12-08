package osinfo

import "strings"

// ResourceLevel identifies one of the resource requirement levels defined by
// the osinfo schema.
type ResourceLevel int

const (
	// Minimum resources are needed for the OS to run at all.
	Minimum ResourceLevel = iota
	// Recommended resources are what the OS vendor suggests.
	Recommended
	// Maximum resources document hard limits of the OS.
	Maximum
	// NetworkInstall resources are needed for a network based installation.
	NetworkInstall
)

func (l ResourceLevel) String() string {
	switch l {
	case Minimum:
		return "minimum"
	case Recommended:
		return "recommended"
	case Maximum:
		return "maximum"
	case NetworkInstall:
		return "network-install"
	default:
		return "unknown"
	}
}

// ResourceSet is a single requirement level.  A zero value means "not
// specified by the osinfo database" for that particular field.
type ResourceSet struct {
	// NCPUs is the number of virtual CPUs.
	NCPUs int
	// CPU is the required CPU frequency in Hz.
	CPU uint64
	// RAM is the required memory in bytes.
	RAM uint64
	// Storage is the required disk size in bytes.
	Storage uint64
}

// IsZero reports whether no field of the set is populated.
func (r ResourceSet) IsZero() bool {
	return r.NCPUs == 0 && r.CPU == 0 && r.RAM == 0 && r.Storage == 0
}

func (r ResourceSet) merge(other ResourceSet) ResourceSet {
	if r.NCPUs == 0 {
		r.NCPUs = other.NCPUs
	}
	if r.CPU == 0 {
		r.CPU = other.CPU
	}
	if r.RAM == 0 {
		r.RAM = other.RAM
	}
	if r.Storage == 0 {
		r.Storage = other.Storage
	}
	return r
}

// Resources holds the requirement sets for one architecture.  Arch is either
// a concrete architecture such as "x86_64" or "all".
type Resources struct {
	Arch           string
	Inherit        bool
	Minimum        ResourceSet
	Recommended    ResourceSet
	Maximum        ResourceSet
	NetworkInstall ResourceSet
}

// Set returns the requirements for the given level.
func (r Resources) Set(level ResourceLevel) ResourceSet {
	switch level {
	case Minimum:
		return r.Minimum
	case Recommended:
		return r.Recommended
	case Maximum:
		return r.Maximum
	case NetworkInstall:
		return r.NetworkInstall
	default:
		return ResourceSet{}
	}
}

func (r *Resources) merge(other Resources) {
	r.Inherit = r.Inherit || other.Inherit
	r.Minimum = r.Minimum.merge(other.Minimum)
	r.Recommended = r.Recommended.merge(other.Recommended)
	r.Maximum = r.Maximum.merge(other.Maximum)
	r.NetworkInstall = r.NetworkInstall.merge(other.NetworkInstall)
}

// Variant is an installation variant such as "workstation" or "minimal".
type Variant struct {
	ID   string
	Name string
}

// Media describes a downloadable or physical installation medium.
type Media struct {
	Arch            string
	URL             string
	Live            bool
	Installer       bool
	InstallerScript bool
	Variant         string
	SystemID        string
	VolumeID        string
	PublisherID     string
	VolumeSize      uint64
	Kernel          string
	Initrd          string
}

// Tree describes an installation tree (used for network installations).
type Tree struct {
	Arch    string
	URL     string
	Family  string
	Version string
}

// Image describes a pre-built (for example cloud) image.
type Image struct {
	Arch      string
	Format    string
	URL       string
	CloudInit bool
}

// Firmware describes a supported firmware type ("bios" or "efi") for an
// architecture.
type Firmware struct {
	Arch        string
	Type        string
	Supported   bool
	Recommended bool
}

// Driver describes guest drivers shipped for an OS, together with the
// devices they enable.
type Driver struct {
	Arch           string
	Location       string
	Signed         bool
	PreInstallable bool
	Priority       int
	Files          []string
	Devices        []string
}

// DeviceLink records that an OS supports a device from the device database.
type DeviceLink struct {
	ID        string
	Supported bool
}

// Device is an entry of the osinfo device database (usually a virtual PCI or
// USB device, a chipset or a firmware component).
type Device struct {
	ID      string
	Name    string
	Class   string
	BusType string
	Vendor  string
	Product string
}

// OS is one operating system definition of the osinfo database.  Fragments
// found in several files are merged into a single OS while loading.
type OS struct {
	ID            string
	ShortIDs      []string
	Name          string
	Version       string
	Vendor        string
	Family        string
	Distro        string
	Codename      string
	ReleaseDate   string
	EOLDate       string
	ReleaseStatus string

	DerivesFrom []string
	Upgrades    []string
	Clones      []string

	Variants    []Variant
	Resources   []Resources
	DeviceLinks []DeviceLink
	// Firmwares contains the supported firmware entries after inheritance
	// resolution, while ownFirmwares holds only what this OS declares.
	Firmwares []Firmware
	Drivers   []Driver
	Media     []Media
	Trees     []Tree
	Images    []Image

	CloudImageUsername string
	KernelURLArgument  string

	db           *DB
	related      []*OS
	deviceState  map[string]bool
	resolvedDevs []*Device
	ownFirmwares []Firmware
}

func (o *OS) mergeFragment(raw rawOS) {
	if o.ID == "" {
		o.ID = strings.TrimSpace(raw.ID)
	}
	o.ShortIDs = appendUniqueStrings(o.ShortIDs, raw.ShortIDs...)
	setStringIfEmpty(&o.Name, localizedValue(raw.Name))
	setStringIfEmpty(&o.Version, strings.TrimSpace(raw.Version))
	setStringIfEmpty(&o.Vendor, localizedValue(raw.Vendor))
	setStringIfEmpty(&o.Family, strings.TrimSpace(raw.Family))
	setStringIfEmpty(&o.Distro, strings.TrimSpace(raw.Distro))
	setStringIfEmpty(&o.Codename, strings.TrimSpace(raw.Codename))
	setStringIfEmpty(&o.ReleaseDate, strings.TrimSpace(raw.ReleaseDate))
	setStringIfEmpty(&o.EOLDate, strings.TrimSpace(raw.EOLDate))
	setStringIfEmpty(&o.ReleaseStatus, strings.TrimSpace(raw.ReleaseStatus))
	setStringIfEmpty(&o.CloudImageUsername, strings.TrimSpace(raw.CloudImageUsername))
	setStringIfEmpty(&o.KernelURLArgument, strings.TrimSpace(raw.KernelURLArgument))

	o.DerivesFrom = appendUniqueStrings(o.DerivesFrom, refIDs(raw.DerivesFrom)...)
	o.Upgrades = appendUniqueStrings(o.Upgrades, refIDs(raw.Upgrades)...)
	o.Clones = appendUniqueStrings(o.Clones, refIDs(raw.Clones)...)

	for _, v := range raw.Variants {
		o.mergeVariant(Variant{ID: strings.TrimSpace(v.ID), Name: localizedValue(v.Name)})
	}
	for _, r := range raw.Resources {
		o.mergeResources(toResources(r))
	}
	for _, l := range raw.DeviceLink {
		o.mergeDeviceLink(DeviceLink{ID: strings.TrimSpace(l.ID), Supported: parseBool(l.Supported, true)})
	}
	for _, f := range raw.Firmwares {
		o.ownFirmwares = appendFirmware(o.ownFirmwares, Firmware{
			Arch:        NormalizeArch(f.Arch),
			Type:        strings.ToLower(strings.TrimSpace(f.Type)),
			Supported:   parseBool(f.Supported, true),
			Recommended: parseBool(f.Recommended, false),
		})
	}
	for _, d := range raw.Drivers {
		o.Drivers = appendDriver(o.Drivers, Driver{
			Arch:           NormalizeArch(d.Arch),
			Location:       strings.TrimSpace(d.Location),
			Signed:         parseBool(d.Signed, false),
			PreInstallable: parseBool(d.PreInstallable, false),
			Priority:       parseInt(d.Priority),
			Files:          append([]string(nil), d.Files...),
			Devices:        refIDs(d.Devices),
		})
	}
	for _, m := range raw.Media {
		o.Media = appendMedia(o.Media, toMedia(m))
	}
	for _, t := range raw.Trees {
		tree := Tree{Arch: NormalizeArch(t.Arch), URL: strings.TrimSpace(t.URL)}
		if t.Info != nil {
			tree.Family = strings.TrimSpace(t.Info.Family)
			tree.Version = strings.TrimSpace(t.Info.Version)
		}
		o.Trees = appendTree(o.Trees, tree)
	}
	for _, i := range raw.Images {
		o.Images = appendImage(o.Images, Image{
			Arch:      NormalizeArch(i.Arch),
			Format:    strings.TrimSpace(i.Format),
			URL:       strings.TrimSpace(i.URL),
			CloudInit: parseBool(i.CloudInit, false),
		})
	}
}

func (o *OS) mergeVariant(v Variant) {
	if v.ID == "" {
		return
	}
	for i := range o.Variants {
		if o.Variants[i].ID == v.ID {
			if o.Variants[i].Name == "" {
				o.Variants[i].Name = v.Name
			}
			return
		}
	}
	o.Variants = append(o.Variants, v)
}

func (o *OS) mergeResources(r Resources) {
	for i := range o.Resources {
		if o.Resources[i].Arch == r.Arch {
			o.Resources[i].merge(r)
			return
		}
	}
	o.Resources = append(o.Resources, r)
}

func (o *OS) mergeDeviceLink(l DeviceLink) {
	if l.ID == "" {
		return
	}
	for i := range o.DeviceLinks {
		if o.DeviceLinks[i].ID == l.ID {
			// An explicit opt-out in any fragment wins: osinfo files use
			// supported="false" to remove a device inherited from a parent.
			if !l.Supported {
				o.DeviceLinks[i].Supported = false
			}
			return
		}
	}
	o.DeviceLinks = append(o.DeviceLinks, l)
}

// ShortID returns the preferred short identifier of the OS, or its full ID
// when the database does not define one.
func (o *OS) ShortID() string {
	if len(o.ShortIDs) > 0 {
		return o.ShortIDs[0]
	}
	return o.ID
}

// ParentIDs returns the IDs referenced by derives-from and clones, in
// priority order.  These are the relations libosinfo uses for device and
// resource inheritance.
func (o *OS) ParentIDs() []string {
	ids := make([]string, 0, len(o.DerivesFrom)+len(o.Clones))
	ids = append(ids, o.DerivesFrom...)
	ids = append(ids, o.Clones...)
	return ids
}

// Related returns all transitive parents of the OS, nearest first.
func (o *OS) Related() []*OS {
	return o.related
}

// Parent returns the first known direct parent, or nil.
func (o *OS) Parent() *OS {
	for _, id := range o.ParentIDs() {
		if p := o.db.OSByID(id); p != nil {
			return p
		}
	}
	return nil
}

// Devices returns the devices supported by the OS, with inheritance from
// parent OSes already resolved and sorted by class and name.
func (o *OS) Devices() []*Device {
	return o.resolvedDevs
}

// SupportsDeviceID reports whether the OS advertises support for a device.
func (o *OS) SupportsDeviceID(id string) bool {
	return o.deviceState[id]
}

// SupportsDeviceClass reports whether any supported device belongs to class.
func (o *OS) SupportsDeviceClass(class string) bool {
	for _, d := range o.resolvedDevs {
		if d.Class == class {
			return true
		}
	}
	return false
}

// DevicesByClass returns the supported devices of the given class.
func (o *OS) DevicesByClass(class string) []*Device {
	var out []*Device
	for _, d := range o.resolvedDevs {
		if d.Class == class {
			out = append(out, d)
		}
	}
	return out
}

// SupportsVirtio reports whether the OS supports a virtio device of the given
// class ("net", "block", "memory.balloon", "rng", "video", ...).
func (o *OS) SupportsVirtio(class string) bool {
	for _, d := range o.resolvedDevs {
		if d.Class == class && strings.HasPrefix(strings.ToLower(d.Name), "virtio") {
			return true
		}
	}
	return false
}

// SupportsDeviceNamed reports whether a supported device has the given name
// (for example "qxl", "ich9-hda" or "qemu-xhci").
func (o *OS) SupportsDeviceNamed(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, d := range o.resolvedDevs {
		if strings.EqualFold(d.Name, name) {
			return true
		}
	}
	return false
}

// resourceEntry returns the resource entry that applies to arch, preferring
// an exact architecture match over the catch-all "all" entry.
func (o *OS) resourceEntry(arch string) *Resources {
	arch = NormalizeArch(arch)
	var fallback *Resources
	for i := range o.Resources {
		r := &o.Resources[i]
		switch {
		case r.Arch == arch:
			return r
		case r.Arch == "all" || r.Arch == "":
			if fallback == nil {
				fallback = r
			}
		}
	}
	return fallback
}

// ResourcesFor returns the requirements for one level and architecture.
//
// When the matching <resources> entry carries inherit="true", fields that are
// not set locally are filled from the parents' entries for the same
// architecture, nearest parent first.  This mirrors osinfo_os_get_resources()
// in libosinfo.
func (o *OS) ResourcesFor(level ResourceLevel, arch string) ResourceSet {
	own := o.resourceEntry(arch)
	if own == nil {
		return ResourceSet{}
	}
	set := own.Set(level)
	if !own.Inherit {
		return set
	}
	for _, parent := range o.related {
		entry := parent.resourceEntry(arch)
		if entry == nil {
			continue
		}
		set = set.merge(entry.Set(level))
	}
	return set
}

// SupportsArch reports whether the OS has any architecture specific
// definition for arch.  OSes without any architecture information are
// treated as supporting every architecture.
func (o *OS) SupportsArch(arch string) bool {
	arches := o.Arches()
	if len(arches) == 0 {
		return true
	}
	arch = NormalizeArch(arch)
	for _, a := range arches {
		if a == arch {
			return true
		}
	}
	return false
}

// Arches returns every architecture mentioned by the OS definition.
func (o *OS) Arches() []string {
	var arches []string
	seen := map[string]bool{}
	add := func(arch string) {
		arch = NormalizeArch(arch)
		if arch == "" || arch == "all" || seen[arch] {
			return
		}
		seen[arch] = true
		arches = append(arches, arch)
	}
	for _, r := range o.Resources {
		add(r.Arch)
	}
	for _, m := range o.Media {
		add(m.Arch)
	}
	for _, t := range o.Trees {
		add(t.Arch)
	}
	for _, i := range o.Images {
		add(i.Arch)
	}
	for _, f := range o.Firmwares {
		add(f.Arch)
	}
	return arches
}

// FirmwaresFor returns the firmware entries defined for arch.
func (o *OS) FirmwaresFor(arch string) []Firmware {
	arch = NormalizeArch(arch)
	var out []Firmware
	for _, f := range o.Firmwares {
		if arch == "" || f.Arch == arch || f.Arch == "all" {
			out = append(out, f)
		}
	}
	return out
}

// SupportsFirmwareType reports whether the OS advertises support for the
// given firmware type ("bios" or "efi") on arch.  BIOS support is assumed
// unless the database explicitly disables it.
func (o *OS) SupportsFirmwareType(arch, firmwareType string) bool {
	firmwareType = strings.ToLower(firmwareType)
	found := false
	for _, f := range o.FirmwaresFor(arch) {
		if f.Type != firmwareType {
			continue
		}
		found = true
		if f.Supported {
			return true
		}
	}
	if found {
		return false
	}
	return firmwareType == "bios"
}

// RequiresEFI reports whether BIOS is explicitly marked as unsupported while
// EFI is available for arch.
func (o *OS) RequiresEFI(arch string) bool {
	if o.SupportsFirmwareType(arch, "bios") {
		return false
	}
	return o.SupportsFirmwareType(arch, "efi")
}

// MediaFor returns the installation media defined for arch.
func (o *OS) MediaFor(arch string) []Media {
	arch = NormalizeArch(arch)
	var out []Media
	for _, m := range o.Media {
		if m.Arch == arch || m.Arch == "all" {
			out = append(out, m)
		}
	}
	return out
}

// InstallURL returns the first URL of an installation medium for arch, or "".
func (o *OS) InstallURL(arch string) string {
	for _, m := range o.MediaFor(arch) {
		if m.URL != "" {
			return m.URL
		}
	}
	return ""
}

// CloudImageFor returns the first cloud image for arch, if any.
func (o *OS) CloudImageFor(arch string) (Image, bool) {
	arch = NormalizeArch(arch)
	for _, img := range o.Images {
		if img.Arch == arch || img.Arch == "all" {
			return img, true
		}
	}
	return Image{}, false
}

// resolveDevices computes the inherited device support of the OS.  Rules
// follow libosinfo: devices are inherited from derives-from/clones parents,
// and a supported="false" link anywhere in the chain removes the device for
// that OS and its descendants (the nearest definition wins).
// resolveFirmwares inherits firmware entries from parent OSes.  The nearest
// definition for an architecture/type pair wins, and supported="false" in a
// child disables a firmware inherited from an ancestor, mirroring
// osinfo_os_get_firmware_list().
func (o *OS) resolveFirmwares() {
	seen := map[string]bool{}
	resolved := make([]Firmware, 0, len(o.ownFirmwares))
	for _, source := range append([]*OS{o}, o.related...) {
		for _, firmware := range source.ownFirmwares {
			key := firmware.Arch + "/" + firmware.Type
			if seen[key] {
				continue
			}
			seen[key] = true
			resolved = append(resolved, firmware)
		}
	}
	o.Firmwares = resolved
}

func (o *OS) resolveDevices() {
	state := map[string]bool{}
	for _, link := range o.DeviceLinks {
		if _, ok := state[link.ID]; !ok {
			state[link.ID] = link.Supported
		}
	}
	for _, parent := range o.related {
		for _, link := range parent.DeviceLinks {
			if _, ok := state[link.ID]; ok {
				continue
			}
			state[link.ID] = link.Supported
		}
	}
	o.deviceState = state

	o.resolvedDevs = o.resolvedDevs[:0]
	for id, supported := range state {
		if !supported {
			continue
		}
		device := o.db.Device(id)
		if device == nil {
			device = &Device{ID: id}
		}
		o.resolvedDevs = append(o.resolvedDevs, device)
	}
	sortDevices(o.resolvedDevs)
}

func toResources(r rawResources) Resources {
	return Resources{
		Arch:           NormalizeArch(r.Arch),
		Inherit:        parseBool(r.Inherit, false),
		Minimum:        toResourceSet(r.Minimum),
		Recommended:    toResourceSet(r.Recommended),
		Maximum:        toResourceSet(r.Maximum),
		NetworkInstall: toResourceSet(r.NetworkInstall),
	}
}

func toResourceSet(a *rawResourceAttr) ResourceSet {
	if a == nil {
		return ResourceSet{}
	}
	set := ResourceSet{}
	if a.NCPUs != nil {
		set.NCPUs = *a.NCPUs
	}
	if a.CPU != nil {
		set.CPU = *a.CPU
	}
	if a.RAM != nil {
		set.RAM = *a.RAM
	}
	if a.Storage != nil {
		set.Storage = *a.Storage
	}
	return set
}

func toMedia(m rawMedia) Media {
	media := Media{
		Arch:            NormalizeArch(m.Arch),
		URL:             strings.TrimSpace(m.URL),
		Live:            parseBool(m.Live, false),
		Installer:       parseBool(m.Installer, true),
		InstallerScript: parseBool(m.InstallerScript, true),
		Kernel:          strings.TrimSpace(m.Kernel),
		Initrd:          strings.TrimSpace(m.Initrd),
	}
	if m.Variant != nil {
		media.Variant = strings.TrimSpace(m.Variant.ID)
	}
	if m.ISO != nil {
		media.SystemID = strings.TrimSpace(m.ISO.SystemID)
		media.VolumeID = strings.TrimSpace(m.ISO.VolumeID)
		media.PublisherID = strings.TrimSpace(m.ISO.PublisherID)
		media.VolumeSize = uint64(parseUint(m.ISO.VolumeSize))
	}
	return media
}

func refIDs(refs []rawRef) []string {
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		id := strings.TrimSpace(r.ID)
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func appendUniqueStrings(dst []string, values ...string) []string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || containsString(dst, v) {
			continue
		}
		dst = append(dst, v)
	}
	return dst
}

func containsString(list []string, value string) bool {
	for _, v := range list {
		if v == value {
			return true
		}
	}
	return false
}

func setStringIfEmpty(dst *string, value string) {
	if *dst == "" && value != "" {
		*dst = value
	}
}

func appendFirmware(list []Firmware, f Firmware) []Firmware {
	for i := range list {
		if list[i].Arch == f.Arch && list[i].Type == f.Type {
			// Merge fragments: an explicit negative wins, and unsupported
			// entries are what matters for the "requires EFI" decision.
			if !f.Supported {
				list[i].Supported = false
			}
			list[i].Recommended = list[i].Recommended || f.Recommended
			return list
		}
	}
	return append(list, f)
}

func appendDriver(list []Driver, d Driver) []Driver {
	for _, existing := range list {
		if existing.Arch == d.Arch && existing.Location == d.Location &&
			existing.PreInstallable == d.PreInstallable && existing.Signed == d.Signed {
			return list
		}
	}
	return append(list, d)
}

func appendMedia(list []Media, m Media) []Media {
	for _, existing := range list {
		if existing == m {
			return list
		}
	}
	return append(list, m)
}

func appendTree(list []Tree, t Tree) []Tree {
	for _, existing := range list {
		if existing == t {
			return list
		}
	}
	return append(list, t)
}

func appendImage(list []Image, i Image) []Image {
	for _, existing := range list {
		if existing == i {
			return list
		}
	}
	return append(list, i)
}

// normalizeArch canonicalises architecture names used by osinfo and libvirt.
func NormalizeArch(arch string) string {
	arch = strings.ToLower(strings.TrimSpace(arch))
	switch arch {
	case "":
		return "all"
	case "i386", "i486", "i586":
		return "i686"
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	}
	return arch
}

func parseUint(value string) uint64 {
	var n uint64
	for _, r := range strings.TrimSpace(value) {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + uint64(r-'0')
	}
	return n
}
