// Package osinfo reads and queries the libosinfo operating system database.
//
// The database is a set of XML files (osinfo-db) describing operating
// systems: their ids, names, architectures, installation media, hardware
// requirements and the devices they support.  The XML schema is maintained by
// the libosinfo project (https://libosinfo.org/).
//
// Both the installed layout (/usr/share/osinfo/{os,device}) and a git
// checkout (data/os, data/device) are supported, including files that still
// carry the .xml.in suffix used in the source tree.
package osinfo

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
)

// DB is a loaded osinfo database.
type DB struct {
	// OSes holds every operating system definition, sorted by short id.
	OSes []*OS
	// Devices holds the device database keyed by device id.
	Devices map[string]*Device
	// Path is the resolved database root that was loaded.
	Path string
	// Warnings collects non fatal problems found while loading (unknown
	// parent references, unparsable files, duplicate ids, ...).
	Warnings []string

	byID      map[string]*OS
	byShortID map[string]*OS
	byName    map[string]*OS
}

// Load reads an osinfo database from a directory.  root may point at the
// database root (the directory containing "os" and "device"), at the "data"
// directory of an osinfo-db git checkout, or directly at a data directory.
func Load(root string) (*DB, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("osinfo database path is empty")
	}
	return LoadFS(os.DirFS(root), ".")
}

// LoadFS reads an osinfo database from any file system.  It is meant for
// programs that ship the database inside the binary (embed.FS) or read it
// from a container image; see Load for the directory based variant.
func LoadFS(fsys fs.FS, root string) (*DB, error) {
	if fsys == nil {
		return nil, errors.New("osinfo database file system is nil")
	}
	base, err := resolveBase(fsys, root)
	if err != nil {
		return nil, err
	}

	db := &DB{
		Devices:   map[string]*Device{},
		Path:      base,
		byID:      map[string]*OS{},
		byShortID: map[string]*OS{},
		byName:    map[string]*OS{},
	}

	var order []*OS
	osFiles, err := xmlFiles(fsys, path.Join(base, "os"))
	if err != nil {
		return nil, fmt.Errorf("scanning osinfo os directory: %w", err)
	}
	for _, file := range osFiles {
		oses, _, err := parseFile(fsys, file)
		if err != nil {
			db.warnf("skipping %s: %v", file, err)
			continue
		}
		for _, raw := range oses {
			id := strings.TrimSpace(raw.ID)
			if id == "" {
				db.warnf("skipping OS without id in %s", file)
				continue
			}
			existing, ok := db.byID[id]
			if !ok {
				existing = &OS{ID: id}
				db.byID[id] = existing
				order = append(order, existing)
			}
			existing.mergeFragment(raw)
		}
	}
	if len(order) == 0 {
		return nil, fmt.Errorf("no operating systems found in %s", base)
	}

	deviceFiles, err := xmlFiles(fsys, path.Join(base, "device"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("scanning osinfo device directory: %w", err)
	}
	for _, file := range deviceFiles {
		_, devices, err := parseFile(fsys, file)
		if err != nil {
			db.warnf("skipping %s: %v", file, err)
			continue
		}
		for _, raw := range devices {
			db.mergeDevice(rawDeviceToDevice(raw))
		}
	}

	db.OSes = order
	sort.SliceStable(db.OSes, func(i, j int) bool {
		a, b := db.OSes[i], db.OSes[j]
		if as, bs := strings.ToLower(a.ShortID()), strings.ToLower(b.ShortID()); as != bs {
			return as < bs
		}
		return a.Name < b.Name
	})

	db.index()
	for _, o := range db.OSes {
		o.db = db
		o.related = db.relatedFor(o)
		o.resolveFirmwares()
		o.resolveDevices()
	}
	return db, nil
}

// OSByID returns the OS with the given full osinfo id, or nil.
func (db *DB) OSByID(id string) *OS {
	return db.byID[strings.TrimSpace(id)]
}

// Device returns the device with the given id, or nil.
func (db *DB) Device(id string) *Device {
	return db.Devices[strings.TrimSpace(id)]
}

// Lookup resolves an OS by full id, short id or (unique) name.  Short ids and
// names are matched case-insensitively.
func (db *DB) Lookup(query string) (*OS, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("empty operating system name")
	}
	if o := db.OSByID(q); o != nil {
		return o, nil
	}
	if o := db.byShortID[strings.ToLower(q)]; o != nil {
		return o, nil
	}
	if o := db.byName[strings.ToLower(q)]; o != nil {
		return o, nil
	}
	if suggestions := db.suggest(q); len(suggestions) > 0 {
		return nil, fmt.Errorf("unknown operating system %q (did you mean: %s?)", query, strings.Join(suggestions, ", "))
	}
	return nil, fmt.Errorf("unknown operating system %q", query)
}

func (db *DB) suggest(query string) []string {
	q := strings.ToLower(query)
	var prefix, contains []string
	for _, o := range db.OSes {
		short := strings.ToLower(o.ShortID())
		switch {
		case strings.HasPrefix(short, q):
			prefix = append(prefix, o.ShortID())
		case strings.Contains(short, q):
			contains = append(contains, o.ShortID())
		}
	}
	out := append(prefix, contains...)
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func (db *DB) index() {
	for _, o := range db.OSes {
		for _, short := range o.ShortIDs {
			key := strings.ToLower(strings.TrimSpace(short))
			if key == "" {
				continue
			}
			if other, ok := db.byShortID[key]; ok && other != o {
				db.warnf("duplicate short id %q used by %s and %s", short, other.ID, o.ID)
				continue
			}
			db.byShortID[key] = o
		}
		// Names are not unique (Fedora CoreOS variants share one), so the
		// first OS wins and the ambiguity is not reported as a warning.
		if name := strings.ToLower(o.Name); name != "" {
			if _, ok := db.byName[name]; !ok {
				db.byName[name] = o
			}
		}
	}
}

// relatedFor returns the transitive parents of o, nearest first.  Libosinfo
// only follows derives-from and clones for inheritance.
func (db *DB) relatedFor(o *OS) []*OS {
	seen := map[string]bool{o.ID: true}
	var out []*OS
	queue := []*OS{o}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, id := range cur.ParentIDs() {
			if seen[id] {
				continue
			}
			parent := db.OSByID(id)
			if parent == nil {
				db.warnf("OS %s references unknown parent %q", o.ID, id)
				seen[id] = true
				continue
			}
			seen[id] = true
			out = append(out, parent)
			queue = append(queue, parent)
		}
	}
	return out
}

func (db *DB) mergeDevice(device *Device) {
	if device.ID == "" {
		return
	}
	existing, ok := db.Devices[device.ID]
	if !ok {
		db.Devices[device.ID] = device
		return
	}
	setStringIfEmpty(&existing.Name, device.Name)
	setStringIfEmpty(&existing.Class, device.Class)
	setStringIfEmpty(&existing.BusType, device.BusType)
	setStringIfEmpty(&existing.Vendor, device.Vendor)
	setStringIfEmpty(&existing.Product, device.Product)
}

func (db *DB) warnf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	for _, existing := range db.Warnings {
		if existing == msg {
			return
		}
	}
	db.Warnings = append(db.Warnings, msg)
}

func rawDeviceToDevice(raw rawDevice) *Device {
	return &Device{
		ID:      strings.TrimSpace(raw.ID),
		Name:    localizedValue(raw.Name),
		Class:   strings.TrimSpace(raw.Class),
		BusType: strings.TrimSpace(raw.BusType),
		Vendor:  localizedValue(raw.Vendor),
		Product: localizedValue(raw.Product),
	}
}

func sortDevices(devices []*Device) {
	sort.SliceStable(devices, func(i, j int) bool {
		a, b := devices[i], devices[j]
		if a.Class != b.Class {
			return a.Class < b.Class
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
}

func resolveBase(fsys fs.FS, root string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		root = "."
	}
	for _, candidate := range []string{root, path.Join(root, "data")} {
		if isDir(fsys, path.Join(candidate, "os")) || isDir(fsys, path.Join(candidate, "device")) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no osinfo database found at %q (expected os/ and device/ directories, or data/os in a git checkout)", root)
}

func isDir(fsys fs.FS, dir string) bool {
	info, err := fs.Stat(fsys, dir)
	return err == nil && info.IsDir()
}

// xmlFiles returns every osinfo XML file below dir, including templates from
// the source tree (.xml.in).
func xmlFiles(fsys fs.FS, dir string) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != dir && strings.HasPrefix(entry.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		name := entry.Name()
		// Files ending in .xml.in.in are distro specific templates with
		// unresolved {{ ... }} placeholders; they are not valid input.
		if strings.HasSuffix(name, ".xml.in.in") {
			return nil
		}
		if strings.HasSuffix(name, ".xml") || strings.HasSuffix(name, ".xml.in") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}
