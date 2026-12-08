// Package seed builds the cloud-init NoCloud seed ISO (volume label "cidata")
// that is uploaded to libvirt as a storage volume and attached to each runner
// VM as a read-only CD-ROM.
//
// The image is generated in pure Go with github.com/diskfs/go-diskfs; no
// genisoimage/xorriso dependency is needed.  Rock Ridge is enabled so the
// files keep their exact names (meta-data, user-data, network-config), which
// is what cloud-init looks for.
package seed

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/filesystem/iso9660"
)

// VolumeLabel is the filesystem label cloud-init's NoCloud datasource scans
// for.  NoCloud checks both "cidata" and "CIDATA".
const VolumeLabel = "cidata"

// MinimumSize is the smallest ISO we build.  It leaves plenty of room for
// long user-data documents.
const MinimumSize int64 = 1 << 20

// RequiredFiles are the files cloud-init insists on.
var RequiredFiles = []string{"meta-data", "user-data"}

// Build renders the seed ISO and returns its bytes.  The image is written to
// a temporary file first because go-diskfs works on disk images.
func Build(files map[string][]byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "gav-seed-")
	if err != nil {
		return nil, fmt.Errorf("creating temporary directory: %w", err)
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, "seed.iso")
	if err := Write(path, files); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// Write renders the seed ISO at path.
func Write(path string, files map[string][]byte) error {
	for _, name := range RequiredFiles {
		if _, ok := files[name]; !ok {
			return fmt.Errorf("seed is missing required file %q", name)
		}
	}
	if path == "" {
		return fmt.Errorf("empty seed path")
	}

	size := imageSize(files)
	img, err := diskfs.Create(path, size, diskfs.SectorSizeDefault)
	if err != nil {
		return fmt.Errorf("creating seed image %s: %w", path, err)
	}
	// ISO9660 logical blocks are 2048 bytes.
	img.LogicalBlocksize = 2048

	fs, err := img.CreateFilesystem(disk.FilesystemSpec{
		Partition:   0,
		FSType:      filesystem.TypeISO9660,
		VolumeLabel: VolumeLabel,
	})
	if err != nil {
		return fmt.Errorf("creating ISO9660 filesystem: %w", err)
	}
	defer fs.Close()

	if err := writeFiles(fs, files); err != nil {
		return err
	}

	iso, ok := fs.(*iso9660.FileSystem)
	if !ok {
		return fmt.Errorf("unexpected filesystem type %T", fs)
	}
	// go-diskfs >= 1.6 sets the ISO volume identifier through
	// FinalizeOptions (FilesystemSpec.VolumeLabel only applies to FAT).
	// cloud-init's NoCloud datasource scans for the "cidata" label.
	if err := iso.Finalize(iso9660.FinalizeOptions{
		RockRidge:        true,
		VolumeIdentifier: VolumeLabel,
	}); err != nil {
		return fmt.Errorf("finalizing ISO9660 filesystem: %w", err)
	}
	return nil
}

func writeFiles(fs filesystem.FileSystem, files map[string][]byte) error {
	names := make([]string, 0, len(files))
	for name := range files {
		if name != filepath.Base(name) {
			return fmt.Errorf("seed file %q must be at the image root", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		file, err := fs.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
		if err != nil {
			return fmt.Errorf("creating %s in seed image: %w", name, err)
		}
		if _, err := file.Write(files[name]); err != nil {
			file.Close()
			return fmt.Errorf("writing %s to seed image: %w", name, err)
		}
		if err := file.Close(); err != nil {
			return fmt.Errorf("closing %s in seed image: %w", name, err)
		}
	}
	return nil
}

func imageSize(files map[string][]byte) int64 {
	total := MinimumSize / 4
	for _, data := range files {
		total += int64(len(data))
	}
	size := total + total/2 + 256<<10
	if size < MinimumSize {
		size = MinimumSize
	}
	// Round up to the 2048-byte logical block size.
	const block = 2048
	size = (size + block - 1) / block * block
	return size
}
