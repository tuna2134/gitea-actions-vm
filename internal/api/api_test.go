package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/ipam"
	"gitea-actions-vm/internal/pool"
	"gitea-actions-vm/internal/vm"
)

type fakeFleet struct {
	mu          sync.Mutex
	instances   []pool.Instance
	alloc       *ipam.Allocator
	state       vm.State
	created     int
	profiles    []string
	jobs        []pool.JobRequest
	completed   []int64
	pending     []pool.JobRequest
	reconciled  int
	destroyed   []string
	destroyErr  error
	createError error
}

func (f *fakeFleet) Create(_ context.Context, profile string) (pool.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createError != nil {
		return pool.Instance{}, f.createError
	}
	f.created++
	f.profiles = append(f.profiles, profile)
	inst := pool.Instance{
		Name:       fmt.Sprintf("gav-new%d", f.created),
		IP:         "10.0.0.11",
		MAC:        "52:54:00:00:00:0b",
		PrefixLen:  24,
		Gateway:    "10.0.0.1",
		OSID:       "testos",
		Pool:       "pool",
		RootVolume: "gav-new-root.qcow2",
		SeedVolume: "gav-new-seed.iso",
		CreatedAt:  time.Now().UTC(),
		Runner:     true,
	}
	f.instances = append(f.instances, inst)
	return inst, nil
}

func (f *fakeFleet) Destroy(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.destroyErr != nil {
		return f.destroyErr
	}
	if name == "missing" {
		return fmt.Errorf("%w: %s", pool.ErrInstanceNotFound, name)
	}
	f.destroyed = append(f.destroyed, name)
	return nil
}

func (f *fakeFleet) ValidateProfile(catalog.Profile) error { return nil }

func (f *fakeFleet) RequestJob(_ context.Context, request pool.JobRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = append(f.jobs, request)
	f.pending = append(f.pending, request)
	return nil
}

func (f *fakeFleet) CompleteJob(_ context.Context, jobID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed = append(f.completed, jobID)
	kept := f.pending[:0]
	for _, pending := range f.pending {
		if pending.ID != jobID {
			kept = append(kept, pending)
		}
	}
	f.pending = kept
	return nil
}

func (f *fakeFleet) PendingJobs() []pool.JobRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pool.JobRequest(nil), f.pending...)
}

func (f *fakeFleet) Reconcile(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reconciled++
	return nil
}

func (f *fakeFleet) Instances() []pool.Instance {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pool.Instance(nil), f.instances...)
}

func (f *fakeFleet) InstanceState(name string) (vm.State, error) {
	if name == "missing" {
		return vm.StateAbsent, vm.ErrDomainNotFound
	}
	return f.state, nil
}

func (f *fakeFleet) Allocator() *ipam.Allocator { return f.alloc }

func testConfig() *config.Config {
	return &config.Config{
		PoolSize:          2,
		Bridge:            "br0",
		Network:           "default",
		IPCIDR:            "10.0.0.0/24",
		IPRange:           "10.0.0.10-10.0.0.20",
		IPGateway:         "10.0.0.1",
		IPDNS:             []string{"10.0.0.1"},
		MACPrefix:         "52:54:00",
		OSID:              "testos",
		Arch:              "amd64",
		BaseImage:         "/var/lib/libvirt/images/base.qcow2",
		MemoryMB:          1024,
		VCPUs:             2,
		DiskGB:            10,
		GiteaURL:          "https://gitea.example.com",
		RunnerLabels:      []string{"ubuntu-24.04:host"},
		RunnerVersion:     "5.2.0",
		RunnerEphemeral:   true,
		RunnerSudo:        true,
		StoragePool:       "gav-pool",
		StorageDir:        "/var/lib/libvirt/images/gav",
		ReconcileInterval: 5 * time.Second,
		MaxLifetime:       6 * time.Hour,
		ShutdownGrace:     time.Minute,
	}
}

func newTestServer(t *testing.T, fleet *fakeFleet, token string) (*Server, string) {
	t.Helper()
	alloc, err := ipam.NewAllocator("10.0.0.10-10.0.0.20", "10.0.0.0/24", "10.0.0.1", "52:54:00", nil)
	if err != nil {
		t.Fatal(err)
	}
	fleet.alloc = alloc
	if fleet.state == "" {
		fleet.state = vm.StateRunning
	}
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html><body>management ui</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := catalog.Catalog{
		Version: 1,
		Images: []catalog.Image{{
			ID: "img", Name: "Test image", Path: "/var/lib/libvirt/images/test.qcow2", OSID: "testos", Arch: "x86_64",
		}},
		Profiles: []catalog.Profile{{
			Name: "small", Labels: []string{"ubuntu-24.04:host"}, ImageID: "img", PoolSize: 2,
		}},
	}
	catalogStore, err := catalog.Open(filepath.Join(t.TempDir(), "catalog.json"), &cat)
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(Options{
		Fleet:   fleet,
		Config:  testConfig(),
		Catalog: catalogStore,
		Version: "test",
		Token:   token,
		UIDir:   uiDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	return server, uiDir
}

func doRequest(t *testing.T, handler http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestOverview(t *testing.T) {
	fleet := &fakeFleet{}
	server, _ := newTestServer(t, fleet, "")
	handler := server.Handler()

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/overview", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var got overview
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.PoolSize != 2 || got.Network.Mode != "bridge" || got.Network.Bridge != "br0" {
		t.Errorf("overview = %+v", got)
	}
	if len(got.Images) != 1 || len(got.Profiles) != 1 || got.Profiles[0].Name != "small" {
		t.Errorf("catalog = images %d profiles %+v", len(got.Images), got.Profiles)
	}
	if got.IP.Usable != 11 || got.IP.CIDR != "10.0.0.0/24" || got.IP.Gateway != "10.0.0.1" {
		t.Errorf("ip = %+v", got.IP)
	}
	if got.OS.ID != "testos" || got.OS.Arch != "x86_64" {
		t.Errorf("os = %+v", got.OS)
	}
	if !got.Gitea.Configured || got.Gitea.URL != "https://gitea.example.com" {
		t.Errorf("gitea = %+v", got.Gitea)
	}
	if got.Storage.Pool != "gav-pool" {
		t.Errorf("storage = %+v", got.Storage)
	}
	if got.Version != "test" {
		t.Errorf("version = %q", got.Version)
	}
	if got.Mode != catalog.ModeOnDemand {
		t.Errorf("mode = %q", got.Mode)
	}
}

func TestListInstances(t *testing.T) {
	fleet := &fakeFleet{instances: []pool.Instance{{
		Name:       "gav-a",
		IP:         "10.0.0.10",
		MAC:        "52:54:00:00:00:0a",
		PrefixLen:  24,
		Gateway:    "10.0.0.1",
		OSID:       "testos",
		Pool:       "gav-pool",
		RootVolume: "gav-a-root.qcow2",
		SeedVolume: "gav-a-seed.iso",
		CreatedAt:  time.Now().Add(-90 * time.Second).UTC(),
		Runner:     true,
	}}}
	server, _ := newTestServer(t, fleet, "")

	rec := doRequest(t, server.Handler(), http.MethodGet, "/api/v1/instances", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var got []instanceView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "gav-a" || got[0].State != "running" {
		t.Fatalf("instances = %+v", got)
	}
	if got[0].AgeSeconds < 80 || got[0].AgeSeconds > 120 {
		t.Errorf("age = %d", got[0].AgeSeconds)
	}
}

func TestCreateDestroyReconcile(t *testing.T) {
	fleet := &fakeFleet{}
	server, _ := newTestServer(t, fleet, "")
	handler := server.Handler()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/instances", strings.NewReader(`{"profile":"small"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body)
	}
	if fleet.created != 1 || len(fleet.profiles) != 1 || fleet.profiles[0] != "small" {
		t.Fatalf("created = %d profiles = %v", fleet.created, fleet.profiles)
	}

	rec = doRequest(t, handler, http.MethodPost, "/api/v1/reconcile", nil)
	if rec.Code != http.StatusOK || fleet.reconciled != 1 {
		t.Fatalf("reconcile status = %d, reconciled = %d", rec.Code, fleet.reconciled)
	}

	rec = doRequest(t, handler, http.MethodDelete, "/api/v1/instances/gav-a", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("destroy status = %d, body = %s", rec.Code, rec.Body)
	}
	if len(fleet.destroyed) != 1 || fleet.destroyed[0] != "gav-a" {
		t.Fatalf("destroyed = %v", fleet.destroyed)
	}

	rec = doRequest(t, handler, http.MethodDelete, "/api/v1/instances/missing", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing destroy status = %d, body = %s", rec.Code, rec.Body)
	}
}

func TestTokenAuth(t *testing.T) {
	fleet := &fakeFleet{}
	server, _ := newTestServer(t, fleet, "secret-token")
	handler := server.Handler()

	if rec := doRequest(t, handler, http.MethodGet, "/api/v1/overview", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", rec.Code)
	}
	if rec := doRequest(t, handler, http.MethodGet, "/api/v1/overview", map[string]string{"Authorization": "Bearer secret-token"}); rec.Code != http.StatusOK {
		t.Fatalf("bearer status = %d", rec.Code)
	}
	if rec := doRequest(t, handler, http.MethodGet, "/api/v1/overview", map[string]string{"X-GAV-Token": "secret-token"}); rec.Code != http.StatusOK {
		t.Fatalf("header status = %d", rec.Code)
	}
	if rec := doRequest(t, handler, http.MethodGet, "/api/v1/health", nil); rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
}

func TestCORSAndStaticUI(t *testing.T) {
	fleet := &fakeFleet{}
	server, uiDir := newTestServer(t, fleet, "")
	handler := server.Handler()

	rec := doRequest(t, handler, http.MethodOptions, "/api/v1/instances", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("options status = %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("missing CORS header")
	}

	rec = doRequest(t, handler, http.MethodGet, "/", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "management ui") {
		t.Fatalf("index status = %d, body = %s", rec.Code, rec.Body)
	}

	staticDir := filepath.Join(uiDir, "_next", "static")
	if err := os.MkdirAll(staticDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = doRequest(t, handler, http.MethodGet, "/_next/static/app.js", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("static status = %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("cache-control = %q", rec.Header().Get("Cache-Control"))
	}

	// Unknown UI routes fall back to the exported index.
	rec = doRequest(t, handler, http.MethodGet, "/some/deep/link", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "management ui") {
		t.Fatalf("fallback status = %d", rec.Code)
	}
}

func TestPlaceholderWhenUINotBuilt(t *testing.T) {
	fleet := &fakeFleet{}
	alloc, _ := ipam.NewAllocator("10.0.0.10-10.0.0.20", "10.0.0.0/24", "10.0.0.1", "52:54:00", nil)
	fleet.alloc = alloc
	cat := catalog.Catalog{Version: 1, Images: []catalog.Image{{ID: "img", Path: "/tmp/base.qcow2", OSID: "testos"}}}
	catalogStore, err := catalog.Open(filepath.Join(t.TempDir(), "catalog.json"), &cat)
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(Options{
		Fleet:   fleet,
		Config:  testConfig(),
		Catalog: catalogStore,
		UIDir:   filepath.Join(t.TempDir(), "missing"),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := doRequest(t, server.Handler(), http.MethodGet, "/", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "npm") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
}

func qcow2Header(t *testing.T, path string) {
	t.Helper()
	buf := make([]byte, 8192)
	binary.BigEndian.PutUint32(buf[0:4], 0x514649fb)
	binary.BigEndian.PutUint32(buf[4:8], 3)
	binary.BigEndian.PutUint64(buf[24:32], 10<<30)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogEndpoints(t *testing.T) {
	fleet := &fakeFleet{}
	server, _ := newTestServer(t, fleet, "")
	handler := server.Handler()

	imagePath := filepath.Join(t.TempDir(), "ubuntu.qcow2")
	qcow2Header(t, imagePath)

	body := fmt.Sprintf(`{"id":"ubuntu","name":"Ubuntu","path":%q,"osId":"testos","arch":"x86_64","packages":["git","nodejs","jq"]}`, imagePath)
	rec := doRequestJSON(t, handler, http.MethodPost, "/api/v1/images", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("add image status = %d, body = %s", rec.Code, rec.Body)
	}

	rec = doRequest(t, handler, http.MethodGet, "/api/v1/images", nil)
	var images []catalog.Image
	if err := json.Unmarshal(rec.Body.Bytes(), &images); err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 {
		t.Fatalf("images = %+v", images)
	}
	for _, image := range images {
		if image.ID == "ubuntu" {
			if len(image.Packages) != 3 || image.Packages[2] != "jq" {
				t.Errorf("packages = %v", image.Packages)
			}
		}
	}

	body = `{"name":"large","labels":["ubuntu-24.04"],"imageId":"ubuntu","bridge":"br0","vcpus":4,"memoryMb":4096,"diskGb":40,"poolSize":1}`
	rec = doRequestJSON(t, handler, http.MethodPost, "/api/v1/profiles", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("add profile status = %d, body = %s", rec.Code, rec.Body)
	}
	body = `{"name":"dhcp","labels":["dhcp"],"imageId":"ubuntu","dhcp":true,"poolSize":0}`
	rec = doRequestJSON(t, handler, http.MethodPost, "/api/v1/profiles", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("add dhcp profile status = %d, body = %s", rec.Code, rec.Body)
	}
	rec = doRequestJSON(t, handler, http.MethodPost, "/api/v1/profiles", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("add profile status = %d, body = %s", rec.Code, rec.Body)
	}
	rec = doRequest(t, handler, http.MethodGet, "/api/v1/profiles", nil)
	var profiles []catalog.Profile
	if err := json.Unmarshal(rec.Body.Bytes(), &profiles); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, profile := range profiles {
		if profile.Name == "dhcp" {
			if !profile.DHCP {
				t.Errorf("dhcp profile has DHCP=false")
			}
		}
		if profile.Name == "large" {
			found = true
			if len(profile.Labels) != 1 || profile.Labels[0] != "ubuntu-24.04:host" {
				t.Errorf("labels = %v", profile.Labels)
			}
			if profile.Bridge != "br0" {
				t.Errorf("bridge = %q", profile.Bridge)
			}
		}
	}
	if !found {
		t.Fatalf("large profile missing: %+v", profiles)
	}

	// An image referenced by a profile cannot be deleted.
	rec = doRequest(t, handler, http.MethodDelete, "/api/v1/images/img", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete referenced image status = %d, body = %s", rec.Code, rec.Body)
	}

	if rec := doRequest(t, handler, http.MethodDelete, "/api/v1/profiles/large", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete profile status = %d, body = %s", rec.Code, rec.Body)
	}
	if rec := doRequest(t, handler, http.MethodDelete, "/api/v1/profiles/dhcp", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete dhcp profile status = %d, body = %s", rec.Code, rec.Body)
	}
	if rec := doRequest(t, handler, http.MethodDelete, "/api/v1/images/ubuntu", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete image status = %d, body = %s", rec.Code, rec.Body)
	}
}

func TestRejectNonQcow2Image(t *testing.T) {
	fleet := &fakeFleet{}
	server, _ := newTestServer(t, fleet, "")
	raw := filepath.Join(t.TempDir(), "raw.img")
	if err := os.WriteFile(raw, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"id":"raw","path":%q,"osId":"testos"}`, raw)
	rec := doRequestJSON(t, server.Handler(), http.MethodPost, "/api/v1/images", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
}

func doRequestJSON(t *testing.T, handler http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSettingsEndpoints(t *testing.T) {
	fleet := &fakeFleet{}
	server, _ := newTestServer(t, fleet, "")
	handler := server.Handler()

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/settings", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get settings status = %d", rec.Code)
	}
	var settings settingsView
	if err := json.Unmarshal(rec.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Mode != catalog.ModeOnDemand {
		t.Fatalf("mode = %q", settings.Mode)
	}

	rec = doRequestJSON(t, handler, http.MethodPut, "/api/v1/settings", `{"mode":"pool","maxVms":3}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put settings status = %d, body = %s", rec.Code, rec.Body)
	}
	rec = doRequest(t, handler, http.MethodGet, "/api/v1/overview", nil)
	var overview overview
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if overview.Mode != catalog.ModePool || overview.MaxVMs != 3 {
		t.Fatalf("overview mode/max = %q/%d", overview.Mode, overview.MaxVMs)
	}
}

func signedWebhook(t *testing.T, handler http.Handler, secret, body string) *httptest.ResponseRecorder {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/gitea/webhook", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitea-Event", "workflow_job")
	req.Header.Set("X-Gitea-Signature", hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestGiteaWebhookQueuedAndCompleted(t *testing.T) {
	fleet := &fakeFleet{}
	server, _ := newTestServer(t, fleet, "")
	server.webhookSecret = "s3cret"
	handler := server.Handler()

	const queued = `{"action":"queued","workflow_job":{"id":42,"run_id":7,"name":"test","labels":["ubuntu-24.04"],"status":"queued"},"repository":{"full_name":"owner/repo"}}`
	if rec := doRequest(t, handler, http.MethodPost, "/api/v1/gitea/webhook", nil); rec.Code != http.StatusUnauthorized {
		// empty body with no signature when a secret is configured
		t.Fatalf("unsigned status = %d", rec.Code)
	}
	if rec := signedWebhook(t, handler, "wrong", queued); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status = %d", rec.Code)
	}
	if rec := signedWebhook(t, handler, "s3cret", queued); rec.Code != http.StatusAccepted {
		t.Fatalf("queued status = %d, body = %s", rec.Code, rec.Body)
	}

	fleet.mu.Lock()
	jobs := append([]pool.JobRequest(nil), fleet.jobs...)
	fleet.mu.Unlock()
	if len(jobs) != 1 || jobs[0].ID != 42 || jobs[0].RunID != 7 || jobs[0].Repo != "owner/repo" {
		t.Fatalf("jobs = %+v", jobs)
	}
	if len(jobs[0].Labels) != 1 || jobs[0].Labels[0] != "ubuntu-24.04" {
		t.Fatalf("labels = %v", jobs[0].Labels)
	}

	const completed = `{"action":"completed","workflow_job":{"id":42,"run_id":7,"name":"test","labels":["ubuntu-24.04"],"status":"completed"},"repository":{"full_name":"owner/repo"}}`
	if rec := signedWebhook(t, handler, "s3cret", completed); rec.Code != http.StatusAccepted {
		t.Fatalf("completed status = %d", rec.Code)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fleet.mu.Lock()
		done := len(fleet.completed) > 0
		fleet.mu.Unlock()
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	fleet.mu.Lock()
	completedJobs := append([]int64(nil), fleet.completed...)
	fleet.mu.Unlock()
	if len(completedJobs) != 1 || completedJobs[0] != 42 {
		t.Fatalf("completed = %v", completedJobs)
	}
}

func TestQueueEndpoint(t *testing.T) {
	fleet := &fakeFleet{pending: []pool.JobRequest{
		{ID: 11, RunID: 5, Repo: "o/r", Labels: []string{"ubuntu-24.04"}, EnqueuedAt: time.Now().Add(-30 * time.Second)},
		{ID: 12, RunID: 5, Repo: "o/r", Labels: []string{"linux"}, EnqueuedAt: time.Now().Add(-10 * time.Second)},
	}}
	server, _ := newTestServer(t, fleet, "")
	handler := server.Handler()

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/queue", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var queue []queueEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &queue); err != nil {
		t.Fatal(err)
	}
	if len(queue) != 2 || queue[0].Position != 1 || queue[1].JobID != 12 {
		t.Fatalf("queue = %+v", queue)
	}
	if queue[0].WaitingSeconds < 25 {
		t.Errorf("waiting = %d", queue[0].WaitingSeconds)
	}

	rec = doRequest(t, handler, http.MethodGet, "/api/v1/overview", nil)
	var overview overview
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if overview.Queued != 2 || len(overview.Queue) != 2 {
		t.Fatalf("overview queued/queue = %d/%d", overview.Queued, len(overview.Queue))
	}
}
