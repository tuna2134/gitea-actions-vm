package main

import (
	"errors"
	"flag"
	"net/http"
	"os"

	"gitea-actions-vm/internal/api"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/control"
)

// cmdServe runs the management API/UI only.  The controller (and the bbolt
// database it owns) is a separate process started with `gitea-actions-vm run`;
// this server is a gRPC client of that controller.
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
	if cfg.GRPCToken == "" {
		logger.Warn("GAV_GRPC_TOKEN is empty; the controller gRPC API should only be reachable on loopback")
	}

	client, err := control.Dial(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	server, err := api.New(api.Options{
		Backend: client,
		Logger:  logger,
		Version: version,
		Token:   cfg.HTTPToken,
		UIDir:   cfg.UIDir,
	})
	if err != nil {
		return err
	}
	if !api.ListenAddressIsLocal(cfg.HTTPAddr) && cfg.HTTPToken == "" {
		logger.Warn("management API is not bound to loopback and GAV_HTTP_TOKEN is unset; anyone who can reach it can create and destroy VMs",
			"addr", cfg.HTTPAddr)
	}

	ctx, stop := signalContext()
	defer stop()

	serverErr := make(chan error, 1)
	go func() { serverErr <- server.ListenAndServe(ctx, cfg.HTTPAddr) }()

	select {
	case err := <-serverErr:
		stop()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		return nil
	}
}
