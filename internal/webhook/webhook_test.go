package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/pool"
)

type fakeController struct {
	gitea      catalog.Gitea
	jobs       []pool.JobRequest
	completed  []int64
	reconciled int
}

func (f *fakeController) Gitea() catalog.Gitea { return f.gitea }

func (f *fakeController) RequestJob(_ context.Context, request pool.JobRequest) error {
	f.jobs = append(f.jobs, request)
	return nil
}

func (f *fakeController) CompleteJob(_ context.Context, jobID int64) error {
	f.completed = append(f.completed, jobID)
	return nil
}

func (f *fakeController) Reconcile(context.Context) error {
	f.reconciled++
	return nil
}

func signed(secret, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitea-Event", "workflow_job")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	req.Header.Set("X-Gitea-Signature", hex.EncodeToString(mac.Sum(nil)))
	return req
}

func TestWebhookQueuedAndCompleted(t *testing.T) {
	controller := &fakeController{gitea: catalog.Gitea{WebhookSecret: "s3cret"}}
	cfg := &config.Config{WebhookAddr: "127.0.0.1:8081"}
	server := New(controller, cfg, nil)
	handler := server.Handler()

	const queued = `{"action":"queued","workflow_job":{"id":42,"run_id":7,"labels":["ubuntu-24.04"]},"repository":{"full_name":"owner/repo"}}`
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader([]byte(queued))))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, signed("wrong", queued))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong signature status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, signed("s3cret", queued))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("queued status = %d, body = %s", rec.Code, rec.Body)
	}
	if len(controller.jobs) != 1 || controller.jobs[0].ID != 42 || controller.jobs[0].Repo != "owner/repo" {
		t.Fatalf("jobs = %+v", controller.jobs)
	}

	const completed = `{"action":"completed","workflow_job":{"id":42,"run_id":7,"labels":["ubuntu-24.04"]},"repository":{"full_name":"owner/repo"}}`
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, signed("s3cret", completed))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("completed status = %d", rec.Code)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(controller.completed) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if len(controller.completed) != 1 || controller.completed[0] != 42 {
		t.Fatalf("completed = %v", controller.completed)
	}
}

func TestWebhookRequiresSecret(t *testing.T) {
	controller := &fakeController{}
	server := New(controller, &config.Config{}, nil)
	rec := httptest.NewRecorder()
	body := `{"action":"queued","workflow_job":{"id":1}}`
	server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader([]byte(body))))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	var errBody map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody["error"] == "" {
		t.Fatalf("error body = %s", rec.Body)
	}
}
