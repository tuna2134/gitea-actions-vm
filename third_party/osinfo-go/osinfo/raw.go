package osinfo

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

// xmlNamespace is the XML namespace used for xml:lang attributes.
const xmlNamespace = "http://www.w3.org/XML/1998/namespace"

// rawDocument is the top level <libosinfo> document found in every file of
// the osinfo database.  A single file can contain several <os> and <device>
// entries; the same entity may also be spread over several files, which is
// why DB loading merges fragments by ID.
type rawDocument struct {
	XMLName xml.Name    `xml:"libosinfo"`
	Version string      `xml:"version,attr"`
	OSes    []rawOS     `xml:"os"`
	Devices []rawDevice `xml:"device"`
}

// rawOS mirrors the <os> element of osinfo.rng.  Elements that we do not
// consume are simply ignored by encoding/xml.
type rawOS struct {
	ID            string         `xml:"id,attr"`
	ShortIDs      []string       `xml:"short-id"`
	Name          []rawLocalized `xml:"name"`
	Version       string         `xml:"version"`
	Vendor        []rawLocalized `xml:"vendor"`
	Family        string         `xml:"family"`
	Distro        string         `xml:"distro"`
	Codename      string         `xml:"codename"`
	ReleaseDate   string         `xml:"release-date"`
	EOLDate       string         `xml:"eol-date"`
	ReleaseStatus string         `xml:"release-status"`

	DerivesFrom []rawRef `xml:"derives-from"`
	Upgrades    []rawRef `xml:"upgrades"`
	Clones      []rawRef `xml:"clones"`

	Variants   []rawVariant   `xml:"variant"`
	Resources  []rawResources `xml:"resources"`
	DeviceLink []rawLink      `xml:"devices>device"`
	Firmwares  []rawFirmware  `xml:"firmware"`
	Drivers    []rawDriver    `xml:"driver"`
	Media      []rawMedia     `xml:"media"`
	Trees      []rawTree      `xml:"tree"`
	Images     []rawImage     `xml:"image"`

	CloudImageUsername string `xml:"cloud-image-username"`
	KernelURLArgument  string `xml:"kernel-url-argument"`
}

type rawLocalized struct {
	Lang  string `xml:"http://www.w3.org/XML/1998/namespace lang,attr"`
	Value string `xml:",chardata"`
}

func localizedValue(values []rawLocalized) string {
	for _, v := range values {
		if v.Lang == "" {
			return strings.TrimSpace(v.Value)
		}
	}
	if len(values) > 0 {
		return strings.TrimSpace(values[0].Value)
	}
	return ""
}

type rawRef struct {
	ID string `xml:"id,attr"`
}

type rawVariant struct {
	ID   string         `xml:"id,attr"`
	Name []rawLocalized `xml:"name"`
}

type rawResources struct {
	Arch           string           `xml:"arch,attr"`
	Inherit        string           `xml:"inherit,attr"`
	Minimum        *rawResourceAttr `xml:"minimum"`
	Recommended    *rawResourceAttr `xml:"recommended"`
	Maximum        *rawResourceAttr `xml:"maximum"`
	NetworkInstall *rawResourceAttr `xml:"network-install"`
}

type rawResourceAttr struct {
	NCPUs   *int    `xml:"n-cpus"`
	CPU     *uint64 `xml:"cpu"`
	RAM     *uint64 `xml:"ram"`
	Storage *uint64 `xml:"storage"`
}

type rawLink struct {
	ID        string `xml:"id,attr"`
	Supported string `xml:"supported,attr"`
}

type rawFirmware struct {
	Arch        string `xml:"arch,attr"`
	Type        string `xml:"type,attr"`
	Supported   string `xml:"supported,attr"`
	Recommended string `xml:"recommended,attr"`
}

type rawDriver struct {
	Arch           string   `xml:"arch,attr"`
	Location       string   `xml:"location,attr"`
	Signed         string   `xml:"signed,attr"`
	PreInstallable string   `xml:"pre-installable,attr"`
	Priority       string   `xml:"priority,attr"`
	Files          []string `xml:"file"`
	Devices        []rawRef `xml:"device"`
}

type rawMedia struct {
	Arch            string  `xml:"arch,attr"`
	Live            string  `xml:"live,attr"`
	Installer       string  `xml:"installer,attr"`
	InstallerScript string  `xml:"installer-script,attr"`
	Variant         *rawRef `xml:"variant"`
	URL             string  `xml:"url"`
	ISO             *rawISO `xml:"iso"`
	Kernel          string  `xml:"kernel"`
	Initrd          string  `xml:"initrd"`
}

type rawISO struct {
	SystemID    string `xml:"system-id"`
	VolumeID    string `xml:"volume-id"`
	PublisherID string `xml:"publisher-id"`
	VolumeSize  string `xml:"volume-size"`
}

type rawTree struct {
	Arch string       `xml:"arch,attr"`
	URL  string       `xml:"url"`
	Info *rawTreeinfo `xml:"treeinfo"`
}

type rawTreeinfo struct {
	Family  string `xml:"family"`
	Version string `xml:"version"`
	Arch    string `xml:"arch"`
}

type rawImage struct {
	Arch      string `xml:"arch,attr"`
	Format    string `xml:"format,attr"`
	CloudInit string `xml:"cloud-init,attr"`
	URL       string `xml:"url"`
}

type rawDevice struct {
	ID        string         `xml:"id,attr"`
	Name      []rawLocalized `xml:"name"`
	Class     string         `xml:"class"`
	BusType   string         `xml:"bus-type"`
	Vendor    []rawLocalized `xml:"vendor"`
	VendorID  string         `xml:"vendor-id"`
	Product   []rawLocalized `xml:"product"`
	ProductID string         `xml:"product-id"`
}

// parseFile decodes one osinfo database file.  Both <libosinfo> documents and
// bare <os>/<device> roots are accepted.
func parseFile(fsys fs.FS, path string) (oses []rawOS, devices []rawDevice, err error) {
	data, err := fs.ReadFile(fsys, path)
	if err != nil {
		return nil, nil, err
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, fmt.Errorf("%s: empty file", path)
	}

	root, err := rootElement(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}

	switch root {
	case "libosinfo":
		var doc rawDocument
		if err := xml.Unmarshal(data, &doc); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		return doc.OSes, doc.Devices, nil
	case "os":
		var one rawOS
		if err := xml.Unmarshal(data, &one); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		return []rawOS{one}, nil, nil
	case "device":
		var one rawDevice
		if err := xml.Unmarshal(data, &one); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		return nil, []rawDevice{one}, nil
	default:
		return nil, nil, fmt.Errorf("%s: unexpected root element <%s>", path, root)
	}
}

func rootElement(data []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		if start, ok := tok.(xml.StartElement); ok {
			return start.Name.Local, nil
		}
	}
}

// parseBool interprets the boolean attributes used by the osinfo schema.
// Absent or unparsable values yield def.
func parseBool(value string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		return def
	}
}

func parseInt(value string) int {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0
	}
	return n
}
