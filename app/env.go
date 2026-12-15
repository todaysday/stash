package main

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/umputun/stash/app/envfile"
	"github.com/umputun/stash/app/server"
	"github.com/umputun/stash/app/store"
)

func runEnvServer(ctx context.Context) error {
	m, err := envfile.LoadManifest(opts.EnvManifest)
	if err != nil {
		return err
	}
	workspace, err := envfile.NewWorkspace(m, opts.EnvState)
	if err != nil {
		return err
	}
	if opts.EnvInit {
		return workspace.Init()
	}
	if opts.Auth.File == "" || opts.Git.Enabled || opts.Cache.Enabled || opts.Secrets.Key != "" ||
		opts.Audit.Enabled || !strings.HasPrefix(opts.DB, "/") {
		return errors.New("ENV mode requires an auth file and local SQLite; disable KV extensions")
	}
	if _, err := workspace.Applied(); err != nil {
		return errors.New("ENV baseline is unavailable; use --env-init during installation")
	}
	address := opts.Server.Address
	if address == ":8080" {
		address = "127.0.0.1:8080"
	}
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return errors.New("ENV mode requires a loopback listen address")
	}
	baseURL, err := validateBaseURL(opts.Server.BaseURL)
	if err != nil {
		return err
	}
	sessions, err := store.New(opts.DB)
	if err != nil {
		return errors.New("cannot open ENV session database")
	}
	defer sessions.Close()
	auth, err := initAuthService(ctx, sessions)
	if err != nil {
		return errors.New("cannot initialize ENV authentication")
	}
	srv, err := server.New(server.Deps{Auth: auth, Env: workspace}, server.Config{
		Address: address, BaseURL: baseURL, Version: revision,
		ReadTimeout: opts.Server.ReadTimeout, IdleTimeout: opts.Server.IdleTimeout,
		WriteTimeout: 120 * time.Second, ShutdownTimeout: 100 * time.Second,
		TrustedProxies: opts.Server.TrustedProxies, BodySizeLimit: opts.Limits.BodySize,
		RequestsPerSec: opts.Limits.RequestsPerSec, MaxConcurrent: opts.Limits.MaxConcurrent,
		LoginConcurrency: opts.Limits.LoginConcurrency,
	})
	if err != nil {
		return err
	}
	return srv.Run(ctx)
}
