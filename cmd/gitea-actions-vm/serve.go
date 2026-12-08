package main

import (
	"errors"
	"flag"
	"net/http"
	"os"

	"gitea-actions-vm/internal/api"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/pool"
)

// cmdServe runs the pool controller and the management HTTP API/UI in one
// process.  The API is bound to 127.0.0.1 by default because it can create
// and destroy VMs.
func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	httpAddr := fs.String("http-addr", "", "listen address (overrides GAV_HTTP_ADDR)")
	uiDir := fs.String("ui-dir", "", "directory containing the exported Next.js UI (overrides GAV_UI_DIR)")
	logLevel := fs.String("log-level", "", "override GAV_LOG_LEVEL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, logger, err := loadConfig(logLevel)
	if err != nil {
		return err
	}
	if *httpAddr != "" {
		cfg.HTTPAddr = *httpAddr
	}
	if *uiDir != "" {
		cfg.UIDir = *uiDir
	}
	if cfg.HTTPAddr == "" {
		cfg.HTTPAddr = config.DefaultHTTPAddr
	}
	if cfg.UIDir == "" {
		cfg.UIDir = config.DefaultUIDir
	}

	manager, err := pool.New(cfg, logger)
	if err != nil {
		return err
	}
	defer manager.Close()

	server, err := api.New(api.Options{
		Fleet:         manager,
		Config:        cfg,
		Catalog:       manager.Catalog(),
		Logger:        logger,
		Version:       version,
		Token:         cfg.HTTPToken,
		WebhookSecret: cfg.GiteaWebhookSecret,
		UIDir:         cfg.UIDir,
	})
	if err != nil {
		return err
	}
	if cfg.GiteaWebhookSecret == "" {
		logger.Warn("GAV_GITEA_WEBHOOK_SECRET is empty; the Gitea webhook endpoint accepts unsigned requests (loopback only is recommended)")
	}
	if !api.ListenAddressIsLocal(cfg.HTTPAddr) && cfg.HTTPToken == "" {
		logger.Warn("management API is not bound to loopback and GAV_HTTP_TOKEN is unset; anyone who can reach it can create and destroy VMs",
			"addr", cfg.HTTPAddr)
	}

	ctx, stop := signalContext()
	defer stop()

	serverErr := make(chan error, 1)
	go func() { serverErr <- server.ListenAndServe(ctx, cfg.HTTPAddr) }()
	runErr := make(chan error, 1)
	go func() { runErr <- manager.Run(ctx) }()

	select {
	case err := <-serverErr:
		stop()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case err := <-runErr:
		stop()
		return err
	case <-ctx.Done():
		return nil
	}
}
