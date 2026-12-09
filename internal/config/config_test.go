package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	names := []string{
		"GAV_LIBVIRT_URI", "GAV_STATE_DIR", "GAV_DB_FILE", "GAV_CATALOG_FILE", "GAV_IMAGE_CACHE_DIR", "GAV_STORAGE_POOL", "GAV_STORAGE_DIR",
		"GAV_DOMAIN_PREFIX", "GAV_DOMAIN_TYPE", "GAV_OSINFO_DB", "GAV_OS_ID", "GAV_ARCH",
		"GAV_BASE_IMAGE", "GAV_MEMORY_MB", "GAV_VCPUS", "GAV_DISK_GB",
		"GAV_BRIDGE", "GAV_NETWORK", "GAV_DHCP", "GAV_IP_RANGE", "GAV_IP_CIDR", "GAV_IP_GATEWAY",
		"GAV_IP_DNS", "GAV_IP_EXCLUDE", "GAV_MAC_PREFIX", "GAV_NIC_MODEL", "GAV_MTU",
		"GAV_POOL_SIZE", "GAV_POOL_MODE", "GAV_MAX_VMS", "GAV_GITEA_WEBHOOK_SECRET",
		"GAV_RECONCILE_INTERVAL", "GAV_MAX_LIFETIME", "GAV_SHUTDOWN_GRACE",
		"GAV_GITEA_URL", "GAV_RUNNER_REGISTRATION_TOKEN", "GITEA_RUNNER_REGISTRATION_TOKEN",
		"GAV_RUNNER_LABELS", "GAV_RUNNER_VERSION", "GAV_RUNNER_DOWNLOAD_URL", "GAV_RUNNER_SHA256",
		"GAV_RUNNER_BINARY", "GAV_RUNNER_USER", "GAV_RUNNER_INSTALL_DIR", "GAV_RUNNER_TIMEOUT",
		"GAV_RUNNER_EPHEMERAL", "GAV_RUNNER_INSECURE", "GAV_RUNNER_DISABLE_CACHE",
		"GAV_RUNNER_EXTRA_ARGS", "GAV_RUNNER_WORK_DIR", "GAV_SSH_KEY_FILE",
		"GAV_SSH_AUTHORIZED_KEYS", "GAV_JOB_SCRIPT", "GAV_LOG_LEVEL",
		"GAV_WEBHOOK_ADDR", "GAV_WEBHOOK_URL", "GAV_GRPC_ADDR", "GAV_GRPC_TOKEN",
	}
	for _, name := range names {
		t.Setenv(name, "")
	}
}

func validEnv(t *testing.T) {
	t.Helper()
	clearEnv(t)
	t.Setenv("GAV_BASE_IMAGE", "/var/lib/libvirt/images/noble.qcow2")
	t.Setenv("GAV_IP_RANGE", "192.168.122.100-192.168.122.110")
	t.Setenv("GAV_IP_CIDR", "192.168.122.0/24")
	t.Setenv("GAV_IP_GATEWAY", "192.168.122.1")
	t.Setenv("GAV_BRIDGE", "br0")
}

func TestUIOnlyConfig(t *testing.T) {
	clearEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.BaseImage != "" {
		t.Errorf("BaseImage = %q", cfg.BaseImage)
	}
	if cfg.IPRange != "" || cfg.IPCIDR != "" || cfg.IPGateway != "" {
		t.Errorf("unexpected IP defaults: %+v", cfg)
	}
	if cfg.Network != DefaultNetwork {
		t.Errorf("Network = %q", cfg.Network)
	}
}

func TestDHCPConfig(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_DHCP", "true")
	t.Setenv("GAV_IP_RANGE", "")
	t.Setenv("GAV_IP_CIDR", "")
	t.Setenv("GAV_IP_GATEWAY", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.DHCP {
		t.Fatal("DHCP = false")
	}
}

func TestLoadDefaults(t *testing.T) {
	validEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OSID != DefaultOSID {
		t.Errorf("OSID = %q", cfg.OSID)
	}
	if cfg.Network != DefaultNetwork {
		t.Errorf("Network = %q", cfg.Network)
	}
	if cfg.PoolSize != DefaultPoolSize {
		t.Errorf("PoolSize = %d", cfg.PoolSize)
	}
	if cfg.ImageCacheDir != filepath.Join(cfg.StateDir, "images") {
		t.Errorf("ImageCacheDir = %q", cfg.ImageCacheDir)
	}
	if cfg.DBFile != filepath.Join(cfg.StateDir, "controller.db") {
		t.Errorf("DBFile = %q", cfg.DBFile)
	}
	if cfg.GRPCAddr != DefaultGRPCAddr {
		t.Errorf("GRPCAddr = %q", cfg.GRPCAddr)
	}
	if cfg.WebhookAddr != DefaultWebhookAddr {
		t.Errorf("WebhookAddr = %q", cfg.WebhookAddr)
	}
	if cfg.ReconcileInterval != 5*time.Second {
		t.Errorf("ReconcileInterval = %s", cfg.ReconcileInterval)
	}
	if cfg.MaxLifetime != 6*time.Hour {
		t.Errorf("MaxLifetime = %s", cfg.MaxLifetime)
	}
	if cfg.RunnerEnabled() || cfg.JobEnabled() {
		t.Error("runner or job unexpectedly enabled")
	}
	if cfg.NetworkDescription() != "bridge br0" {
		t.Errorf("NetworkDescription = %q", cfg.NetworkDescription())
	}
	if dns := cfg.DNS(); len(dns) != 1 || dns[0] != "192.168.122.1" {
		t.Errorf("DNS() = %v, want the gateway", dns)
	}
}

func TestBridgeTakesPrecedenceOverNetwork(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_NETWORK", "runner-net")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NetworkDescription() != "bridge br0" {
		t.Fatalf("NetworkDescription = %q", cfg.NetworkDescription())
	}

	// Without a bridge the libvirt network is used.
	if err := os.Unsetenv("GAV_BRIDGE"); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NetworkDescription() != "libvirt network runner-net" {
		t.Fatalf("NetworkDescription = %q", cfg.NetworkDescription())
	}
}

func TestRunnerConfiguration(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_GITEA_URL", "https://gitea.example.com/")
	t.Setenv("GAV_RUNNER_REGISTRATION_TOKEN", "secret-token")
	t.Setenv("GAV_RUNNER_LABELS", "ubuntu-24.04:host, linux:host ")
	t.Setenv("GAV_RUNNER_VERSION", "5.2.0")
	t.Setenv("GAV_RUNNER_TIMEOUT", "90m")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.RunnerEnabled() {
		t.Fatal("RunnerEnabled = false")
	}
	if cfg.GiteaURL != "https://gitea.example.com" {
		t.Errorf("GiteaURL = %q", cfg.GiteaURL)
	}
	if len(cfg.RunnerLabels) != 2 || cfg.RunnerLabels[0] != "ubuntu-24.04:host" {
		t.Errorf("RunnerLabels = %v", cfg.RunnerLabels)
	}
	if cfg.RunnerTimeout != 90*time.Minute {
		t.Errorf("RunnerTimeout = %s", cfg.RunnerTimeout)
	}
	want := "https://dl.gitea.com/gitea-runner/5.2.0/gitea-runner-5.2.0-linux-amd64"
	if cfg.RunnerDownloadURL != want {
		t.Errorf("RunnerDownloadURL = %q, want %q", cfg.RunnerDownloadURL, want)
	}
}

func TestRegistrationTokenFallback(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_GITEA_URL", "https://gitea.example.com")
	t.Setenv("GITEA_RUNNER_REGISTRATION_TOKEN", "fallback-token")
	t.Setenv("GAV_RUNNER_LABELS", "linux:host")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RegistrationToken != "fallback-token" {
		t.Fatalf("RegistrationToken = %q", cfg.RegistrationToken)
	}
}

func TestRunnerRequiresTokenAndLabels(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_GITEA_URL", "https://gitea.example.com")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted a runner without token or labels")
	}
}

func TestInvalidIPConfigurationIsReported(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_IP_RANGE", "10.0.0.5-10.0.0.1")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted an inverted IP range")
	}
}

func TestCatalogFileAllowsMissingBaseImage(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_BASE_IMAGE", "")
	catalogPath := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalogPath, []byte(`{"version":1,"images":[],"profiles":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAV_CATALOG_FILE", catalogPath)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.CatalogFile != catalogPath {
		t.Fatalf("CatalogFile = %q", cfg.CatalogFile)
	}
}

func TestCatalogFileDefaultsToStateDir(t *testing.T) {
	validEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CatalogFile != filepath.Join(cfg.StateDir, "catalog.json") {
		t.Fatalf("CatalogFile = %q", cfg.CatalogFile)
	}
}

func TestSchedulingDefaults(t *testing.T) {
	validEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PoolMode != "on-demand" || cfg.MaxVMs != 10 {
		t.Fatalf("mode/max = %q/%d", cfg.PoolMode, cfg.MaxVMs)
	}
	t.Setenv("GAV_POOL_MODE", "pool")
	t.Setenv("GAV_MAX_VMS", "3")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PoolMode != "pool" || cfg.MaxVMs != 3 {
		t.Fatalf("mode/max = %q/%d", cfg.PoolMode, cfg.MaxVMs)
	}
	t.Setenv("GAV_POOL_MODE", "sometimes")
	if _, err := Load(); err == nil {
		t.Fatal("accepted an invalid mode")
	}
}

func TestBadDurationIsReported(t *testing.T) {
	validEnv(t)
	t.Setenv("GAV_MAX_LIFETIME", "six hours")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "GAV_MAX_LIFETIME") {
		t.Fatalf("Load error = %v", err)
	}
}

func TestJobScriptIsReadAtStartup(t *testing.T) {
	validEnv(t)
	path := filepath.Join(t.TempDir(), "job.sh")
	if err := os.WriteFile(path, []byte("#!/bin/bash\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAV_JOB_SCRIPT", path)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.JobEnabled() || !strings.Contains(cfg.JobScriptContent, "echo hi") {
		t.Fatalf("job script not loaded: %q", cfg.JobScriptContent)
	}

	t.Setenv("GAV_JOB_SCRIPT", filepath.Join(t.TempDir(), "missing.sh"))
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted a missing job script")
	}
}

func TestSSHKeyFile(t *testing.T) {
	validEnv(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest test@example"
	if err := os.WriteFile(path, []byte("# comment\n"+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAV_SSH_KEY_FILE", path)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SSHAuthorizedKeys) != 1 || cfg.SSHAuthorizedKeys[0] != key {
		t.Fatalf("SSH keys = %v", cfg.SSHAuthorizedKeys)
	}
}
