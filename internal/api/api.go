// Package api exposes the controller state over a small JSON API and serves
// the statically exported Next.js management UI.
//
// The API is a thin gateway: all state lives in the controller (bbolt) and is
// reached over gRPC.  It deliberately has no direct libvirt or database
// access.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/control"
)

// Backend is the controller RPC surface used by the management API.
type Backend interface {
	Snapshot(ctx context.Context) (control.Snapshot, error)
	CreateInstance(ctx context.Context, profile string) (control.Snapshot, control.Instance, error)
	DestroyInstance(ctx context.Context, name string) (control.Snapshot, error)
	Reconcile(ctx context.Context) (control.Snapshot, error)
	UpsertImage(ctx context.Context, image catalog.Image) (control.Snapshot, error)
	DeleteImage(ctx context.Context, id string) (control.Snapshot, error)
	UpsertProfile(ctx context.Context, profile catalog.Profile) (control.Snapshot, error)
	DeleteProfile(ctx context.Context, name string) (control.Snapshot, error)
	UpdateSettings(ctx context.Context, settings control.Settings) (control.Snapshot, error)
	UpdateGitea(ctx context.Context, update control.GiteaUpdate) (control.Snapshot, error)
}

// Options configures a Server.
type Options struct {
	Backend Backend
	Logger  *slog.Logger
	Version string
	Token   string
	UIDir   string
}

// Server serves the API and the exported UI.
type Server struct {
	backend Backend
	logger  *slog.Logger
	version string
	token   string
	uiDir   string
}

// New validates the options and returns a server.
func New(opts Options) (*Server, error) {
	if opts.Backend == nil {
		return nil, errors.New("api: nil backend")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		backend: opts.Backend,
		logger:  logger,
		version: opts.Version,
		token:   strings.TrimSpace(opts.Token),
		uiDir:   strings.TrimSpace(opts.UIDir),
	}, nil
}

// Handler returns the root handler (API + UI).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/", s.apiHandler())
	mux.Handle("/", http.HandlerFunc(s.handleUI))
	return mux
}

// ListenAndServe runs the HTTP server until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	if strings.TrimSpace(addr) == "" {
		return errors.New("api: empty listen address")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	server := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	err := server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) apiHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/overview", s.handleOverview)
	mux.HandleFunc("GET /api/v1/instances", s.handleListInstances)
	mux.HandleFunc("GET /api/v1/queue", s.handleListQueue)
	mux.HandleFunc("POST /api/v1/instances", s.handleCreateInstance)
	mux.HandleFunc("DELETE /api/v1/instances/{name}", s.handleDestroyInstance)
	mux.HandleFunc("POST /api/v1/reconcile", s.handleReconcile)
	mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/v1/settings", s.handlePutSettings)
	mux.HandleFunc("GET /api/v1/gitea", s.handleGetGitea)
	mux.HandleFunc("PUT /api/v1/gitea", s.handlePutGitea)
	mux.HandleFunc("GET /api/v1/images", s.handleListImages)
	mux.HandleFunc("POST /api/v1/images", s.handleUpsertImage)
	mux.HandleFunc("DELETE /api/v1/images/{id}", s.handleDeleteImage)
	mux.HandleFunc("GET /api/v1/profiles", s.handleListProfiles)
	mux.HandleFunc("POST /api/v1/profiles", s.handleUpsertProfile)
	mux.HandleFunc("DELETE /api/v1/profiles/{name}", s.handleDeleteProfile)

	var handler http.Handler = mux
	handler = s.withAuth(handler)
	handler = withCORS(handler)
	return handler
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Vary", "Origin")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" || r.URL.Path == "/api/v1/health" || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if token == "" {
			token = strings.TrimSpace(r.Header.Get("X-GAV-Token"))
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="gitea-actions-vm"`)
			writeError(w, http.StatusUnauthorized, "invalid or missing API token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": s.version})
}

func (s *Server) snapshot(ctx context.Context) (control.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.backend.Snapshot(ctx)
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap.Overview)
}

func (s *Server) handleListInstances(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap.Instances)
}

func (s *Server) handleListQueue(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap.Queue)
}

func (s *Server) handleCreateInstance(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Profile string `json:"profile"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && err != io.EOF {
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	_, inst, err := s.backend.CreateInstance(ctx, request.Profile)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, inst)
}

func (s *Server) handleDestroyInstance(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing VM name")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if _, err := s.backend.DestroyInstance(ctx, name); err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if _, err := s.backend.Reconcile(ctx); err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListImages(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap.Images)
}

func (s *Server) handleUpsertImage(w http.ResponseWriter, r *http.Request) {
	var image catalog.Image
	if err := json.NewDecoder(r.Body).Decode(&image); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	snap, err := s.backend.UpsertImage(ctx, image)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleDeleteImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing image id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	snap, err := s.backend.DeleteImage(ctx, id)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap.Profiles)
}

func (s *Server) handleUpsertProfile(w http.ResponseWriter, r *http.Request) {
	var profile catalog.Profile
	if err := json.NewDecoder(r.Body).Decode(&profile); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	snap, err := s.backend.UpsertProfile(ctx, profile)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing profile name")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	snap, err := s.backend.DeleteProfile(ctx, name)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap.Settings)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var settings control.Settings
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	snap, err := s.backend.UpdateSettings(ctx, settings)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleGetGitea(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap.Gitea)
}

func (s *Server) handlePutGitea(w http.ResponseWriter, r *http.Request) {
	var update control.GiteaUpdate
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	snap, err := s.backend.UpdateGitea(ctx, update)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func writeBackendError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		writeError(w, http.StatusGatewayTimeout, err.Error())
		return
	}
	switch status.Code(err) {
	case codes.NotFound:
		writeError(w, http.StatusNotFound, err.Error())
	case codes.InvalidArgument, codes.FailedPrecondition:
		writeError(w, http.StatusBadRequest, err.Error())
	case codes.Unauthenticated:
		writeError(w, http.StatusBadGateway, "controller authentication failed")
	case codes.ResourceExhausted:
		writeError(w, http.StatusTooManyRequests, err.Error())
	case codes.Unavailable:
		writeError(w, http.StatusBadGateway, "controller is unavailable: "+err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.uiDir == "" {
		writePlaceholderUI(w, "GAV_UI_DIR is empty")
		return
	}
	index := filepath.Join(s.uiDir, "index.html")
	if info, err := os.Stat(index); err != nil || info.IsDir() {
		writePlaceholderUI(w, "the management UI has not been built")
		return
	}
	clean := path.Clean("/" + r.URL.Path)
	rel := strings.TrimPrefix(clean, "/")
	target := filepath.Join(s.uiDir, filepath.FromSlash(rel))
	if !withinDir(s.uiDir, target) {
		http.NotFound(w, r)
		return
	}
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		s.serveFile(w, r, target, rel)
		return
	}
	if info, err := os.Stat(target + ".html"); err == nil && !info.IsDir() {
		s.serveFile(w, r, target+".html", rel+".html")
		return
	}
	s.serveFile(w, r, index, "index.html")
}

func withinDir(dir, target string) bool {
	dir = filepath.Clean(dir)
	target = filepath.Clean(target)
	if target == dir {
		return true
	}
	return strings.HasPrefix(target, dir+string(os.PathSeparator))
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, file, rel string) {
	if strings.HasPrefix(rel, "_next/static/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFile(w, r, file)
}

func writePlaceholderUI(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!doctype html>
<html lang="ja"><meta charset="utf-8"><title>gitea-actions-vm</title>
<style>body{font-family:system-ui,sans-serif;background:#171923;color:#e2e8f0;padding:3rem;line-height:1.7}code{background:#2d3748;padding:.15rem .4rem;border-radius:.3rem}</style>
<h1>gitea-actions-vm</h1>
<p>管理 UI はまだビルドされていません（%s）。</p>
<pre><code>cd ui &amp;&amp; npm ci &amp;&amp; npm run build</code></pre>
<p>その後 <code>gitea-actions-vm serve</code> を再起動するか、<code>GAV_UI_DIR</code> に
<code>ui/out</code> を指定してください。</p>
<p>API は <code>/api/v1/overview</code> で利用できます。</p>
</html>`, reason)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Default().Warn("api: encoding response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// ListenAddressIsLocal reports whether addr only accepts local connections.
func ListenAddressIsLocal(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
