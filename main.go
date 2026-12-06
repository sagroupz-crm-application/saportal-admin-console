// SA Portal Admin Console: operations control center for the service fleet.
// Manages a dynamic catalog of services (JSON, editable via UI/API): live
// status, systemd start/stop/restart, journal log streaming, and git
// pull → build → restart → health deploys. Linux (systemd) is the primary
// target; on other OSes probes degrade to "unsupported" so the UI still runs.
package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"admin-console/config"
	"admin-console/handler"
	"admin-console/routes"
	"admin-console/services"
)

func main() {
	cfg := config.Load()

	registry, err := services.LoadRegistry(cfg.ServicesFile)
	if err != nil {
		slog.Error("registry load failed", "err", err)
		os.Exit(1)
	}

	h := &handler.Handler{
		Cfg:      cfg,
		Registry: registry,
		Runtime:  services.Runtime{Sudo: os.Getenv("CONSOLE_SUDO")},
		Deployer: services.NewDeployer(),
	}

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           routes.New(h),
		ReadHeaderTimeout: 10 * time.Second,
	}
	slog.Info("admin-console listening", "addr", cfg.Addr(), "env", cfg.Env)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}
