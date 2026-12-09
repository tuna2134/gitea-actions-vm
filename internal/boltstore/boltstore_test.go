package boltstore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCatalog([]byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState([]byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if data, err := reopened.LoadCatalog(); err != nil || string(data) != `{"version":1}` {
		t.Fatalf("catalog = %s, %v", data, err)
	}
	if data, err := reopened.LoadState(); err != nil || string(data) != `{"version":1}` {
		t.Fatalf("state = %s, %v", data, err)
	}
}
