// Command gitea-actions-vm runs Gitea Actions jobs in throwaway libvirt VMs.
//
// Each VM is created from a cloud image (uploaded to a libvirt storage pool
// and resized as a qcow2 volume), boots with a cloud-init seed that assigns a
// static IP address and attaches it to the configured bridge or libvirt
// network, registers itself as an ephemeral single-job Gitea runner, and
// powers itself off when that job is done.  The controller then deletes the
// VM and its volumes and creates a replacement, keeping a warm pool.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/cloudinit"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/control"
	"gitea-actions-vm/internal/ipam"
	"gitea-actions-vm/internal/osdb"
	"gitea-actions-vm/internal/pool"
	"gitea-actions-vm/internal/seed"
	"gitea-actions-vm/internal/vm"
	"gitea-actions-vm/internal/webhook"
)

// version is overridden with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage(os.Stderr)
		return errors.New("missing command")
	}
	command, rest := args[0], args[1:]
	switch command {
	case "run":
		return cmdRun(rest)
	case "serve":
		return cmdServe(rest)
	case "create":
		return cmdCreate(rest)
	case "list", "ls":
		return cmdList(rest)
	case "destroy", "delete", "rm":
		return cmdDestroy(rest)
	case "render":
		return cmdRender(rest)
	case "doctor":
		return cmdDoctor(rest)
	case "env":
		return cmdEnv(rest)
	case "version", "--version", "-v":
		fmt.Printf("gitea-actions-vm %s\n", version)
		return nil
	case "help", "--help", "-h":
		usage(os.Stdout)
		return nil
	}
	usage(os.Stderr)
	return fmt.Errorf("unknown command %q", command)
}

func usage(w io.Writer) {
	fmt.Fprintf(w, `gitea-actions-vm %s - run Gitea Actions jobs in ephemeral libvirt VMs

Usage:
  gitea-actions-vm <command> [flags] [arguments]

Commands:
  run        Run the pool controller (on-demand by default; GAV_POOL_MODE=pool
             keeps each profile's poolSize VMs warm),
             replace each one after its single job finishes.
  serve      Run the controller together with the management API and the
             statically exported Next.js UI (bind GAV_HTTP_ADDR).
  create     Create one runner VM now and print its address.
  list       List the runner VMs this controller manages.
  destroy    Destroy one VM (or --all) and delete its storage volumes.
  render     Print the generated domain XML and cloud-init seed without
             touching libvirt (useful for review and debugging).
  doctor     Check libvirt, storage, osinfo-db and network configuration.
  env        Print the effective configuration (secrets redacted).
  version    Print the version.

Everything is configured through environment variables; see README.md.
The most important ones:

  GAV_BRIDGE / GAV_NETWORK     where runner VMs are attached
  GAV_IP_CIDR                  subnet of the runner VMs
  GAV_IP_RANGE                 addresses handed out to VMs
  GAV_IP_GATEWAY, GAV_IP_DNS   default route and resolvers
  GAV_DHCP                     use DHCP instead of the static IP range
  GAV_BASE_IMAGE               (optional) initial catalog seed image
  GAV_POOL_SIZE                (optional) initial default profile size
  GAV_MAX_VMS                  global VM limit (UI can change it)
  GAV_GITEA_URL                Gitea URL (fallback; the UI can set it)
  GAV_RUNNER_REGISTRATION_TOKEN  Gitea runner token (fallback; the UI can set it)
  GAV_RUNNER_LABELS            (optional) initial profile labels; the UI manages profiles
  GAV_WEBHOOK_ADDR             controller webhook listen address (default 127.0.0.1:8081)
  GAV_WEBHOOK_URL              public webhook URL shown to Gitea (optional)
  GAV_HTTP_ADDR                serve: listen address (default 127.0.0.1:8080)
  GAV_UI_DIR                   serve: directory of the exported Next.js UI
                               (default ui/out)
  GAV_HTTP_TOKEN               serve: optional bearer token for /api/v1/*

Examples:
  GAV_BRIDGE=br0 GAV_IP_CIDR=10.20.0.0/24 \
  GAV_IP_RANGE=10.20.0.100-10.20.0.199 GAV_IP_GATEWAY=10.20.0.1 \
  GAV_BASE_IMAGE=/var/lib/libvirt/images/noble-server-cloudimg-amd64.img \
  GAV_GITEA_URL=https://gitea.example.com \
  GAV_RUNNER_REGISTRATION_TOKEN=... GAV_RUNNER_LABELS=ubuntu-24.04:host \
  gitea-actions-vm run
`, version)
}

func newLogger(level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

func loadConfig(levelOverride *string) (*config.Config, *slog.Logger, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	if levelOverride != nil && strings.TrimSpace(*levelOverride) != "" {
		switch strings.ToLower(strings.TrimSpace(*levelOverride)) {
		case "debug":
			cfg.LogLevel = slog.LevelDebug
		case "info":
			cfg.LogLevel = slog.LevelInfo
		case "warn":
			cfg.LogLevel = slog.LevelWarn
		case "error":
			cfg.LogLevel = slog.LevelError
		default:
			return nil, nil, fmt.Errorf("invalid --log-level %q", *levelOverride)
		}
	}
	return cfg, newLogger(cfg.LogLevel), nil
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	once := fs.Bool("once", false, "reconcile once and exit (leaves VMs running)")
	logLevel := fs.String("log-level", "", "override GAV_LOG_LEVEL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, logger, err := loadConfig(logLevel)
	if err != nil {
		return err
	}
	manager, err := pool.New(cfg, logger)
	if err != nil {
		return err
	}
	defer manager.Close()

	if len(manager.Catalog().Snapshot().Profiles) == 0 {
		logger.Warn("no profiles are configured; add an image and label profile with `gitea-actions-vm serve`")
	}
	if !manager.GiteaConfigured() && !cfg.JobEnabled() {
		logger.Warn("Gitea is not configured; set the URL and registration token in the Web UI (or GAV_GITEA_URL / GAV_RUNNER_REGISTRATION_TOKEN)")
	}

	ctx, stop := signalContext()
	defer stop()

	if *once {
		if err := manager.Prepare(); err != nil {
			return err
		}
		return manager.Reconcile(ctx)
	}

	runErr := make(chan error, 1)
	go func() { runErr <- manager.Run(ctx) }()
	webhookErr := startWebhook(ctx, cfg, manager, logger)
	grpcErr := make(chan error, 1)
	go func() {
		grpcErr <- control.NewServer(manager, cfg, version, logger).ListenAndServe(ctx)
	}()

	select {
	case err := <-runErr:
		return err
	case err := <-webhookErr:
		stop()
		return err
	case err := <-grpcErr:
		stop()
		return err
	case <-ctx.Done():
		return nil
	}
}

// startWebhook runs the Gitea workflow_job listener owned by the controller.
// It returns a nil channel when the listener is disabled.
func startWebhook(ctx context.Context, cfg *config.Config, manager *pool.Manager, logger *slog.Logger) <-chan error {
	if cfg == nil || cfg.WebhookAddr == "" {
		logger.Warn("webhook listener disabled (GAV_WEBHOOK_ADDR is empty); Gitea jobs will stay queued")
		return nil
	}
	if manager.Gitea().WebhookSecret == "" {
		logger.Warn("webhook secret is not configured; set it in the Web UI or GAV_GITEA_WEBHOOK_SECRET (the listener returns 503 until then)")
	}
	listener := webhook.New(manager, cfg, logger)
	errCh := make(chan error, 1)
	go func() { errCh <- listener.ListenAndServe(ctx) }()
	return errCh
}

func cmdCreate(args []string) error {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	wait := fs.Bool("wait", false, "wait until SSH on port 22 accepts connections")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long --wait waits for SSH")
	profileName := fs.String("profile", "", "catalog profile to use (default: first profile)")
	logLevel := fs.String("log-level", "", "override GAV_LOG_LEVEL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, _, err := loadConfig(logLevel)
	if err != nil {
		return err
	}
	client, err := control.Dial(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, stop := signalContext()
	defer stop()

	_, inst, err := client.CreateInstance(ctx, *profileName)
	if err != nil {
		return err
	}

	fmt.Printf("name:     %s\n", inst.Name)
	fmt.Printf("profile:  %s\n", inst.Profile)
	if len(inst.Labels) > 0 {
		fmt.Printf("labels:   %s\n", strings.Join(inst.Labels, ","))
	}
	fmt.Printf("resources: %d vCPU / %d MiB / %d GiB\n", inst.VCPUs, inst.MemoryMB, inst.DiskGB)
	if inst.DHCP {
		fmt.Printf("ip:       DHCP\n")
	} else {
		fmt.Printf("ip:       %s\n", inst.IP)
	}
	fmt.Printf("mac:      %s\n", inst.MAC)
	if inst.Gateway != "" {
		fmt.Printf("gateway:  %s\n", inst.Gateway)
	}
	fmt.Printf("os:       %s\n", inst.OSID)
	fmt.Printf("rootvol:  %s/%s\n", inst.StoragePool, inst.RootVolume)
	fmt.Printf("seedvol:  %s/%s\n", inst.StoragePool, inst.SeedVolume)
	if inst.DHCP {
		fmt.Printf("ssh:      address assigned by DHCP (unknown to the controller)\n")
	} else {
		fmt.Printf("ssh:      ssh %s@%s\n", cfg.RunnerUser, inst.IP)
	}
	fmt.Printf("console:  virsh console %s   (exit with Ctrl-]\n", inst.Name)

	if *wait {
		if inst.DHCP {
			return errors.New("--wait is not supported for DHCP VMs (the controller does not know the lease address)")
		}
		address := net.JoinHostPort(inst.IP, "22")
		if err := waitForTCP(ctx, address, *timeout); err != nil {
			return fmt.Errorf("waiting for %s: %w", address, err)
		}
		fmt.Printf("ssh is ready at %s\n", address)
	}
	return nil
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "emit JSON")
	logLevel := fs.String("log-level", "", "override GAV_LOG_LEVEL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, _, err := loadConfig(logLevel)
	if err != nil {
		return err
	}
	client, err := control.Dial(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, stop := signalContext()
	defer stop()
	snap, err := client.Snapshot(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(snap.Instances)
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tPROFILE\tSTATE\tIP\tMAC\tOS\tRUNNER\tAGE")
	for _, inst := range snap.Instances {
		ip := inst.IP
		if inst.DHCP {
			ip = "DHCP"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\n",
			inst.Name, inst.Profile, inst.State, ip, inst.MAC, inst.OSID, inst.Runner, formatSeconds(inst.AgeSeconds))
	}
	if len(snap.Instances) == 0 {
		fmt.Fprintln(tw, "(no runner VMs)")
	}
	return tw.Flush()
}

func formatSeconds(seconds int64) string {
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm %ds", minutes, seconds%60)
	}
	return fmt.Sprintf("%dh %dm", minutes/60, minutes%60)
}

func cmdDestroy(args []string) error {
	fs := flag.NewFlagSet("destroy", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	all := fs.Bool("all", false, "destroy every managed VM")
	logLevel := fs.String("log-level", "", "override GAV_LOG_LEVEL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, _, err := loadConfig(logLevel)
	if err != nil {
		return err
	}
	client, err := control.Dial(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, stop := signalContext()
	defer stop()

	if *all {
		snap, err := client.Snapshot(ctx)
		if err != nil {
			return err
		}
		for _, inst := range snap.Instances {
			if _, err := client.DestroyInstance(ctx, inst.Name); err != nil {
				return err
			}
		}
		fmt.Println("destroyed all managed runner VMs")
		return nil
	}

	name := fs.Arg(0)
	if name == "" {
		return errors.New("usage: gitea-actions-vm destroy <name> | destroy --all")
	}
	if _, err := client.DestroyInstance(ctx, name); err != nil {
		return err
	}
	fmt.Printf("destroyed %s\n", name)
	return nil
}

func cmdRender(args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	showSecrets := fs.Bool("show-secrets", false, "do not redact the runner registration token")
	only := fs.String("only", "all", "domain|seed|all")
	profileName := fs.String("profile", "", "catalog profile to render (default: first profile)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch *only {
	case "all", "domain", "seed":
	default:
		return fmt.Errorf("invalid --only %q (want all, domain or seed)", *only)
	}

	cfg, _, err := loadConfig(nil)
	if err != nil {
		return err
	}
	db, dbPath, err := osdb.Load(cfg.OSInfoDB)
	if err != nil {
		return err
	}
	client, err := control.Dial(cfg)
	if err != nil {
		return fmt.Errorf("render needs a running controller: %w", err)
	}
	defer client.Close()
	ctx, stop := signalContext()
	defer stop()
	snap, err := client.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("render needs a running controller: %w", err)
	}
	var (
		profile catalog.Profile
		image   catalog.Image
		found   bool
	)
	for _, candidate := range snap.Profiles {
		if *profileName == "" || candidate.Name == *profileName {
			profile = candidate
			found = true
			break
		}
	}
	if !found {
		if *profileName != "" {
			return fmt.Errorf("profile %q not found in the controller catalog", *profileName)
		}
		return errors.New("no profiles are configured")
	}
	found = false
	for _, candidate := range snap.Images {
		if candidate.ID == profile.ImageID {
			image = candidate
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("profile %q references unknown image %q", profile.Name, profile.ImageID)
	}
	memoryMB := profile.MemoryMB
	if memoryMB == 0 {
		memoryMB = cfg.MemoryMB
	}
	vcpus := profile.VCPUs
	if vcpus == 0 {
		vcpus = cfg.VCPUs
	}
	diskGB := profile.DiskGB
	if diskGB == 0 {
		diskGB = cfg.DiskGB
	}
	net, err := pool.ResolveNetwork(cfg, profile)
	if err != nil {
		return err
	}
	const name = "gav-render"
	var (
		ip      netip.Addr
		mac     string
		address string
	)
	if net.DHCP {
		mac, err = ipam.MACFromSeed(cfg.MACPrefix, name)
		if err != nil {
			return err
		}
	} else {
		alloc, err := net.Allocator(cfg.MACPrefix)
		if err != nil {
			return err
		}
		ip, err = alloc.Allocate(nil)
		if err != nil {
			return err
		}
		mac, err = alloc.MAC(ip)
		if err != nil {
			return err
		}
		address = alloc.AddressCIDR(ip)
	}
	spec := vm.Spec{
		Name:        name,
		UUID:        "00000000-0000-4000-8000-000000000000",
		OSID:        image.OSID,
		Arch:        image.Arch,
		DomainType:  cfg.DomainType,
		Bridge:      net.Bridge,
		Network:     net.Network,
		NICModel:    cfg.NICModel,
		MAC:         mac,
		MTU:         cfg.MTU,
		MemoryBytes: memoryMB << 20,
		VCPUs:       vcpus,
		DiskBytes:   diskGB << 30,
		StoragePool: cfg.StoragePool,
		RootVolume:  name + "-root.qcow2",
		SeedVolume:  name + "-seed.iso",
		RootPath:    "/var/lib/libvirt/images/" + name + "-root.qcow2",
		SeedPath:    "/var/lib/libvirt/images/" + name + "-seed.iso",
	}
	built, err := vm.Build(db, spec)
	if err != nil {
		return err
	}

	if *only == "all" || *only == "domain" {
		fmt.Printf("# osinfo database: %s\n", dbPath)
		ipLabel := "dhcp"
		if ip.IsValid() {
			ipLabel = ip.String()
		}
		fmt.Printf("# ip: %s  mac: %s  network: %s\n", ipLabel, mac, net.Connection())
		fmt.Println("=== domain.xml ===")
		fmt.Print(built.XML)
	}

	if *only == "seed" || *only == "all" {
		var runner *cloudinit.Runner
		if cfg.GiteaURL != "" && cfg.RegistrationToken != "" && !cfg.JobEnabled() && len(profile.Labels) > 0 {
			runner = pool.RunnerFromConfig(cfg, image.Arch)
			runner.Labels = append([]string{}, profile.Labels...)
		}
		if runner != nil && !*showSecrets {
			runner.RegistrationToken = "REDACTED-TOKEN"
		}
		packages := image.Packages
		if packages == nil {
			packages = cfg.CloudInitPackages
		}
		opts := &cloudinit.Options{
			Hostname:      name,
			InstanceID:    "gav-" + spec.UUID,
			SSHKeys:       cfg.SSHAuthorizedKeys,
			MAC:           mac,
			DHCP:          net.DHCP,
			Address:       address,
			Gateway:       net.Gateway,
			DNS:           net.DNS,
			MTU:           cfg.MTU,
			RunnerSudo:    cfg.RunnerSudo,
			DebugHold:     cfg.DebugHold,
			Packages:      packages,
			PackageUpdate: cfg.CloudInitPackageUpdate,
		}
		if cfg.JobEnabled() {
			opts.JobScript = cfg.JobScriptContent
		} else if runner != nil {
			opts.Runner = runner
		}
		files, err := opts.Files()
		if err != nil {
			return err
		}
		for _, key := range []string{"meta-data", "network-config", "user-data"} {
			fmt.Printf("=== %s ===\n", key)
			data := files[key]
			if !*showSecrets {
				data = redact(data, cfg.RegistrationToken)
			}
			os.Stdout.Write(data)
			if len(data) == 0 || data[len(data)-1] != '\n' {
				fmt.Println()
			}
		}
	}
	return nil
}

func cmdEnv(args []string) error {
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	token := cfg.RegistrationToken
	if token != "" {
		token = redactString(token)
	}
	webhookSecret := cfg.GiteaWebhookSecret
	if webhookSecret != "" {
		webhookSecret = redactString(webhookSecret)
	}
	fmt.Printf(`GAV_LIBVIRT_URI=%s
GAV_STATE_DIR=%s
GAV_DB_FILE=%s
GAV_CATALOG_FILE=%s
GAV_IMAGE_CACHE_DIR=%s
GAV_STORAGE_POOL=%s
GAV_STORAGE_DIR=%s
GAV_OS_ID=%s
GAV_BASE_IMAGE=%s
GAV_ARCH=%s
GAV_BRIDGE=%s
GAV_NETWORK=%s
GAV_DHCP=%t
GAV_IP_CIDR=%s
GAV_IP_RANGE=%s
GAV_IP_GATEWAY=%s
GAV_IP_DNS=%s
GAV_MAC_PREFIX=%s
GAV_POOL_MODE=%s
GAV_MAX_VMS=%d
GAV_POOL_SIZE=%d
GAV_RECONCILE_INTERVAL=%s
GAV_MAX_LIFETIME=%s
GAV_RUNNER_LABELS=%s
GAV_WEBHOOK_ADDR=%s
GAV_WEBHOOK_URL=%s
GAV_GRPC_ADDR=%s
GAV_GRPC_TOKEN=%s
GAV_GITEA_URL=%s
GAV_RUNNER_REGISTRATION_TOKEN=%s
GAV_GITEA_WEBHOOK_SECRET=%s
`,
		cfg.LibvirtURI, cfg.StateDir, cfg.DBFile, cfg.CatalogFile, cfg.ImageCacheDir, cfg.StoragePool, cfg.StorageDir,
		cfg.OSID, cfg.BaseImage, cfg.Arch,
		cfg.Bridge, cfg.Network, cfg.DHCP, cfg.IPCIDR, cfg.IPRange, cfg.IPGateway,
		strings.Join(cfg.DNS(), ","), cfg.MACPrefix,
		cfg.PoolMode, cfg.MaxVMs, cfg.PoolSize, cfg.ReconcileInterval, cfg.MaxLifetime,
		strings.Join(cfg.RunnerLabels, ","), cfg.WebhookAddr, cfg.WebhookPublicURL, cfg.GRPCAddr, redactString(cfg.GRPCToken), cfg.GiteaURL, token, webhookSecret,
	)
	return nil
}

// waitForTCP polls addr until a TCP connection succeeds or timeout expires.
func waitForTCP(ctx context.Context, addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		dialer := net.Dialer{Timeout: 3 * time.Second}
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			conn.Close()
			return nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s: %w", timeout, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func redact(data []byte, secret string) []byte {
	if strings.TrimSpace(secret) == "" {
		return data
	}
	return []byte(strings.ReplaceAll(string(data), secret, redactString(secret)))
}

func redactString(secret string) string {
	if len(secret) <= 8 {
		return "REDACTED"
	}
	return secret[:4] + "..." + secret[len(secret)-4:]
}

// sampleSeed builds a seed with dummy files; used by doctor.
func sampleSeed() (int, error) {
	files := map[string][]byte{
		"meta-data":      []byte("instance-id: gav-doctor\nlocal-hostname: gav-doctor\n"),
		"user-data":      []byte("#cloud-config\nhostname: gav-doctor\n"),
		"network-config": []byte("version: 2\n"),
	}
	iso, err := seed.Build(files)
	if err != nil {
		return 0, err
	}
	return len(iso), nil
}
