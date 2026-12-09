package pool

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gitea-actions-vm/internal/boltstore"
)

func TestStorePersistsInstances(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	inst := Instance{
		Name:       "gav-1234abcd",
		UUID:       "11111111-2222-4333-8444-555555555555",
		IP:         "192.168.122.150",
		MAC:        "52:54:00:a8:7a:96",
		PrefixLen:  24,
		Gateway:    "192.168.122.1",
		OSID:       "ubuntu24.04",
		Pool:       "gitea-actions-vm",
		RootVolume: "gav-1234abcd-root.qcow2",
		SeedVolume: "gav-1234abcd-seed.iso",
		CreatedAt:  time.Now().UTC().Truncate(time.Second),
		Runner:     true,
	}
	if err := store.Add(inst); err != nil {
		t.Fatalf("Add: %v", err)
	}

	path := filepath.Join(dir, stateFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("state file mode = %o, want 600", info.Mode().Perm())
	}

	reloaded, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("reloading store: %v", err)
	}
	got, ok := reloaded.Get(inst.Name)
	if !ok {
		t.Fatal("instance missing after reload")
	}
	if got.IP != inst.IP || got.RootVolume != inst.RootVolume || !got.CreatedAt.Equal(inst.CreatedAt) {
		t.Errorf("reloaded instance = %+v", got)
	}

	if err := reloaded.Remove(inst.Name); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Get(inst.Name); ok {
		t.Fatal("instance still present after Remove")
	}
}

func TestStoreRejectsCorruptState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, stateFileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dir); err == nil {
		t.Fatal("OpenStore accepted a corrupt state file")
	}
}

func TestStoreRemoveMissingIsNoop(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Remove("does-not-exist"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

func TestStoreListIsSorted(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i, name := range []string{"gav-b", "gav-a"} {
		if err := store.Add(Instance{Name: name, CreatedAt: now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	list := store.List()
	if len(list) != 2 || list[0].Name != "gav-b" {
		t.Fatalf("List() = %+v", list)
	}
}

func TestStorePendingQueue(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := JobRequest{ID: 1, RunID: 10, Repo: "o/r", Labels: []string{"ubuntu-24.04"}, EnqueuedAt: time.Now().UTC()}
	second := JobRequest{ID: 2, RunID: 11, Repo: "o/r", Labels: []string{"linux"}, EnqueuedAt: time.Now().UTC()}
	if err := store.AddPending(first); err != nil {
		t.Fatal(err)
	}
	if err := store.AddPending(second); err != nil {
		t.Fatal(err)
	}
	if err := store.AddPending(first); err != nil {
		t.Fatal(err)
	}
	if got := store.Pending(); len(got) != 2 || got[0].ID != 1 || got[1].ID != 2 {
		t.Fatalf("pending = %+v", got)
	}

	reloaded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Pending(); len(got) != 2 || got[1].ID != 2 {
		t.Fatalf("pending after reload = %+v", got)
	}
	if err := reloaded.RemovePending(1); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Pending(); len(got) != 1 || got[0].ID != 2 {
		t.Fatalf("pending after remove = %+v", got)
	}
}

func TestOpenStoreBoltImportsLegacyJSON(t *testing.T) {
	dir := t.TempDir()
	legacy, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Add(Instance{Name: "gav-a", IP: "10.0.0.10", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	db, err := boltstore.Open(filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenStoreBolt(db, filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get("gav-a"); !ok {
		t.Fatal("legacy instance was not imported")
	}
}
