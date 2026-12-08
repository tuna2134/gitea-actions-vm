package seed_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	diskfs "github.com/diskfs/go-diskfs"

	"gitea-actions-vm/internal/seed"
)

func testFiles() map[string][]byte {
	return map[string][]byte{
		"meta-data":      []byte("instance-id: gav-test\nlocal-hostname: gav-test\n"),
		"user-data":      []byte("#cloud-config\nhostname: gav-test\n"),
		"network-config": []byte("version: 2\nethernets: {}\n"),
	}
}

func TestBuildProducesCidataISO(t *testing.T) {
	iso, err := seed.Build(testFiles())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(iso) < int(seed.MinimumSize) {
		t.Fatalf("ISO is %d bytes, want at least %d", len(iso), seed.MinimumSize)
	}

	path := filepath.Join(t.TempDir(), "seed.iso")
	if err := os.WriteFile(path, iso, 0o644); err != nil {
		t.Fatal(err)
	}

	img, err := diskfs.Open(path)
	if err != nil {
		t.Fatalf("opening generated ISO: %v", err)
	}
	fs, err := img.GetFilesystem(0)
	if err != nil {
		t.Fatalf("reading filesystem: %v", err)
	}
	if err := fs.Close(); err != nil {
		t.Fatalf("closing filesystem: %v", err)
	}
}

func TestWriteRequiresMetaDataAndUserData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed.iso")
	err := seed.Write(path, map[string][]byte{"user-data": []byte("#cloud-config\n")})
	if err == nil {
		t.Fatal("Write succeeded without meta-data")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("expected no seed file, got %v", statErr)
	}
}

func TestBuildStoresFileNamesInRockRidge(t *testing.T) {
	iso, err := seed.Build(testFiles())
	if err != nil {
		t.Fatal(err)
	}
	// The Rock Ridge SUSP entries carry the original names; cloud-init
	// mounts the image and reads these names.  (go-diskfs 1.6 cannot read
	// back its own directory records, so this checks the encoded names.)
	for _, name := range []string{"meta-data", "user-data", "network-config"} {
		if !bytes.Contains(iso, []byte(name)) {
			t.Errorf("%s is not present in the ISO", name)
		}
	}
}

func TestVolumeLabelIsCidata(t *testing.T) {
	iso, err := seed.Build(testFiles())
	if err != nil {
		t.Fatal(err)
	}
	// Primary Volume Descriptor: sector 16 (32768 bytes), volume identifier
	// at offset 40, 32 bytes, space padded.
	const pvd = 16 * 2048
	if len(iso) < pvd+72 {
		t.Fatal("ISO is too small")
	}
	label := strings.TrimRight(string(iso[pvd+40:pvd+72]), "\x00 ")
	if label != seed.VolumeLabel {
		t.Fatalf("ISO volume label = %q, want %q", label, seed.VolumeLabel)
	}
}
