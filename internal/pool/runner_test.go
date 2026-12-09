package pool

import (
	"testing"

	"gitea-actions-vm/internal/config"
)

func TestRunnerFromConfigDerivesDownloadURL(t *testing.T) {
	cfg := &config.Config{
		RunnerVersion:     "5.2.0",
		RunnerDownloadURL: "",
		RunnerUser:        "runner",
		RunnerWorkDir:     "/var/lib/gitea-runner",
	}
	const want = "https://dl.gitea.com/gitea-runner/5.2.0/gitea-runner-5.2.0-linux-amd64"
	if got := runnerFromConfig(cfg, "x86_64").DownloadURL; got != want {
		t.Fatalf("DownloadURL = %q, want %q", got, want)
	}
	if got := runnerFromConfig(cfg, "aarch64").DownloadURL; got != "https://dl.gitea.com/gitea-runner/5.2.0/gitea-runner-5.2.0-linux-arm64" {
		t.Fatalf("arm64 DownloadURL = %q", got)
	}
	cfg.RunnerDownloadURL = "https://mirror.example.com/gitea-runner"
	if got := runnerFromConfig(cfg, "x86_64").DownloadURL; got != cfg.RunnerDownloadURL {
		t.Fatalf("explicit DownloadURL = %q", got)
	}
}
