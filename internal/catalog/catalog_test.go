package catalog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gitea-actions-vm/internal/boltstore"
	"gitea-actions-vm/internal/config"
)

func testConfig() *config.Config {
	return &config.Config{
		OSID:      "testos",
		BaseImage: "/var/lib/libvirt/images/test.qcow2",
		Arch:      "amd64",
		VCPUs:     2,
		MemoryMB:  2048,
		DiskGB:    20,
		PoolSize:  1,
		RunnerLabels: []string{
			"ubuntu-24.04",
			"linux:host",
		},
	}
}

func TestNormalizeLabels(t *testing.T) {
	labels, err := NormalizeLabels([]string{"ubuntu-24.04, linux:host", "linux", "ubuntu-24.04:host"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ubuntu-24.04:host", "linux:host"}
	if len(labels) != len(want) {
		t.Fatalf("labels = %v", labels)
	}
	for i := range want {
		if labels[i] != want[i] {
			t.Fatalf("labels = %v, want %v", labels, want)
		}
	}
	if _, err := NormalizeLabels([]string{"ubuntu:docker://image"}); err == nil {
		t.Fatal("accepted a docker label")
	}
}

func TestDefaultFromConfig(t *testing.T) {
	cat := DefaultFromConfig(testConfig())
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(cat.Images) != 1 || cat.Images[0].Path != "/var/lib/libvirt/images/test.qcow2" {
		t.Fatalf("images = %+v", cat.Images)
	}
	profile := cat.Profiles[0]
	if profile.Name != "default" || profile.PoolSize != 1 || len(profile.Labels) != 2 {
		t.Fatalf("profile = %+v", profile)
	}
}

func TestOpenCreatesAndPersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "catalog.json")
	fallback := DefaultFromConfig(testConfig())

	store, err := Open(path, &fallback)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("catalog file not created: %v", err)
	}

	image := Image{ID: "debian", Name: "Debian", Path: "/var/lib/libvirt/images/debian.qcow2", OSID: "debian12", Arch: "x86_64"}
	if err := store.UpsertImage(image); err != nil {
		t.Fatal(err)
	}
	profile := Profile{Name: "large", Labels: []string{"debian-12"}, ImageID: "debian", VCPUs: 4, MemoryMB: 4096, DiskGB: 40, PoolSize: 2}
	if err := store.UpsertProfile(profile); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reloaded.Image("debian"); !ok || got.Path != image.Path {
		t.Fatalf("image after reload = %+v", got)
	}
	got, ok := reloaded.Profile("large")
	if !ok {
		t.Fatal("profile missing after reload")
	}
	if len(got.Labels) != 1 || got.Labels[0] != "debian-12:host" {
		t.Fatalf("labels = %v", got.Labels)
	}
}

func TestDeleteReferencedImageFails(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "catalog.json"), ptr(DefaultFromConfig(testConfig())))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteImage("default"); err == nil {
		t.Fatal("deleted an image referenced by a profile")
	}
	if err := store.DeleteProfile("default"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteImage("default"); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Image("default"); ok {
		t.Fatal("image still present")
	}
}

func TestDeleteMissing(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "catalog.json"), ptr(DefaultFromConfig(testConfig())))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteProfile("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if err := store.DeleteImage("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestInvalidProfilesAreRejected(t *testing.T) {
	cat := DefaultFromConfig(testConfig())
	cat.Profiles[0].ImageID = "missing"
	if err := cat.Validate(); err == nil {
		t.Fatal("accepted a profile with an unknown image")
	}

}

func TestValidateRejectsBadImage(t *testing.T) {
	cat := DefaultFromConfig(testConfig())
	cat.Images[0].Path = "relative/path.qcow2"
	if err := cat.Validate(); err == nil {
		t.Fatal("accepted a relative image path")
	}

	cat = DefaultFromConfig(testConfig())
	cat.Images[0].ID = "bad id"
	if err := cat.Validate(); err == nil {
		t.Fatal("accepted an invalid image id")
	}
}

func ptr[T any](value T) *T { return &value }

func TestNormalizePackages(t *testing.T) {
	packages, err := NormalizePackages([]string{"git, nodejs", "jq", "git"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"git", "nodejs", "jq"}
	if len(packages) != len(want) {
		t.Fatalf("packages = %v", packages)
	}
	for i := range want {
		if packages[i] != want[i] {
			t.Fatalf("packages = %v, want %v", packages, want)
		}
	}
	if packages, err := NormalizePackages(nil); err != nil || packages != nil {
		t.Fatalf("nil packages = %v, %v", packages, err)
	}
	if packages, err := NormalizePackages([]string{"  ", ""}); err != nil || packages != nil {
		t.Fatalf("blank packages = %v, %v", packages, err)
	}
	if _, err := NormalizePackages([]string{"bad package"}); err == nil {
		t.Fatal("accepted a package name with a space")
	}
	aliases, err := NormalizePackages([]string{"git,node.js", "node-js"})
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 2 || aliases[0] != "git" || aliases[1] != "nodejs" {
		t.Fatalf("node aliases = %v", aliases)
	}
}

func TestImagePackagesPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	store, err := Open(path, ptr(DefaultFromConfig(testConfig())))
	if err != nil {
		t.Fatal(err)
	}
	image := Image{
		ID: "alpine", Name: "Alpine", Path: "/var/lib/libvirt/images/alpine.qcow2",
		OSID: "alpine3.20", Arch: "x86_64", Packages: []string{"git", "nodejs", "libvirt-dev"},
	}
	if err := store.UpsertImage(image); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.Image("alpine")
	if !ok {
		t.Fatal("image missing")
	}
	if len(got.Packages) != 3 || got.Packages[2] != "libvirt-dev" {
		t.Fatalf("packages = %v", got.Packages)
	}

	// An image without packages keeps a nil list (global default).
	fallback, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if def, _ := fallback.Image("default"); def.Packages != nil {
		t.Fatalf("default packages = %v, want nil", def.Packages)
	}
}

func TestDefaultSchedulingSettings(t *testing.T) {
	cfg := testConfig()
	cfg.PoolMode = ModeOnDemand
	cfg.MaxVMs = 5
	cat := DefaultFromConfig(cfg)
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	if cat.Mode != ModeOnDemand || cat.MaxVMs != 5 {
		t.Fatalf("mode/max = %q/%d", cat.Mode, cat.MaxVMs)
	}
}

func TestUpdateSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	store, err := Open(path, ptr(DefaultFromConfig(testConfig())))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateSettings(ModePool, 3); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Snapshot().Mode != ModePool || reloaded.Snapshot().MaxVMs != 3 {
		t.Fatalf("settings = %+v", reloaded.Snapshot())
	}
	if err := store.UpdateSettings("invalid", 1); err == nil {
		t.Fatal("accepted an invalid mode")
	}
	if err := store.UpdateSettings(ModeOnDemand, -1); err == nil {
		t.Fatal("accepted a negative max")
	}
}

func TestDefaultEmptyCatalog(t *testing.T) {
	cfg := testConfig()
	cfg.BaseImage = ""
	cfg.PoolMode = ModeOnDemand
	cfg.MaxVMs = 5
	cat := DefaultFromConfig(cfg)
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(cat.Images) != 0 || len(cat.Profiles) != 0 {
		t.Fatalf("unexpected seed catalog: %+v", cat)
	}
	if cat.Mode != cfg.PoolMode || cat.MaxVMs != cfg.MaxVMs {
		t.Fatalf("settings = %s/%d", cat.Mode, cat.MaxVMs)
	}
}

func TestProfileBridge(t *testing.T) {
	cat := DefaultFromConfig(testConfig())
	cat.Profiles[0].Bridge = "br0"
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	if cat.Profiles[0].Bridge != "br0" {
		t.Fatalf("bridge = %q", cat.Profiles[0].Bridge)
	}

	path := filepath.Join(t.TempDir(), "catalog.json")
	store, err := Open(path, ptr(DefaultFromConfig(testConfig())))
	if err != nil {
		t.Fatal(err)
	}
	profile := store.Snapshot().Profiles[0]
	profile.Bridge = "br-test"
	if err := store.UpsertProfile(profile); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot().Profiles[0].Bridge; got != "br-test" {
		t.Fatalf("persisted bridge = %q", got)
	}

	bad := DefaultFromConfig(testConfig())
	bad.Profiles[0].Bridge = "bad bridge"
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted a bridge name with a space")
	}
	bad.Profiles[0].Bridge = "this-name-is-way-too-long"
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted an interface name longer than 15 characters")
	}
}

func TestProfileIPSettings(t *testing.T) {
	cat := DefaultFromConfig(testConfig())
	cat.Profiles[0].DHCP = true
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}

	cat = DefaultFromConfig(testConfig())
	cat.Profiles[0].IPCIDR = "10.20.0.0/24"
	cat.Profiles[0].IPRange = "10.20.0.100-10.20.0.110"
	cat.Profiles[0].IPGateway = "10.20.0.1"
	cat.Profiles[0].IPDNS = []string{"10.20.0.53", " 10.20.0.53 "}
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(cat.Profiles[0].IPDNS) != 1 {
		t.Fatalf("DNS = %v", cat.Profiles[0].IPDNS)
	}

	bad := DefaultFromConfig(testConfig())
	bad.Profiles[0].IPCIDR = "10.20.0.0/24"
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted a partial static IP configuration")
	}

	bad = DefaultFromConfig(testConfig())
	bad.Profiles[0].DHCP = true
	bad.Profiles[0].IPCIDR = "10.20.0.0/24"
	bad.Profiles[0].IPRange = "10.20.0.100-10.20.0.110"
	bad.Profiles[0].IPGateway = "10.20.0.1"
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted DHCP with static IP settings")
	}
}

func TestGiteaSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	cfg := testConfig()
	cfg.GiteaURL = ""
	cfg.RegistrationToken = ""
	cfg.GiteaWebhookSecret = ""
	store, err := Open(path, ptr(DefaultFromConfig(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	gitea := Gitea{
		URL:               "https://gitea.example.com/",
		RegistrationToken: " token ",
		WebhookSecret:     " secret ",
		WebhookURL:        "https://controller.example.com/webhook/",
	}
	if err := store.UpdateGitea(gitea); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.Snapshot().Gitea
	if got.URL != "https://gitea.example.com" || got.RegistrationToken != "token" || got.WebhookSecret != "secret" ||
		got.WebhookURL != "https://controller.example.com/webhook" {
		t.Fatalf("gitea = %+v", got)
	}
	if err := store.UpdateGitea(Gitea{URL: "not a url"}); err == nil {
		t.Fatal("accepted an invalid Gitea URL")
	}
	if err := store.UpdateGitea(Gitea{WebhookURL: "ftp://example.com/webhook"}); err == nil {
		t.Fatal("accepted an invalid webhook URL")
	}
}

func TestImageURL(t *testing.T) {
	cat := DefaultFromConfig(testConfig())
	cat.Images[0].Path = ""
	cat.Images[0].URL = "https://example.com/ubuntu.qcow2"
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	cat.Images[0].URL = "file:///etc/passwd"
	if err := cat.Validate(); err == nil {
		t.Fatal("accepted a non-http image URL")
	}
	cat.Images[0].URL = ""
	if err := cat.Validate(); err == nil {
		t.Fatal("accepted an image with neither path nor URL")
	}
}

func TestOpenBoltImportsLegacyJSON(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "catalog.json")
	if _, err := Open(legacy, ptr(DefaultFromConfig(testConfig()))); err != nil {
		t.Fatal(err)
	}
	db, err := boltstore.Open(filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenBolt(db, legacy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Snapshot().Profiles) != 1 {
		t.Fatalf("catalog = %+v", store.Snapshot())
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenBolt(db, legacy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.Snapshot().Images) != 1 {
		t.Fatalf("catalog after removing legacy = %+v", reopened.Snapshot())
	}
}

func TestNormalizeInstallers(t *testing.T) {
	got, err := NormalizeInstallers([]string{" Docker ", "docker", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "docker" {
		t.Fatalf("installers = %v", got)
	}
	if _, err := NormalizeInstallers([]string{"nvidia"}); err == nil {
		t.Fatal("accepted an unsupported installer")
	}
	if got, err := NormalizeInstallers(nil); err != nil || got != nil {
		t.Fatalf("nil installers = %v, %v", got, err)
	}
}
