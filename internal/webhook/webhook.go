// Package webhook receives Gitea workflow_job events for the runner
// controller.  It is deliberately separate from the management API: the
// controller owns the webhook listener, and the UI/API server does not need
// to be reachable by Gitea.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/pool"
)

// Controller is the subset of pool.Manager used by the webhook listener.
type Controller interface {
	Gitea() catalog.Gitea
	RequestJob(ctx context.Context, request pool.JobRequest) error
	CompleteJob(ctx context.Context, jobID int64) error
	Reconcile(ctx context.Context) error
}

// Server is an HTTP listener for Gitea's workflow_job webhook.
type Server struct {
	controller Controller
	cfg        *config.Config
	logger     *slog.Logger
}

// New builds a webhook server.
func New(controller Controller, cfg *config.Config, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{controller: controller, cfg: cfg, logger: logger}
}

// URL returns the URL to configure in Gitea.
func (s *Server) URL() string {
	if g := s.controller.Gitea(); g.WebhookURL != "" {
		return g.WebhookURL
	}
	if s.cfg == nil {
		return ""
	}
	return s.cfg.WebhookURL()
}

type workflowJob struct {
	ID         int64    `json:"id"`
	RunID      int64    `json:"run_id"`
	Name       string   `json:"name"`
	Labels     []string `json:"labels"`
	Status     string   `json:"status"`
	RunnerID   int64    `json:"runner_id"`
	RunnerName string   `json:"runner_name"`
}

type payload struct {
	Action      string       `json:"action"`
	WorkflowJob *workflowJob `json:"workflow_job"`
	Repository  *struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// Handler returns the HTTP handler (POST /webhook).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhook", s.handle)
	return mux
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot read body: "+err.Error())
		return
	}
	secret := s.controller.Gitea().WebhookSecret
	if secret == "" {
		writeError(w, http.StatusServiceUnavailable, "webhook secret is not configured; set it in the Web UI or GAV_GITEA_WEBHOOK_SECRET")
		return
	}
	if !verifySignature(secret, body, r) {
		writeError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}
	event := r.Header.Get("X-Gitea-Event")
	if event != "" && event != "workflow_job" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
		return
	}
	job := p.WorkflowJob
	if job == nil || job.ID == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	repo := ""
	if p.Repository != nil {
		repo = p.Repository.FullName
	}

	switch p.Action {
	case "queued":
		request := pool.JobRequest{ID: job.ID, RunID: job.RunID, Repo: repo, Labels: job.Labels}
		if err := s.controller.RequestJob(r.Context(), request); err != nil {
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
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := s.controller.Reconcile(ctx); err != nil {
				s.logger.Error("reconcile after webhook failed", "error", err)
			}
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	case "completed":
		go func(jobID int64) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if err := s.controller.CompleteJob(ctx, jobID); err != nil {
				s.logger.Error("cannot delete VM for completed job", "job_id", jobID, "error", err)
			}
		}(job.ID)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func verifySignature(secret string, body []byte, r *http.Request) bool {
	signature := strings.TrimSpace(r.Header.Get("X-Gitea-Signature"))
	if signature == "" {
		signature = strings.TrimPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	}
	if signature == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(signature)), []byte(expected)) == 1
}

// ListenAndServe runs the webhook listener until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if s.cfg == nil || strings.TrimSpace(s.cfg.WebhookAddr) == "" {
		return nil
	}
	server := &http.Server{
		Addr:              s.cfg.WebhookAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	server.BaseContext = func(net.Listener) context.Context { return ctx }

	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	s.logger.Info("webhook listener started", "addr", s.cfg.WebhookAddr, "url", s.URL())
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
