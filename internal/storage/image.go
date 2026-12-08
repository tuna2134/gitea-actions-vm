package storage

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

// ImageInfo describes a local cloud image without invoking qemu-img.
type ImageInfo struct {
	Path        string
	Format      string
	VirtualSize uint64
	FileSize    uint64
	Fingerprint string
}

// qcow2 header layout (see docs/interop/qcow2.txt):
//
//	0  magic      "QFI\xfb"
//	4  version    uint32 (2 or 3)
//	8  backing offset
//	16 backing size
//	24 cluster bits
//	28 size       uint64 (virtual disk size, big endian)
const (
	qcow2Magic  = 0x514649fb
	qcow2Header = 32
)

// InspectImage detects qcow2 vs raw, reads the virtual size out of the qcow2
// header and computes a content fingerprint used to name the base volume.
func InspectImage(path string) (ImageInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return ImageInfo{}, fmt.Errorf("opening base image %s: %w", path, err)
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return ImageInfo{}, fmt.Errorf("stat %s: %w", path, err)
	}
	if stat.IsDir() {
		return ImageInfo{}, fmt.Errorf("base image %s is a directory", path)
	}
	if stat.Size() == 0 {
		return ImageInfo{}, fmt.Errorf("base image %s is empty", path)
	}

	info := ImageInfo{Path: path, FileSize: uint64(stat.Size())}
	header := make([]byte, qcow2Header)
	n, err := io.ReadFull(file, header)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return ImageInfo{}, fmt.Errorf("reading %s: %w", path, err)
	}
	header = header[:n]

	if len(header) >= qcow2Header && binary.BigEndian.Uint32(header[0:4]) == qcow2Magic {
		version := binary.BigEndian.Uint32(header[4:8])
		if version != 2 && version != 3 {
			return ImageInfo{}, fmt.Errorf("base image %s is qcow2 version %d, only versions 2 and 3 are supported", path, version)
		}
		virtual := binary.BigEndian.Uint64(header[24:32])
		if virtual == 0 {
			return ImageInfo{}, fmt.Errorf("base image %s has a zero virtual size", path)
		}
		info.Format = "qcow2"
		info.VirtualSize = virtual
	} else {
		info.Format = "raw"
		info.VirtualSize = info.FileSize
	}

	fingerprint, err := fingerprintFile(file, info.FileSize)
	if err != nil {
		return ImageInfo{}, err
	}
	info.Fingerprint = fingerprint
	if strings.EqualFold(info.Format, "qcow2") && info.VirtualSize < info.FileSize {
		return ImageInfo{}, fmt.Errorf("base image %s reports virtual size %d smaller than its file size %d", path, info.VirtualSize, info.FileSize)
	}
	return info, nil
}

// fingerprintFile hashes the size plus the first and last MiB of the image.
// Cloud images are hundreds of megabytes; hashing head and tail keeps the
// fingerprint cheap while still detecting a replaced image.
func fingerprintFile(file *os.File, size uint64) (string, error) {
	const window = 1 << 20
	hash := sha256.New()

	var sizeBuf [8]byte
	binary.LittleEndian.PutUint64(sizeBuf[:], size)
	if _, err := hash.Write(sizeBuf[:]); err != nil {
		return "", err
	}

	head := window
	if uint64(head) > size {
		head = int(size)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if _, err := io.CopyN(hash, file, int64(head)); err != nil && err != io.EOF {
		return "", err
	}

	tail := window
	if uint64(tail) > size {
		tail = int(size)
	}
	if _, err := file.Seek(-int64(tail), io.SeekEnd); err != nil {
		return "", err
	}
	if _, err := io.CopyN(hash, file, int64(tail)); err != nil && err != io.EOF {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil))[:12], nil
}
