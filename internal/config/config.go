// Package config loads the gitea-actions-vm configuration from the process
// environment.
//
// Every knob is an environment variable.  The most important ones for the
// "create a VM, run exactly one job, delete the VM" lifecycle are:
//
//	GAV_BRIDGE       host bridge to attach runner VMs to (takes precedence
//	                 over GAV_NETWORK)
//	GAV_NETWORK      libvirt network to attach runner VMs to when no
//	                 bridge is configured
//	GAV_IP_CIDR      IPv4 subnet the runner VMs live in
//	GAV_IP_RANGE     inclusive first-last address range handed out to VMs
//	GAV_IP_GATEWAY   default gateway for the runner VMs
//	GAV_IP_DNS       resolvers for the runner VMs (default: the gateway)
//
// See README.md for the complete reference.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gitea-actions-vm/internal/ipam"
)

// Defaults.  They are intentionally conservative: one warm runner VM, the
// current Gitea runner release, and the Ubuntu 24.04 osinfo profile.
const (
	DefaultLibvirtURI        = "qemu:///system"
	DefaultStateDir          = "/var/lib/gitea-actions-vm"
	DefaultStoragePool       = "gitea-actions-vm"
	DefaultStorageDir        = "/var/lib/libvirt/images/gitea-actions-vm"
	DefaultDomainPrefix      = "gav"
	DefaultDomainType        = "kvm"
	DefaultOSID              = "ubuntu24.04"
	DefaultNetwork           = "default"
	DefaultMACPrefix         = "52:54:00"
	DefaultPoolSize          = 1
	DefaultReconcileInterval = 5 * time.Second
	DefaultMaxLifetime       = 6 * time.Hour
	DefaultShutdownGrace     = 60 * time.Second
	DefaultRunnerVersion     = "5.2.0"
	DefaultRunnerBinary      = "gitea-runner"
	DefaultRunnerUser        = "runner"
	DefaultRunnerInstallDir  = "/usr/local/bin"
	DefaultRunnerTimeout     = 3 * time.Hour
	DefaultLogLevel          = "info"
	DefaultPoolMode          = "on-demand"
	DefaultMaxVMs            = 10
	DefaultHTTPAddr          = "127.0.0.1:8080"
	DefaultWebhookAddr       = "127.0.0.1:8081"
	DefaultGRPCAddr          = "127.0.0.1:9090"
	DefaultUIDir             = "ui/out"
)

// Config is the fully parsed and validated runtime configuration.
type Config struct {
	// libvirt connection and storage.
	LibvirtURI    string
	StateDir      string
	DBFile        string
	CatalogFile   string
	ImageCacheDir string
	StoragePool   string
	StorageDir    string
	DomainPrefix  string
	DomainType    string
	// Guest profile.
	OSInfoDB  string
	OSID      string
	Arch      string
	BaseImage string
	MemoryMB  uint64
	VCPUs     int
	DiskGB    uint64

	// Networking.
	Bridge    string
	Network   string
	IPRange   string
	IPCIDR    string
	IPGateway string
	// DHCP makes cloud-init use DHCP instead of the static range.  Profiles
	// can override this individually.
	DHCP      bool
	IPDNS     []string
	IPExclude []string
	MACPrefix string
	NICModel  string
	MTU       int

	// Scheduling behaviour.
	PoolMode string
	MaxVMs   int

	// Pool behaviour (only used in pool mode, or as the first profile's
	// seed value).
	PoolSize          int
	ReconcileInterval time.Duration
	MaxLifetime       time.Duration
	ShutdownGrace     time.Duration

	// Gitea Actions runner provisioned inside each VM.
	GiteaURL           string
	GiteaWebhookSecret string
	RegistrationToken  string
	RunnerLabels       []string
	RunnerVersion      string
	RunnerDownloadURL  string
	RunnerSHA256       string
	RunnerBinary       string
	RunnerUser         string
	RunnerInstallDir   string
	RunnerTimeout      time.Duration
	RunnerEphemeral    bool
	RunnerSudo         bool
	SSHAuthorizedKeys  []string
	SSHKeyFile         string
	JobScript          string
	JobScriptContent   string
	RunnerExtraArgs    []string
	RunnerDisableCache bool
	RunnerInsecure     bool
	RunnerWorkDir      string
	// Management UI / HTTP API (serve command).
	HTTPAddr         string
	UIDir            string
	HTTPToken        string
	WebhookAddr      string
	WebhookPublicURL string
	GRPCAddr         string
	GRPCToken        string

	// CloudInitPackages are installed by cloud-init before the runner starts.
	CloudInitPackages      []string
	CloudInitPackageUpdate bool
	// DebugHold keeps the guest up after the bootstrap script exits so the
	// bootstrap log can be inspected over SSH.  Never enable it in
	// production; the controller will reap the VM at GAV_MAX_LIFETIME.
	DebugHold bool
	LogLevel  slog.Level
}

// Load reads the configuration from the environment.  It returns an error
// that lists every invalid variable, so a single run reports all mistakes.
func Load() (*Config, error) {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	cfg := &Config{
		LibvirtURI:         envString("GAV_LIBVIRT_URI", DefaultLibvirtURI),
		StateDir:           envString("GAV_STATE_DIR", DefaultStateDir),
		DBFile:             strings.TrimSpace(os.Getenv("GAV_DB_FILE")),
		CatalogFile:        strings.TrimSpace(os.Getenv("GAV_CATALOG_FILE")),
		ImageCacheDir:      strings.TrimSpace(os.Getenv("GAV_IMAGE_CACHE_DIR")),
		StoragePool:        envString("GAV_STORAGE_POOL", DefaultStoragePool),
		StorageDir:         envString("GAV_STORAGE_DIR", DefaultStorageDir),
		DomainPrefix:       envString("GAV_DOMAIN_PREFIX", DefaultDomainPrefix),
		DomainType:         envString("GAV_DOMAIN_TYPE", DefaultDomainType),
		OSInfoDB:           os.Getenv("GAV_OSINFO_DB"),
		OSID:               envString("GAV_OS_ID", DefaultOSID),
		Arch:               envString("GAV_ARCH", ""),
		BaseImage:          os.Getenv("GAV_BASE_IMAGE"),
		Bridge:             strings.TrimSpace(os.Getenv("GAV_BRIDGE")),
		Network:            envString("GAV_NETWORK", DefaultNetwork),
		DHCP:               envBool(fail, "GAV_DHCP", false),
		IPRange:            strings.TrimSpace(os.Getenv("GAV_IP_RANGE")),
		IPCIDR:             strings.TrimSpace(os.Getenv("GAV_IP_CIDR")),
		IPGateway:          strings.TrimSpace(os.Getenv("GAV_IP_GATEWAY")),
		MACPrefix:          envString("GAV_MAC_PREFIX", DefaultMACPrefix),
		NICModel:           strings.TrimSpace(os.Getenv("GAV_NIC_MODEL")),
		GiteaURL:           strings.TrimRight(envString("GAV_GITEA_URL", ""), "/"),
		RegistrationToken:  envString("GAV_RUNNER_REGISTRATION_TOKEN", envString("GITEA_RUNNER_REGISTRATION_TOKEN", "")),
		RunnerVersion:      envString("GAV_RUNNER_VERSION", DefaultRunnerVersion),
		RunnerDownloadURL:  strings.TrimSpace(os.Getenv("GAV_RUNNER_DOWNLOAD_URL")),
		RunnerSHA256:       strings.TrimSpace(os.Getenv("GAV_RUNNER_SHA256")),
		RunnerBinary:       envString("GAV_RUNNER_BINARY", DefaultRunnerBinary),
		RunnerUser:         envString("GAV_RUNNER_USER", DefaultRunnerUser),
		RunnerInstallDir:   envString("GAV_RUNNER_INSTALL_DIR", DefaultRunnerInstallDir),
		SSHKeyFile:         strings.TrimSpace(os.Getenv("GAV_SSH_KEY_FILE")),
		JobScript:          strings.TrimSpace(os.Getenv("GAV_JOB_SCRIPT")),
		RunnerWorkDir:      envString("GAV_RUNNER_WORK_DIR", "/var/lib/gitea-runner"),
		PoolMode:           envString("GAV_POOL_MODE", DefaultPoolMode),
		MaxVMs:             envInt(fail, "GAV_MAX_VMS", DefaultMaxVMs),
		GiteaWebhookSecret: strings.TrimSpace(os.Getenv("GAV_GITEA_WEBHOOK_SECRET")),
		HTTPAddr:           strings.TrimSpace(os.Getenv("GAV_HTTP_ADDR")),
		UIDir:              envString("GAV_UI_DIR", DefaultUIDir),
		HTTPToken:          strings.TrimSpace(os.Getenv("GAV_HTTP_TOKEN")),
		WebhookAddr:        envString("GAV_WEBHOOK_ADDR", DefaultWebhookAddr),
		WebhookPublicURL:   strings.TrimSpace(os.Getenv("GAV_WEBHOOK_URL")),
		GRPCAddr:           envString("GAV_GRPC_ADDR", DefaultGRPCAddr),
		GRPCToken:          strings.TrimSpace(os.Getenv("GAV_GRPC_TOKEN")),
	}

	if raw, ok := os.LookupEnv("GAV_CLOUD_INIT_PACKAGES"); ok {
		cfg.CloudInitPackages = splitList(raw)
	} else {
		// The Gitea runner needs git to fetch actions and to check out the
		// repository, and node to run JavaScript actions (actions/checkout
		// and friends).  Debian/Ubuntu cloud images ship neither.
		cfg.CloudInitPackages = []string{"git", "nodejs"}
	}

	cfg.IPDNS = splitList(os.Getenv("GAV_IP_DNS"))
	cfg.IPExclude = splitList(os.Getenv("GAV_IP_EXCLUDE"))
	cfg.RunnerLabels = splitList(os.Getenv("GAV_RUNNER_LABELS"))
	cfg.RunnerExtraArgs = splitList(os.Getenv("GAV_RUNNER_EXTRA_ARGS"))

	if raw := strings.TrimSpace(os.Getenv("GAV_SSH_AUTHORIZED_KEYS")); raw != "" {
		cfg.SSHAuthorizedKeys = splitList(raw)
	}

	cfg.MemoryMB = envUint(fail, "GAV_MEMORY_MB", 0)
	cfg.DiskGB = envUint(fail, "GAV_DISK_GB", 0)
	cfg.VCPUs = envInt(fail, "GAV_VCPUS", 0)
	cfg.PoolSize = envInt(fail, "GAV_POOL_SIZE", DefaultPoolSize)
	cfg.MTU = envInt(fail, "GAV_MTU", 0)

	cfg.ReconcileInterval = envDuration(fail, "GAV_RECONCILE_INTERVAL", DefaultReconcileInterval)
	cfg.MaxLifetime = envDuration(fail, "GAV_MAX_LIFETIME", DefaultMaxLifetime)
	cfg.ShutdownGrace = envDuration(fail, "GAV_SHUTDOWN_GRACE", DefaultShutdownGrace)
	cfg.RunnerTimeout = envDuration(fail, "GAV_RUNNER_TIMEOUT", DefaultRunnerTimeout)

	cfg.RunnerEphemeral = envBool(fail, "GAV_RUNNER_EPHEMERAL", true)
	cfg.RunnerSudo = envBool(fail, "GAV_RUNNER_SUDO", true)
	cfg.CloudInitPackageUpdate = envBool(fail, "GAV_CLOUD_INIT_PACKAGE_UPDATE", true)
	cfg.DebugHold = envBool(fail, "GAV_DEBUG_HOLD", false)
	cfg.RunnerDisableCache = envBool(fail, "GAV_RUNNER_DISABLE_CACHE", true)
	cfg.RunnerInsecure = envBool(fail, "GAV_RUNNER_INSECURE", false)

	cfg.LogLevel = parseLogLevel(fail, os.Getenv("GAV_LOG_LEVEL"))

	if cfg.Arch == "" {
		cfg.Arch = defaultArch()
	}

	// SSH key file takes precedence over GAV_SSH_AUTHORIZED_KEYS.
	if cfg.SSHKeyFile != "" {
		keys, err := readSSHKeys(cfg.SSHKeyFile)
		if err != nil {
			fail("GAV_SSH_KEY_FILE: %v", err)
		} else {
			cfg.SSHAuthorizedKeys = keys
		}
	}

	// The job script is read once at start-up so a typo fails fast instead of
	// producing a fleet of VMs that cannot run their job.
	if cfg.JobScript != "" {
		content, err := os.ReadFile(cfg.JobScript)
		if err != nil {
			fail("GAV_JOB_SCRIPT: %v", err)
		} else {
			cfg.JobScriptContent = string(content)
		}
	}

	// Runner download URL is derived from the version when not overridden.
	if cfg.RunnerDownloadURL == "" && cfg.RunnerEnabled() {
		url, err := defaultRunnerDownloadURL(cfg.RunnerVersion, cfg.Arch)
		if err != nil {
			fail("GAV_RUNNER_VERSION: %v", err)
		} else {
			cfg.RunnerDownloadURL = url
		}
	}

	cfg.normalise()

	if err := cfg.validate(); err != nil {
		problems = append(problems, err.Error())
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return cfg, nil
}

// normalise trims whitespace, expands the libvirt URI and fills defaults
// that depend on other values.
func (c *Config) normalise() {
	c.LibvirtURI = strings.TrimSpace(c.LibvirtURI)
	c.StateDir = filepath.Clean(c.StateDir)
	if c.DBFile == "" {
		c.DBFile = filepath.Join(c.StateDir, "controller.db")
	} else {
		c.DBFile = filepath.Clean(c.DBFile)
	}
	if c.CatalogFile == "" {
		c.CatalogFile = filepath.Join(c.StateDir, "catalog.json")
	} else {
		c.CatalogFile = filepath.Clean(c.CatalogFile)
	}
	if c.ImageCacheDir == "" {
		c.ImageCacheDir = filepath.Join(c.StateDir, "images")
	} else {
		c.ImageCacheDir = filepath.Clean(c.ImageCacheDir)
	}
	c.StorageDir = filepath.Clean(c.StorageDir)
	c.DomainPrefix = strings.ToLower(strings.TrimSpace(c.DomainPrefix))
	c.DomainType = strings.ToLower(strings.TrimSpace(c.DomainType))
	c.Arch = strings.ToLower(strings.TrimSpace(c.Arch))
	c.OSID = strings.TrimSpace(c.OSID)
	c.MACPrefix = strings.ToLower(strings.TrimSpace(c.MACPrefix))
	c.NICModel = strings.ToLower(strings.TrimSpace(c.NICModel))
	c.IPRange = strings.ReplaceAll(strings.TrimSpace(c.IPRange), " ", "")
	c.IPCIDR = strings.TrimSpace(c.IPCIDR)
	c.IPGateway = strings.TrimSpace(c.IPGateway)
	c.RunnerBinary = strings.TrimSpace(c.RunnerBinary)
	c.RunnerUser = strings.TrimSpace(c.RunnerUser)
	c.RunnerInstallDir = strings.TrimSpace(c.RunnerInstallDir)
	c.RunnerWorkDir = strings.TrimSpace(c.RunnerWorkDir)
	c.RegistrationToken = strings.TrimSpace(c.RegistrationToken)
	c.GiteaURL = strings.TrimRight(strings.TrimSpace(c.GiteaURL), "/")
	if c.Bridge != "" {
		c.Bridge = strings.TrimSpace(c.Bridge)
	}
	c.IPDNS = compactList(c.IPDNS)
	c.IPExclude = compactList(c.IPExclude)
	c.RunnerLabels = compactList(c.RunnerLabels)
	c.RunnerExtraArgs = compactList(c.RunnerExtraArgs)
	c.SSHAuthorizedKeys = compactList(c.SSHAuthorizedKeys)

	for i, dns := range c.IPDNS {
		c.IPDNS[i] = strings.TrimSpace(dns)
	}
}

// Validate checks cross-variable consistency.  Load calls it automatically;
// callers that override fields from the command line should call it again.
func (c *Config) Validate() error { return c.validate() }

// validate checks cross-variable consistency.
func (c *Config) validate() error {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if c.LibvirtURI == "" {
		bad("GAV_LIBVIRT_URI must not be empty")
	}
	if c.OSID == "" {
		bad("GAV_OS_ID must not be empty")
	}
	if c.StateDir == "" || c.StoragePool == "" || c.StorageDir == "" {
		bad("GAV_STATE_DIR, GAV_STORAGE_POOL and GAV_STORAGE_DIR must not be empty")
	}
	if c.DomainPrefix == "" {
		bad("GAV_DOMAIN_PREFIX must not be empty")
	}
	if c.DomainType != "kvm" && c.DomainType != "qemu" {
		bad("GAV_DOMAIN_TYPE must be kvm or qemu (got %q)", c.DomainType)
	}
	if c.PoolSize < 0 {
		bad("GAV_POOL_SIZE must be zero or positive")
	}
	c.PoolMode = strings.ToLower(strings.TrimSpace(c.PoolMode))
	if c.PoolMode != "on-demand" && c.PoolMode != "pool" {
		bad("GAV_POOL_MODE must be on-demand or pool (got %q)", c.PoolMode)
	}
	if c.MaxVMs < 0 {
		bad("GAV_MAX_VMS must be zero (unlimited) or positive")
	}

	// Network and IP settings are optional global defaults.  Images,
	// profiles, bridges and IP ranges can all be managed from the Web UI, so
	// a fresh install can start with an empty catalog.
	hasIP := c.IPRange != "" || c.IPCIDR != "" || c.IPGateway != ""
	allIP := c.IPRange != "" && c.IPCIDR != "" && c.IPGateway != ""
	if hasIP && !allIP {
		bad("GAV_IP_RANGE, GAV_IP_CIDR and GAV_IP_GATEWAY must be set together")
	}
	if allIP {
		if _, err := ipam.NewAllocator(c.IPRange, c.IPCIDR, c.IPGateway, c.MACPrefix, c.IPExclude); err != nil {
			bad("IP configuration: %v", err)
		}
	}

	if c.WebhookAddr != "" {
		if _, _, err := net.SplitHostPort(c.WebhookAddr); err != nil {
			bad("GAV_WEBHOOK_ADDR must be host:port: %v", err)
		}
	}
	if c.GRPCAddr != "" {
		if _, _, err := net.SplitHostPort(c.GRPCAddr); err != nil {
			bad("GAV_GRPC_ADDR must be host:port: %v", err)
		}
	}
	if c.WebhookPublicURL != "" {
		u, err := url.Parse(c.WebhookPublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			bad("GAV_WEBHOOK_URL must be an absolute http(s) URL")
		}
	}

	if c.RunnerEnabled() {
		if c.GiteaURL == "" {
			bad("GAV_RUNNER_REGISTRATION_TOKEN is set but GAV_GITEA_URL is empty")
		}
		if c.RegistrationToken == "" {
			bad("GAV_GITEA_URL is set but no registration token was provided (GAV_RUNNER_REGISTRATION_TOKEN or GITEA_RUNNER_REGISTRATION_TOKEN)")
		}
		if c.RunnerDownloadURL == "" {
			bad("could not derive a runner download URL; set GAV_RUNNER_DOWNLOAD_URL")
		}
		if c.RunnerBinary == "" || c.RunnerUser == "" || c.RunnerInstallDir == "" {
			bad("GAV_RUNNER_BINARY, GAV_RUNNER_USER and GAV_RUNNER_INSTALL_DIR must not be empty")
		}
		if c.RunnerTimeout <= 0 {
			bad("GAV_RUNNER_TIMEOUT must be positive")
		}
	}
	if c.PoolSize > 0 && c.MaxLifetime <= 0 {
		bad("GAV_MAX_LIFETIME must be positive")
	}
	if c.ReconcileInterval < time.Second {
		bad("GAV_RECONCILE_INTERVAL must be at least 1s")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// RunnerEnabled reports whether each VM should register itself as a Gitea
// Actions runner.
func (c *Config) RunnerEnabled() bool {
	return c.GiteaURL != "" || c.RegistrationToken != ""
}

// JobEnabled reports whether a local job script is configured instead of (or
// in addition to) the Gitea runner.
func (c *Config) JobEnabled() bool {
	return c.JobScriptContent != ""
}

// StaticIPEnabled reports whether the global default uses static addressing.
func (c *Config) StaticIPEnabled() bool { return !c.DHCP }

// DNS returns the resolvers configured for the guest.  When none are set the
// gateway is used, which is what a libvirt NAT network and most bridges with
// a router expect.
func (c *Config) DNS() []string {
	if len(c.IPDNS) > 0 {
		return c.IPDNS
	}
	if c.IPGateway != "" {
		return []string{c.IPGateway}
	}
	return nil
}

// NetworkDescription is a human readable NIC description for logs.
// WebhookURL returns the URL Gitea should call for workflow_job events.
func (c *Config) WebhookURL() string {
	if c.WebhookPublicURL != "" {
		return c.WebhookPublicURL
	}
	if c.WebhookAddr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(c.WebhookAddr)
	if err != nil {
		return ""
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/webhook"
}

func (c *Config) NetworkDescription() string {
	if c.Bridge != "" {
		return "bridge " + c.Bridge
	}
	return "libvirt network " + c.Network
}

// ArchForOSInfo maps the host architecture to the libosinfo spelling.
func (c *Config) ArchForOSInfo() string {
	switch c.Arch {
	case "amd64", "x86_64", "x64":
		return "x86_64"
	case "arm64", "aarch64":
		return "aarch64"
	case "386", "i686":
		return "i686"
	}
	return c.Arch
}

// RunnerDownloadArch maps the guest architecture to the runner release
// architecture suffix.
func (c *Config) RunnerDownloadArch() (string, error) {
	switch c.ArchForOSInfo() {
	case "x86_64":
		return "amd64", nil
	case "aarch64":
		return "arm64", nil
	}
	return "", fmt.Errorf("unsupported architecture %q", c.Arch)
}

// RegistrationTokenEnv is the environment variable the Gitea runner itself
// understands; it is accepted as a fallback for convenience.
const RegistrationTokenEnv = "GITEA_RUNNER_REGISTRATION_TOKEN"

// ---------------------------------------------------------------------------
// environment helpers
// ---------------------------------------------------------------------------

func envString(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	return fallback
}

func envUint(fail func(string, ...any), name string, fallback uint64) uint64 {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	value, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		fail("%s must be an unsigned integer (got %q)", name, raw)
		return fallback
	}
	return value
}

func envInt(fail func(string, ...any), name string, fallback int) int {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		fail("%s must be an integer (got %q)", name, raw)
		return fallback
	}
	return value
}

func envDuration(fail func(string, ...any), name string, fallback time.Duration) time.Duration {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	value, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		fail("%s must be a duration such as 30s or 6h (got %q)", name, raw)
		return fallback
	}
	return value
}

func envBool(fail func(string, ...any), name string, fallback bool) bool {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	fail("%s must be a boolean (got %q)", name, raw)
	return fallback
}

func parseLogLevel(fail func(string, ...any), raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return slog.LevelInfo
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	fail("GAV_LOG_LEVEL must be debug, info, warn or error (got %q)", raw)
	return slog.LevelInfo
}

func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' })
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		out = append(out, strings.TrimSpace(field))
	}
	return out
}

func compactList(in []string) []string {
	out := in[:0]
	for _, value := range in {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func readSSHKeys(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		keys = append(keys, line)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("no public keys found in %s", path)
	}
	return keys, nil
}

func defaultArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	case "386":
		return "386"
	}
	return runtime.GOARCH
}

// DefaultRunnerDownloadURL returns the official gitea-runner asset URL for a
// guest architecture.
func DefaultRunnerDownloadURL(version, arch string) (string, error) {
	return defaultRunnerDownloadURL(version, arch)
}

func defaultRunnerDownloadURL(version, arch string) (string, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return "", errors.New("empty runner version")
	}
	mapped := arch
	switch arch {
	case "amd64", "x86_64", "x64":
		mapped = "amd64"
	case "arm64", "aarch64":
		mapped = "arm64"
	case "386", "i686":
		mapped = "386"
	default:
		return "", fmt.Errorf("unsupported architecture %q", arch)
	}
	return fmt.Sprintf("https://dl.gitea.com/gitea-runner/%s/gitea-runner-%s-linux-%s", version, version, mapped), nil
}
