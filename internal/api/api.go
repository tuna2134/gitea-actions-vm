// Package api exposes the gitea-actions-vm fleet over a small JSON API and
// serves the statically exported Next.js management UI.
//
// The API is intentionally small: read the fleet, create one VM, destroy one
// VM, and trigger a reconcile.  The heavy lifting (and all locking) stays in
// pool.Manager.
package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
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
	"sort"
	"strings"
	"time"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/ipam"
	"gitea-actions-vm/internal/pool"
	"gitea-actions-vm/internal/storage"
	"gitea-actions-vm/internal/vm"
)

// Fleet is the subset of pool.Manager used by the HTTP API.  It is an
// interface so handlers can be tested without libvirt.
type Fleet interface {
	Create(ctx context.Context, profile string) (pool.Instance, error)
	Destroy(ctx context.Context, name string) error
	Reconcile(ctx context.Context) error
	RequestJob(ctx context.Context, request pool.JobRequest) error
	CompleteJob(ctx context.Context, jobID int64) error
	PendingJobs() []pool.JobRequest
	Instances() []pool.Instance
	InstanceState(name string) (vm.State, error)
	Allocator() *ipam.Allocator
}

// Options configures a Server.
type Options struct {
	Fleet         Fleet
	Config        *config.Config
	Catalog       *catalog.Store
	Logger        *slog.Logger
	Version       string
	Token         string
	WebhookSecret string
	UIDir         string
}

// Server serves the API and the exported UI.
type Server struct {
	fleet         Fleet
	cfg           *config.Config
	catalog       *catalog.Store
	logger        *slog.Logger
	version       string
	token         string
	webhookSecret string
	uiDir         string
	started       time.Time
}

// New validates the options and returns a server.
func New(opts Options) (*Server, error) {
	if opts.Fleet == nil {
		return nil, errors.New("api: nil fleet")
	}
	if opts.Config == nil {
		return nil, errors.New("api: nil config")
	}
	if opts.Catalog == nil {
		return nil, errors.New("api: nil catalog")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		fleet:         opts.Fleet,
		cfg:           opts.Config,
		catalog:       opts.Catalog,
		logger:        logger,
		version:       opts.Version,
		token:         strings.TrimSpace(opts.Token),
		webhookSecret: strings.TrimSpace(opts.WebhookSecret),
		uiDir:         strings.TrimSpace(opts.UIDir),
		started:       time.Now(),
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
		WriteTimeout:      10 * time.Minute, // create/reconcile can be slow
		IdleTimeout:       2 * time.Minute,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	ui := s.uiDir
	if ui == "" {
		ui = "(disabled)"
	}
	s.logger.Info("management UI listening", "addr", addr, "ui_dir", ui, "auth", s.token != "")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// API
// ---------------------------------------------------------------------------

func (s *Server) apiHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/overview", s.handleOverview)
	mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/v1/settings", s.handlePutSettings)
	mux.HandleFunc("POST /api/v1/gitea/webhook", s.handleGiteaWebhook)
	mux.HandleFunc("GET /api/v1/instances", s.handleListInstances)
	mux.HandleFunc("GET /api/v1/queue", s.handleListQueue)
	mux.HandleFunc("POST /api/v1/instances", s.handleCreateInstance)
	mux.HandleFunc("DELETE /api/v1/instances/{name}", s.handleDestroyInstance)
	mux.HandleFunc("POST /api/v1/reconcile", s.handleReconcile)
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
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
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
		if s.token == "" || r.URL.Path == "/api/v1/health" || r.URL.Path == "/api/v1/gitea/webhook" || r.Method == http.MethodOptions {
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
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": s.version,
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.overview())
}

func (s *Server) handleListInstances(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.listInstances())
}

func (s *Server) handleListQueue(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.queue())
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

	inst, err := s.fleet.Create(ctx, request.Profile)
	if err != nil {
		s.logger.Error("api: create VM failed", "error", err)
		if errors.Is(err, catalog.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, pool.ErrMaxVMs) {
			writeError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s.toInstance(inst))
}

func (s *Server) handleDestroyInstance(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing VM name")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	if err := s.fleet.Destroy(ctx, name); err != nil {
		if errors.Is(err, pool.ErrInstanceNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		s.logger.Error("api: destroy VM failed", "vm", name, "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()

	if err := s.fleet.Reconcile(ctx); err != nil {
		s.logger.Error("api: reconcile failed", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "instances": s.listInstances()})
}

// ---------------------------------------------------------------------------
// catalog
// ---------------------------------------------------------------------------

func (s *Server) handleListImages(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.catalog.Images())
}

func (s *Server) handleUpsertImage(w http.ResponseWriter, r *http.Request) {
	var image catalog.Image
	if err := json.NewDecoder(r.Body).Decode(&image); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	// Validate that the path is a readable image the controller can upload.
	info, err := storage.InspectImage(image.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if info.Format != "qcow2" {
		writeError(w, http.StatusBadRequest, "only qcow2 cloud images can be resized; "+image.Path+" is "+info.Format)
		return
	}
	if err := s.catalog.UpsertImage(image); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.triggerReconcile()
	writeJSON(w, http.StatusOK, s.catalog.Snapshot())
}

func (s *Server) handleDeleteImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing image id")
		return
	}
	if err := s.catalog.DeleteImage(id); err != nil {
		if errors.Is(err, catalog.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.catalog.Snapshot())
}

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.catalog.Profiles())
}

func (s *Server) handleUpsertProfile(w http.ResponseWriter, r *http.Request) {
	var profile catalog.Profile
	if err := json.NewDecoder(r.Body).Decode(&profile); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	// Reject a profile set that cannot fit in the configured IP range before
	// writing it, so the UI gets a useful error instead of a reconcile loop.
	total := profile.PoolSize
	for _, existing := range s.catalog.Profiles() {
		if existing.Name == profile.Name {
			continue
		}
		total += existing.PoolSize
	}
	if alloc := s.fleet.Allocator(); alloc != nil && total > alloc.Usable() {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("total pool size %d exceeds the %d usable IP addresses", total, alloc.Usable()))
		return
	}
	if err := s.catalog.UpsertProfile(profile); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.triggerReconcile()
	writeJSON(w, http.StatusOK, s.catalog.Snapshot())
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing profile name")
		return
	}
	if err := s.catalog.DeleteProfile(name); err != nil {
		if errors.Is(err, catalog.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.triggerReconcile()
	writeJSON(w, http.StatusOK, s.catalog.Snapshot())
}

// triggerReconcile applies catalog changes in the background.  The controller
// loop would pick them up anyway; this just makes the UI feel immediate.
func (s *Server) triggerReconcile() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := s.fleet.Reconcile(ctx); err != nil {
			s.logger.Error("reconcile after catalog change failed", "error", err)
		}
	}()
}

// ---------------------------------------------------------------------------
// settings
// ---------------------------------------------------------------------------

type settingsView struct {
	Mode   string `json:"mode"`
	MaxVMs int    `json:"maxVms"`
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	cat := s.catalog.Snapshot()
	writeJSON(w, http.StatusOK, settingsView{Mode: cat.Mode, MaxVMs: cat.MaxVMs})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var request settingsView
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	mode := strings.TrimSpace(request.Mode)
	if mode == "" {
		mode = s.catalog.Snapshot().Mode
	}
	if err := s.catalog.UpdateSettings(mode, request.MaxVMs); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.triggerReconcile()
	writeJSON(w, http.StatusOK, s.catalog.Snapshot())
}

// ---------------------------------------------------------------------------
// Gitea workflow_job webhook
// ---------------------------------------------------------------------------

type giteaWorkflowJob struct {
	ID         int64    `json:"id"`
	RunID      int64    `json:"run_id"`
	Name       string   `json:"name"`
	Labels     []string `json:"labels"`
	Status     string   `json:"status"`
	RunnerID   int64    `json:"runner_id"`
	RunnerName string   `json:"runner_name"`
}

type giteaWebhookPayload struct {
	Action      string            `json:"action"`
	WorkflowJob *giteaWorkflowJob `json:"workflow_job"`
	Repository  *struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

func (s *Server) handleGiteaWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot read body: "+err.Error())
		return
	}
	if s.webhookSecret != "" && !s.verifyWebhook(body, r) {
		writeError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}
	event := r.Header.Get("X-Gitea-Event")
	if event != "" && event != "workflow_job" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var payload giteaWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	job := payload.WorkflowJob
	if job == nil || job.ID == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	repo := ""
	if payload.Repository != nil {
		repo = payload.Repository.FullName
	}

	switch payload.Action {
	case "queued":
		request := pool.JobRequest{
			ID:     job.ID,
			RunID:  job.RunID,
			Repo:   repo,
			Labels: job.Labels,
		}
		if err := s.fleet.RequestJob(r.Context(), request); err != nil {
			switch {
			case errors.Is(err, pool.ErrNoProfile):
				s.logger.Warn("ignoring job: no profile matches its labels", "job_id", job.ID, "labels", strings.Join(job.Labels, ","))
				writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "ignored": "no matching profile"})
				return
			case errors.Is(err, pool.ErrNotOnDemand):
				writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "ignored": "pool mode"})
				return
			}
			s.logger.Error("cannot queue job", "job_id", job.ID, "error", err)
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.triggerReconcile()
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	case "completed":
		go func(jobID int64) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if err := s.fleet.CompleteJob(ctx, jobID); err != nil {
				s.logger.Error("cannot delete VM for completed job", "job_id", jobID, "error", err)
			}
		}(job.ID)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) verifyWebhook(body []byte, r *http.Request) bool {
	signature := strings.TrimSpace(r.Header.Get("X-Gitea-Signature"))
	if signature == "" {
		signature = strings.TrimPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	}
	if signature == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(s.webhookSecret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(signature)), []byte(expected)) == 1
}

// ---------------------------------------------------------------------------
// views
// ---------------------------------------------------------------------------

type overview struct {
	Version           string            `json:"version"`
	UptimeSeconds     int64             `json:"uptimeSeconds"`
	PoolSize          int               `json:"poolSize"`
	Instances         int               `json:"instances"`
	Queued            int               `json:"queued"`
	Queue             []queueEntry      `json:"queue"`
	Mode              string            `json:"mode"`
	MaxVMs            int               `json:"maxVms"`
	WebhookConfigured bool              `json:"webhookConfigured"`
	Images            []catalog.Image   `json:"images"`
	Profiles          []catalog.Profile `json:"profiles"`
	CatalogFile       string            `json:"catalogFile"`
	Network           networkInfo       `json:"network"`
	IP                ipInfo            `json:"ip"`
	OS                osInfo            `json:"os"`
	Gitea             giteaInfo         `json:"gitea"`
	Storage           storageInfo       `json:"storage"`
	Controller        controllerInfo    `json:"controller"`
}

type networkInfo struct {
	Mode    string `json:"mode"`
	Bridge  string `json:"bridge"`
	Network string `json:"network"`
}

type ipInfo struct {
	CIDR      string   `json:"cidr"`
	Range     string   `json:"range"`
	Gateway   string   `json:"gateway"`
	DNS       []string `json:"dns"`
	MACPrefix string   `json:"macPrefix"`
	Usable    int      `json:"usable"`
}

type osInfo struct {
	ID        string `json:"id"`
	Arch      string `json:"arch"`
	BaseImage string `json:"baseImage"`
	MemoryMB  uint64 `json:"memoryMb"`
	VCPUs     int    `json:"vcpus"`
	DiskGB    uint64 `json:"diskGb"`
}

type giteaInfo struct {
	Configured    bool     `json:"configured"`
	URL           string   `json:"url"`
	Labels        []string `json:"labels"`
	RunnerVersion string   `json:"runnerVersion"`
	Ephemeral     bool     `json:"ephemeral"`
	Sudo          bool     `json:"sudo"`
	JobScript     bool     `json:"jobScript"`
}

type storageInfo struct {
	Pool string `json:"pool"`
	Dir  string `json:"dir"`
}

type controllerInfo struct {
	ReconcileInterval string `json:"reconcileInterval"`
	MaxLifetime       string `json:"maxLifetime"`
	ShutdownGrace     string `json:"shutdownGrace"`
}

type instanceView struct {
	Name        string    `json:"name"`
	State       string    `json:"state"`
	IP          string    `json:"ip"`
	MAC         string    `json:"mac"`
	PrefixLen   int       `json:"prefixLen"`
	Gateway     string    `json:"gateway"`
	OSID        string    `json:"osId"`
	JobID       int64     `json:"jobId,omitempty"`
	RunID       int64     `json:"runId,omitempty"`
	Repo        string    `json:"repo,omitempty"`
	ImageID     string    `json:"imageId"`
	Profile     string    `json:"profile"`
	Labels      []string  `json:"labels"`
	VCPUs       int       `json:"vcpus"`
	MemoryMB    uint64    `json:"memoryMb"`
	DiskGB      uint64    `json:"diskGb"`
	StoragePool string    `json:"storagePool"`
	RootVolume  string    `json:"rootVolume"`
	SeedVolume  string    `json:"seedVolume"`
	CreatedAt   time.Time `json:"createdAt"`
	AgeSeconds  int64     `json:"ageSeconds"`
	Runner      bool      `json:"runner"`
}

func (s *Server) overview() overview {
	c := s.cfg
	mode := "network"
	if c.Bridge != "" {
		mode = "bridge"
	}
	usable := 0
	if alloc := s.fleet.Allocator(); alloc != nil {
		usable = alloc.Usable()
	}
	// Keep slices non-nil so the JSON API always emits [] rather than null;
	// the UI renders them directly.
	labels := append([]string{}, c.RunnerLabels...)
	dns := append([]string{}, c.DNS()...)
	cat := s.catalog.Snapshot()
	images := append([]catalog.Image{}, cat.Images...)
	profiles := append([]catalog.Profile{}, cat.Profiles...)
	poolSize := 0
	for _, profile := range profiles {
		poolSize += profile.PoolSize
	}
	return overview{
		Version:           s.version,
		UptimeSeconds:     int64(time.Since(s.started).Seconds()),
		PoolSize:          poolSize,
		Instances:         len(s.fleet.Instances()),
		Queued:            len(s.fleet.PendingJobs()),
		Queue:             s.queue(),
		Mode:              cat.Mode,
		MaxVMs:            cat.MaxVMs,
		WebhookConfigured: s.webhookSecret != "",
		Images:            images,
		Profiles:          profiles,
		CatalogFile:       c.CatalogFile,
		Network: networkInfo{
			Mode:    mode,
			Bridge:  c.Bridge,
			Network: c.Network,
		},
		IP: ipInfo{
			CIDR:      c.IPCIDR,
			Range:     c.IPRange,
			Gateway:   c.IPGateway,
			DNS:       dns,
			MACPrefix: c.MACPrefix,
			Usable:    usable,
		},
		OS: osInfo{
			ID:        c.OSID,
			Arch:      c.ArchForOSInfo(),
			BaseImage: c.BaseImage,
			MemoryMB:  c.MemoryMB,
			VCPUs:     c.VCPUs,
			DiskGB:    c.DiskGB,
		},
		Gitea: giteaInfo{
			Configured:    c.RunnerEnabled(),
			URL:           c.GiteaURL,
			Labels:        labels,
			RunnerVersion: c.RunnerVersion,
			Ephemeral:     c.RunnerEphemeral,
			Sudo:          c.RunnerSudo,
			JobScript:     c.JobEnabled(),
		},
		Storage: storageInfo{
			Pool: c.StoragePool,
			Dir:  c.StorageDir,
		},
		Controller: controllerInfo{
			ReconcileInterval: c.ReconcileInterval.String(),
			MaxLifetime:       c.MaxLifetime.String(),
			ShutdownGrace:     c.ShutdownGrace.String(),
		},
	}
}

func (s *Server) listInstances() []instanceView {
	instances := s.fleet.Instances()
	views := make([]instanceView, 0, len(instances))
	for _, inst := range instances {
		views = append(views, s.toInstance(inst))
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].CreatedAt.Equal(views[j].CreatedAt) {
			return views[i].Name < views[j].Name
		}
		return views[i].CreatedAt.Before(views[j].CreatedAt)
	})
	return views
}

type queueEntry struct {
	Position       int      `json:"position"`
	JobID          int64    `json:"jobId"`
	RunID          int64    `json:"runId,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Labels         []string `json:"labels"`
	WaitingSeconds int64    `json:"waitingSeconds"`
}

func (s *Server) queue() []queueEntry {
	pending := s.fleet.PendingJobs()
	out := make([]queueEntry, 0, len(pending))
	now := time.Now()
	for index, job := range pending {
		waiting := int64(0)
		if !job.EnqueuedAt.IsZero() {
			waiting = int64(now.Sub(job.EnqueuedAt).Seconds())
			if waiting < 0 {
				waiting = 0
			}
		}
		out = append(out, queueEntry{
			Position:       index + 1,
			JobID:          job.ID,
			RunID:          job.RunID,
			Repo:           job.Repo,
			Labels:         append([]string{}, job.Labels...),
			WaitingSeconds: waiting,
		})
	}
	return out
}

func (s *Server) toInstance(inst pool.Instance) instanceView {
	state := vm.StateUnknown
	if current, err := s.fleet.InstanceState(inst.Name); err == nil {
		state = current
	} else if errors.Is(err, vm.ErrDomainNotFound) {
		state = vm.StateAbsent
	}
	age := int64(0)
	if !inst.CreatedAt.IsZero() {
		age = int64(time.Since(inst.CreatedAt).Seconds())
		if age < 0 {
			age = 0
		}
	}
	return instanceView{
		Name:        inst.Name,
		State:       string(state),
		IP:          inst.IP,
		MAC:         inst.MAC,
		PrefixLen:   inst.PrefixLen,
		Gateway:     inst.Gateway,
		OSID:        inst.OSID,
		JobID:       inst.JobID,
		RunID:       inst.RunID,
		Repo:        inst.Repo,
		ImageID:     inst.ImageID,
		Profile:     inst.Profile,
		Labels:      append([]string{}, inst.Labels...),
		VCPUs:       inst.VCPUs,
		MemoryMB:    inst.MemoryMB,
		DiskGB:      inst.DiskGB,
		StoragePool: inst.Pool,
		RootVolume:  inst.RootVolume,
		SeedVolume:  inst.SeedVolume,
		CreatedAt:   inst.CreatedAt,
		AgeSeconds:  age,
		Runner:      inst.Runner,
	}
}

// ---------------------------------------------------------------------------
// static UI
// ---------------------------------------------------------------------------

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
	// Next.js export with trailingSlash writes route/index.html.  Falling
	// back to the single-page index also makes deep links work.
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

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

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
