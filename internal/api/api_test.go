package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/control"
)

type fakeBackend struct {
	snap       control.Snapshot
	err        error
	created    []string
	destroyed  []string
	reconciled int
	image      catalog.Image
	profile    catalog.Profile
	settings   control.Settings
	gitea      control.GiteaUpdate
}

func (f *fakeBackend) Snapshot(context.Context) (control.Snapshot, error) {
	return f.snap, f.err
}

func (f *fakeBackend) CreateInstance(_ context.Context, profile string) (control.Snapshot, control.Instance, error) {
	if f.err != nil {
		return control.Snapshot{}, control.Instance{}, f.err
	}
	f.created = append(f.created, profile)
	inst := control.Instance{Name: "gav-test", State: "running", Profile: profile, IP: "10.0.0.10", VCPUs: 2, MemoryMB: 1024, DiskGB: 10}
	f.snap.Instances = append(f.snap.Instances, inst)
	return f.snap, inst, nil
}

func (f *fakeBackend) DestroyInstance(_ context.Context, name string) (control.Snapshot, error) {
	if f.err != nil {
		return control.Snapshot{}, f.err
	}
	f.destroyed = append(f.destroyed, name)
	return f.snap, nil
}

func (f *fakeBackend) Reconcile(context.Context) (control.Snapshot, error) {
	f.reconciled++
	return f.snap, f.err
}

func (f *fakeBackend) UpsertImage(_ context.Context, image catalog.Image) (control.Snapshot, error) {
	f.image = image
	f.snap.Images = append(f.snap.Images, image)
	return f.snap, f.err
}

func (f *fakeBackend) DeleteImage(_ context.Context, _ string) (control.Snapshot, error) {
	return f.snap, f.err
}

func (f *fakeBackend) UpsertProfile(_ context.Context, profile catalog.Profile) (control.Snapshot, error) {
	f.profile = profile
	f.snap.Profiles = append(f.snap.Profiles, profile)
	return f.snap, f.err
}

func (f *fakeBackend) DeleteProfile(_ context.Context, _ string) (control.Snapshot, error) {
	return f.snap, f.err
}

func (f *fakeBackend) UpdateSettings(_ context.Context, settings control.Settings) (control.Snapshot, error) {
	f.settings = settings
	f.snap.Settings = settings
	return f.snap, f.err
}

func (f *fakeBackend) UpdateGitea(_ context.Context, update control.GiteaUpdate) (control.Snapshot, error) {
	f.gitea = update
	return f.snap, f.err
}

func testSnapshot() control.Snapshot {
	image := catalog.Image{ID: "img", Name: "Test", Path: "/var/lib/libvirt/images/test.qcow2", OSID: "testos", Arch: "x86_64"}
	profile := catalog.Profile{Name: "small", Labels: []string{"ubuntu-24.04:host"}, ImageID: "img", PoolSize: 1}
	return control.Snapshot{
		Overview: control.Overview{
			Version: "test", PoolSize: 1, Instances: 1, Queued: 1,
			Mode: "on-demand", MaxVMs: 4, Images: []catalog.Image{image}, Profiles: []catalog.Profile{profile},
		},
		Instances: []control.Instance{{Name: "gav-a", State: "running", IP: "10.0.0.10", Profile: "small"}},
		Queue:     []control.QueueEntry{{Position: 1, JobID: 7, Repo: "o/r", Labels: []string{"ubuntu-24.04"}, WaitingSeconds: 5}},
		Images:    []catalog.Image{image},
		Profiles:  []catalog.Profile{profile},
		Settings:  control.Settings{Mode: "on-demand", MaxVMs: 4},
		Gitea:     control.GiteaSettings{URL: "https://gitea.example.com", Configured: true, WebhookConfigured: true, WebhookURL: "http://127.0.0.1:8081/webhook"},
	}
}

func newTestServer(t *testing.T, backend *fakeBackend, token string) (*Server, string) {
	t.Helper()
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html><body>management ui</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	server, err := New(Options{Backend: backend, Version: "test", Token: token, UIDir: uiDir})
	if err != nil {
		t.Fatal(err)
	}
	return server, uiDir
}

func doRequest(t *testing.T, handler http.Handler, method, target string, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHealthAndSnapshotEndpoints(t *testing.T) {
	backend := &fakeBackend{snap: testSnapshot()}
	server, _ := newTestServer(t, backend, "")
	handler := server.Handler()

	if rec := doRequest(t, handler, http.MethodGet, "/api/v1/health", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("health = %d", rec.Code)
	}
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/overview", "", nil)
	var overview control.Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if overview.Version != "test" || len(overview.Images) != 1 || overview.MaxVMs != 4 {
		t.Fatalf("overview = %+v", overview)
	}

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/v1/instances", 1},
		{"/api/v1/queue", 1},
		{"/api/v1/images", 1},
		{"/api/v1/profiles", 1},
	} {
		rec := doRequest(t, handler, http.MethodGet, tc.path, "", nil)
		var items []json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		if len(items) != tc.want {
			t.Fatalf("%s = %s", tc.path, rec.Body)
		}
	}

	rec = doRequest(t, handler, http.MethodGet, "/api/v1/settings", "", nil)
	var settings control.Settings
	if err := json.Unmarshal(rec.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Mode != "on-demand" || settings.MaxVMs != 4 {
		t.Fatalf("settings = %+v", settings)
	}
	rec = doRequest(t, handler, http.MethodGet, "/api/v1/gitea", "", nil)
	var gitea control.GiteaSettings
	if err := json.Unmarshal(rec.Body.Bytes(), &gitea); err != nil {
		t.Fatal(err)
	}
	if !gitea.Configured || !gitea.WebhookConfigured {
		t.Fatalf("gitea = %+v", gitea)
	}
}

func TestMutations(t *testing.T) {
	backend := &fakeBackend{snap: testSnapshot()}
	server, _ := newTestServer(t, backend, "")
	handler := server.Handler()

	rec := doRequest(t, handler, http.MethodPost, "/api/v1/instances", `{"profile":"small"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d, %s", rec.Code, rec.Body)
	}
	if len(backend.created) != 1 || backend.created[0] != "small" {
		t.Fatalf("created = %v", backend.created)
	}
	if rec := doRequest(t, handler, http.MethodDelete, "/api/v1/instances/gav-a", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("destroy = %d", rec.Code)
	}
	if rec := doRequest(t, handler, http.MethodPost, "/api/v1/reconcile", "", nil); rec.Code != http.StatusOK || backend.reconciled != 1 {
		t.Fatalf("reconcile = %d/%d", rec.Code, backend.reconciled)
	}

	rec = doRequest(t, handler, http.MethodPost, "/api/v1/images", `{"id":"img2","path":"/tmp/img.qcow2","osId":"testos"}`, nil)
	if rec.Code != http.StatusOK || backend.image.ID != "img2" {
		t.Fatalf("image = %d, %+v", rec.Code, backend.image)
	}
	rec = doRequest(t, handler, http.MethodPost, "/api/v1/profiles", `{"name":"large","labels":["large"],"imageId":"img2"}`, nil)
	if rec.Code != http.StatusOK || backend.profile.Name != "large" {
		t.Fatalf("profile = %d, %+v", rec.Code, backend.profile)
	}
	rec = doRequest(t, handler, http.MethodPut, "/api/v1/settings", `{"mode":"pool","maxVms":2}`, nil)
	if rec.Code != http.StatusOK || backend.settings.Mode != "pool" || backend.settings.MaxVMs != 2 {
		t.Fatalf("settings = %d, %+v", rec.Code, backend.settings)
	}
	rec = doRequest(t, handler, http.MethodPut, "/api/v1/gitea", `{"url":"https://gitea.example.com","webhookSecret":"secret"}`, nil)
	if rec.Code != http.StatusOK || backend.gitea.URL == nil || *backend.gitea.URL != "https://gitea.example.com" || backend.gitea.WebhookSecret == nil {
		t.Fatalf("gitea = %d, %+v", rec.Code, backend.gitea)
	}
}

func TestAuthCORSAndStatic(t *testing.T) {
	backend := &fakeBackend{snap: testSnapshot()}
	server, _ := newTestServer(t, backend, "s3cret")
	handler := server.Handler()

	if rec := doRequest(t, handler, http.MethodGet, "/api/v1/overview", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized = %d", rec.Code)
	}
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/overview", "", map[string]string{"Authorization": "Bearer wrong"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token = %d", rec.Code)
	}
	rec = doRequest(t, handler, http.MethodGet, "/api/v1/overview", "", map[string]string{"Authorization": "Bearer s3cret"})
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized = %d", rec.Code)
	}
	rec = doRequest(t, handler, http.MethodOptions, "/api/v1/overview", "", nil)
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("options = %d, %v", rec.Code, rec.Header())
	}
	rec = doRequest(t, handler, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "management ui") {
		t.Fatalf("ui = %d, %s", rec.Code, rec.Body)
	}
}

func TestBackendErrors(t *testing.T) {
	backend := &fakeBackend{err: status.Error(codes.ResourceExhausted, "max VMs")}
	server, _ := newTestServer(t, backend, "")
	handler := server.Handler()
	rec := doRequest(t, handler, http.MethodPost, "/api/v1/instances", `{"profile":"small"}`, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, %s", rec.Code, rec.Body)
	}

	backend.err = status.Error(codes.NotFound, "missing")
	rec = doRequest(t, handler, http.MethodDelete, "/api/v1/instances/nope", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}

	backend.err = nil
	rec = doRequest(t, handler, http.MethodPost, "/api/v1/images", `{`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json = %d", rec.Code)
	}
	_ = fmt.Sprintf
}
