// Package storage manages the libvirt storage pool and volumes used by the
// runner VMs.
//
// Nothing is stored on the host filesystem directly: the base cloud image is
// uploaded once as a libvirt volume, every runner gets a qcow2 volume backed
// by that base volume and resized to the requested disk size, and the
// cloud-init seed is uploaded as a small read-only ISO volume.  libvirt then
// owns permissions and creates the backing chain with correct ownership when
// the domain starts.
package storage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"libvirt.org/go/libvirt"
	"libvirt.org/libvirt-go-xml"
)

// Manager wraps one libvirt storage pool.
type Manager struct {
	conn *libvirt.Connect
	pool *libvirt.StoragePool
	name string
	dir  string
}

// Volume is the subset of libvirt volume information GAV needs.
type Volume struct {
	Name     string
	Path     string
	Format   string
	Capacity uint64
}

// Open looks up the storage pool name, creating it as a directory pool at dir
// when it does not exist yet, and makes sure it is running.
func Open(conn *libvirt.Connect, name, dir string) (*Manager, error) {
	if conn == nil {
		return nil, errors.New("storage: nil libvirt connection")
	}
	if strings.TrimSpace(name) == "" || strings.TrimSpace(dir) == "" {
		return nil, errors.New("storage: pool name and directory must not be empty")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("storage: resolving %s: %w", dir, err)
	}

	pool, err := conn.LookupStoragePoolByName(name)
	if err != nil {
		if !IsNotFound(err) {
			return nil, fmt.Errorf("storage: looking up pool %q: %w", name, err)
		}
		pool, err = definePool(conn, name, absDir)
		if err != nil {
			return nil, err
		}
	}

	manager := &Manager{conn: conn, pool: pool, name: name, dir: absDir}
	if err := manager.ensureRunning(); err != nil {
		manager.Close()
		return nil, err
	}
	if err := manager.verifyTarget(); err != nil {
		manager.Close()
		return nil, err
	}
	// Pick up volumes created outside this process (for example by a
	// previous run).
	if err := manager.pool.Refresh(0); err != nil {
		manager.Close()
		return nil, fmt.Errorf("storage: refreshing pool %q: %w", name, err)
	}
	if err := manager.pool.SetAutostart(true); err != nil {
		// Autostart is a convenience; a user without permission to change
		// it can still manage the pool.
		_ = err
	}
	return manager, nil
}

func definePool(conn *libvirt.Connect, name, dir string) (*libvirt.StoragePool, error) {
	xmlDoc, err := (&libvirtxml.StoragePool{
		Type: "dir",
		Name: name,
		Target: &libvirtxml.StoragePoolTarget{
			Path: dir,
		},
	}).Marshal()
	if err != nil {
		return nil, fmt.Errorf("storage: rendering pool XML: %w", err)
	}
	pool, err := conn.StoragePoolDefineXML(xmlDoc, 0)
	if err != nil {
		return nil, fmt.Errorf("storage: defining pool %q at %s: %w", name, dir, err)
	}
	// Build creates the directory.  It is fine if the directory already
	// exists, so failures are only reported when the pool cannot start
	// afterwards.
	_ = pool.Build(0)
	return pool, nil
}

func (m *Manager) ensureRunning() error {
	info, err := m.pool.GetInfo()
	if err != nil {
		return fmt.Errorf("storage: querying pool %q: %w", m.name, err)
	}
	if info.State == libvirt.STORAGE_POOL_RUNNING {
		return nil
	}
	if err := m.pool.Create(0); err != nil && !strings.Contains(err.Error(), "already active") {
		return fmt.Errorf("storage: starting pool %q: %w", m.name, err)
	}
	return nil
}

func (m *Manager) verifyTarget() error {
	doc, err := m.pool.GetXMLDesc(0)
	if err != nil {
		return fmt.Errorf("storage: reading pool %q XML: %w", m.name, err)
	}
	var def libvirtxml.StoragePool
	if err := def.Unmarshal(doc); err != nil {
		return fmt.Errorf("storage: parsing pool %q XML: %w", m.name, err)
	}
	if def.Type != "dir" {
		return fmt.Errorf("storage: pool %q is of type %q, want dir", m.name, def.Type)
	}
	if def.Target == nil || def.Target.Path == "" {
		return fmt.Errorf("storage: pool %q has no target path", m.name)
	}
	actual, err := filepath.Abs(def.Target.Path)
	if err != nil {
		return fmt.Errorf("storage: resolving pool target %s: %w", def.Target.Path, err)
	}
	if actual != m.dir {
		return fmt.Errorf("storage: pool %q points at %s, but GAV_STORAGE_DIR is %s", m.name, actual, m.dir)
	}
	return nil
}

// Name returns the pool name.
func (m *Manager) Name() string { return m.name }

// Dir returns the pool directory.
func (m *Manager) Dir() string { return m.dir }

// Refresh re-reads the pool's volume list.
func (m *Manager) Refresh() error { return m.pool.Refresh(0) }

// Close frees the pool handle.  The connection itself stays open.
func (m *Manager) Close() {
	if m.pool != nil {
		_ = m.pool.Free()
		m.pool = nil
	}
}

// LookupVolume returns a volume by name.
func (m *Manager) LookupVolume(name string) (Volume, error) {
	vol, err := m.pool.LookupStorageVolByName(name)
	if err != nil {
		return Volume{}, err
	}
	defer vol.Free()
	return describeVolume(vol)
}

// DeleteVolume removes a volume.  A missing volume is not an error.
func (m *Manager) DeleteVolume(name string) error {
	vol, err := m.pool.LookupStorageVolByName(name)
	if err != nil {
		if IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("storage: looking up volume %q: %w", name, err)
	}
	defer vol.Free()
	if err := vol.Delete(libvirt.STORAGE_VOL_DELETE_NORMAL); err != nil && !IsNotFound(err) {
		return fmt.Errorf("storage: deleting volume %q: %w", name, err)
	}
	return nil
}

// EnsureBase uploads localPath as a volume unless an identical base volume
// (same content fingerprint) is already present, and returns it.
func (m *Manager) EnsureBase(localPath, osID, arch string) (Volume, error) {
	info, err := InspectImage(localPath)
	if err != nil {
		return Volume{}, err
	}
	name := baseVolumeName(osID, arch, info.Fingerprint, info.Format)

	if existing, err := m.LookupVolume(name); err == nil {
		if existing.Capacity != info.VirtualSize {
			return Volume{}, fmt.Errorf("storage: base volume %s exists with capacity %d, want %d; delete it (or use another pool) and retry",
				name, existing.Capacity, info.VirtualSize)
		}
		if existing.Format != info.Format {
			return Volume{}, fmt.Errorf("storage: base volume %s has format %s, want %s", name, existing.Format, info.Format)
		}
		if readable, mode := m.baseVolumeReadable(name); !readable {
			return Volume{}, fmt.Errorf("storage: base volume %s has mode %s and is not readable by the QEMU user; delete it (virsh vol-delete --pool %s %s) and retry", name, mode, m.name, name)
		}
		return existing, nil
	} else if !IsNotFound(err) {
		return Volume{}, err
	}

	// The base volume is the backing file of every runner disk.  libvirt
	// chowns the volumes referenced by a domain, but not this backing file,
	// so it must be readable by the QEMU user (libvirt-qemu).  Setting the
	// permissions in the volume XML is the only way to make libvirt create
	// it with a mode other than 0600.
	vol, err := m.createVolume(name, info.Format, info.VirtualSize, "0644")
	if err != nil {
		return Volume{}, fmt.Errorf("storage: creating base volume %s: %w", name, err)
	}
	source, err := os.Open(localPath)
	if err != nil {
		_ = m.DeleteVolume(name)
		return Volume{}, fmt.Errorf("storage: opening base image %s: %w", localPath, err)
	}
	defer source.Close()

	if err := m.upload(vol, source, info.FileSize); err != nil {
		_ = m.DeleteVolume(name)
		return Volume{}, fmt.Errorf("storage: uploading base image to %s: %w", name, err)
	}
	if err := m.pool.Refresh(0); err != nil {
		return Volume{}, fmt.Errorf("storage: refreshing pool after base upload: %w", err)
	}
	return describeVolume(vol)
}

// CreateRootVolume creates a qcow2 volume backed by base and resized to
// capacity bytes.  libvirt creates the qcow2 with the base volume as its
// backing store; the explicit Resize is what grows the guest disk beyond the
// size of the cloud image.
func (m *Manager) CreateRootVolume(name string, base Volume, capacity uint64) (Volume, error) {
	if base.Format != "qcow2" {
		return Volume{}, fmt.Errorf("storage: base volume format is %s, only qcow2 can be resized", base.Format)
	}
	if capacity < base.Capacity {
		return Volume{}, fmt.Errorf("storage: requested disk size %d is smaller than the base image %d", capacity, base.Capacity)
	}

	backingPath := base.Path
	doc, err := (&libvirtxml.StorageVolume{
		Type:     "file",
		Name:     name,
		Capacity: &libvirtxml.StorageVolumeSize{Unit: "bytes", Value: capacity},
		Target: &libvirtxml.StorageVolumeTarget{
			Format: &libvirtxml.StorageVolumeTargetFormat{Type: "qcow2"},
		},
		BackingStore: &libvirtxml.StorageVolumeBackingStore{
			Path:   backingPath,
			Format: &libvirtxml.StorageVolumeTargetFormat{Type: "qcow2"},
		},
	}).Marshal()
	if err != nil {
		return Volume{}, fmt.Errorf("storage: rendering volume XML: %w", err)
	}

	vol, err := m.pool.StorageVolCreateXML(doc, 0)
	if err != nil {
		return Volume{}, fmt.Errorf("storage: creating volume %s: %w", name, err)
	}
	if err := vol.Resize(capacity, 0); err != nil {
		_ = vol.Free()
		_ = m.DeleteVolume(name)
		return Volume{}, fmt.Errorf("storage: resizing volume %s to %d bytes: %w", name, capacity, err)
	}
	if err := m.pool.Refresh(0); err != nil {
		return Volume{}, fmt.Errorf("storage: refreshing pool after creating %s: %w", name, err)
	}
	return describeVolume(vol)
}

// UploadVolume creates a volume with the given format and capacity and
// uploads data into it.  It is used for the cloud-init seed ISO.
func (m *Manager) UploadVolume(name, format string, capacity uint64, data []byte) (Volume, error) {
	vol, err := m.createVolume(name, format, capacity, "")
	if err != nil {
		return Volume{}, fmt.Errorf("storage: creating volume %s: %w", name, err)
	}
	if err := m.upload(vol, bytes.NewReader(data), uint64(len(data))); err != nil {
		_ = m.DeleteVolume(name)
		return Volume{}, fmt.Errorf("storage: uploading %s: %w", name, err)
	}
	if err := m.pool.Refresh(0); err != nil {
		return Volume{}, fmt.Errorf("storage: refreshing pool after uploading %s: %w", name, err)
	}
	return describeVolume(vol)
}

// baseVolumeReadable reports whether the base volume is readable by the QEMU
// user.  libvirt creates volumes 0600 by default and only chowns volumes that
// are referenced by a domain, so the backing file has to be given an explicit
// 0644 mode at creation time.  This check turns a confusing "permission
// denied" from qemu into an actionable message.
func (m *Manager) baseVolumeReadable(name string) (bool, string) {
	vol, err := m.pool.LookupStorageVolByName(name)
	if err != nil {
		return true, ""
	}
	defer vol.Free()
	doc, err := vol.GetXMLDesc(0)
	if err != nil {
		return true, ""
	}
	var def libvirtxml.StorageVolume
	if err := def.Unmarshal(doc); err != nil || def.Target == nil || def.Target.Permissions == nil {
		return true, ""
	}
	mode := strings.TrimSpace(def.Target.Permissions.Mode)
	if mode == "" {
		return true, mode
	}
	parsed, err := strconv.ParseUint(strings.TrimPrefix(mode, "0o"), 8, 32)
	if err != nil {
		return true, mode
	}
	return parsed&0o004 != 0 || parsed&0o044 != 0, mode
}

func (m *Manager) createVolume(name, format string, capacity uint64, mode string) (*libvirt.StorageVol, error) {
	target := &libvirtxml.StorageVolumeTarget{
		Format: &libvirtxml.StorageVolumeTargetFormat{Type: format},
	}
	if mode != "" {
		target.Permissions = &libvirtxml.StorageVolumeTargetPermissions{Mode: mode}
	}
	doc, err := (&libvirtxml.StorageVolume{
		Type:     "file",
		Name:     name,
		Capacity: &libvirtxml.StorageVolumeSize{Unit: "bytes", Value: capacity},
		Target:   target,
	}).Marshal()
	if err != nil {
		return nil, err
	}
	return m.pool.StorageVolCreateXML(doc, 0)
}

// upload streams exactly size bytes from source into vol.
func (m *Manager) upload(vol *libvirt.StorageVol, source io.Reader, size uint64) error {
	stream, err := m.conn.NewStream(0)
	if err != nil {
		return fmt.Errorf("creating stream: %w", err)
	}
	defer stream.Free()

	if err := vol.Upload(stream, 0, size, 0); err != nil {
		_ = stream.Abort()
		return fmt.Errorf("starting upload: %w", err)
	}

	var sent uint64
	buf := make([]byte, 1<<20)
	err = stream.SendAll(func(_ *libvirt.Stream, nbytes int) ([]byte, error) {
		if sent >= size {
			return []byte{}, nil
		}
		want := nbytes
		if want <= 0 || uint64(want) > size-sent {
			want = int(size - sent)
		}
		if want > len(buf) {
			want = len(buf)
		}
		n, readErr := io.ReadFull(source, buf[:want])
		if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		sent += uint64(n)
		if n == 0 {
			return []byte{}, nil
		}
		return buf[:n], nil
	})
	if err != nil {
		_ = stream.Abort()
		return fmt.Errorf("sending data: %w", err)
	}
	if sent != size {
		return fmt.Errorf("sent %d bytes, wanted %d", sent, size)
	}
	if err := stream.Finish(); err != nil {
		return fmt.Errorf("finishing stream: %w", err)
	}
	return nil
}

func describeVolume(vol *libvirt.StorageVol) (Volume, error) {
	name, err := vol.GetName()
	if err != nil {
		return Volume{}, fmt.Errorf("reading volume name: %w", err)
	}
	path, err := vol.GetPath()
	if err != nil {
		return Volume{}, fmt.Errorf("reading volume path: %w", err)
	}
	info, err := vol.GetInfo()
	if err != nil {
		return Volume{}, fmt.Errorf("reading volume info: %w", err)
	}
	format := ""
	if doc, err := vol.GetXMLDesc(0); err == nil {
		var def libvirtxml.StorageVolume
		if err := def.Unmarshal(doc); err == nil && def.Target != nil && def.Target.Format != nil {
			format = def.Target.Format.Type
		}
	}
	return Volume{Name: name, Path: path, Format: format, Capacity: info.Capacity}, nil
}

func baseVolumeName(osID, arch, fingerprint, format string) string {
	return fmt.Sprintf("base-%s-%s-%s.%s", sanitize(osID), sanitize(arch), fingerprint, format)
}

// sanitize keeps volume names within libvirt's allowed alphabet.
func sanitize(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "unknown"
	}
	return out
}

// IsNotFound reports whether err is libvirt's "no such domain/pool/volume"
// error.
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	var libvirtErr libvirt.Error
	if errors.As(err, &libvirtErr) {
		switch libvirtErr.Code {
		case libvirt.ERR_NO_DOMAIN, libvirt.ERR_NO_STORAGE_POOL, libvirt.ERR_NO_STORAGE_VOL:
			return true
		}
	}
	return false
}
