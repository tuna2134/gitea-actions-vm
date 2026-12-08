package storage

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func writeQcow2(t *testing.T, path string, virtualSize uint64, version uint32) {
	t.Helper()
	buf := make([]byte, 8192)
	binary.BigEndian.PutUint32(buf[0:4], qcow2Magic)
	binary.BigEndian.PutUint32(buf[4:8], version)
	binary.BigEndian.PutUint32(buf[20:24], 16) // cluster_bits
	binary.BigEndian.PutUint64(buf[24:32], virtualSize)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInspectQcow2(t *testing.T) {
	const virtual = uint64(10 << 30)
	path := filepath.Join(t.TempDir(), "base.qcow2")
	writeQcow2(t, path, virtual, 3)

	info, err := InspectImage(path)
	if err != nil {
		t.Fatalf("InspectImage: %v", err)
	}
	if info.Format != "qcow2" {
		t.Errorf("Format = %q", info.Format)
	}
	if info.VirtualSize != virtual {
		t.Errorf("VirtualSize = %d, want %d", info.VirtualSize, virtual)
	}
	if info.FileSize != 8192 {
		t.Errorf("FileSize = %d, want 8192", info.FileSize)
	}
	if len(info.Fingerprint) != 12 {
		t.Errorf("Fingerprint = %q, want 12 hex characters", info.Fingerprint)
	}
}

func TestInspectRaw(t *testing.T) {
	path := filepath.Join(t.TempDir(), "base.img")
	data := make([]byte, 4096)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := InspectImage(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Format != "raw" || info.VirtualSize != 4096 {
		t.Fatalf("info = %+v", info)
	}
}

func TestUnsupportedQcow2Version(t *testing.T) {
	path := filepath.Join(t.TempDir(), "base.qcow2")
	writeQcow2(t, path, 1<<30, 1)
	if _, err := InspectImage(path); err == nil {
		t.Fatal("InspectImage accepted qcow2 version 1")
	}
}

func TestFingerprintDetectsChanges(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.qcow2")
	second := filepath.Join(dir, "second.qcow2")
	writeQcow2(t, first, 1<<30, 3)
	writeQcow2(t, second, 1<<30, 3)

	a, err := InspectImage(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := InspectImage(second)
	if err != nil {
		t.Fatal(err)
	}
	if a.Fingerprint != b.Fingerprint {
		t.Fatalf("identical images have different fingerprints: %s vs %s", a.Fingerprint, b.Fingerprint)
	}

	// Change a header byte in the second image; the fingerprint must change.
	data, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	data[64] ^= 0xff
	if err := os.WriteFile(second, data, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := InspectImage(second)
	if err != nil {
		t.Fatal(err)
	}
	if a.Fingerprint == c.Fingerprint {
		t.Fatal("fingerprint did not change after modifying the image")
	}
}

func TestInspectRejectsDirectoryAndEmptyFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := InspectImage(dir); err == nil {
		t.Fatal("InspectImage accepted a directory")
	}
	empty := filepath.Join(dir, "empty.qcow2")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectImage(empty); err == nil {
		t.Fatal("InspectImage accepted an empty file")
	}
}
