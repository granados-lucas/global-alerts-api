// Comando api: serve a API HTTP do Global Alerts.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/api"
	"github.com/granados-lucas/global-alerts-api/internal/combination"
	"github.com/granados-lucas/global-alerts-api/internal/config"
	"github.com/granados-lucas/global-alerts-api/internal/db"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/granados-lucas/global-alerts-api/internal/remediation"
)

func main() {
	cfg, err := config.FromEnv()
	if err != nil {
		slog.Error("configuração inválida", "err", err.Error())
		os.Exit(2)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level(cfg.LogLevel)}))
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("banco", "err", err.Error())
		os.Exit(1)
	}
	defer pool.Close()

	a := api.New(pool, cfg, log)
	exec := outbound.NewExecutor(cfg.AllowedHosts, os.Getenv)
	rem := remediation.Runner{Pool: pool, Exec: exec, Log: log}
	autos := combination.Runner{Pool: pool, Exec: exec, Log: log}
	a.RunAutomations = autos.Run
	// Depois de cada transição aplicada: remediações do alerta e reavaliação das combinações que o contêm.
	a.OnIngested = func(ctx context.Context, res ingest.Result) {
		if res.Outcome != ingest.Applied {
			return
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); rem.OnIngested(ctx, res) }()
		go func() {
			defer wg.Done()
			// Uma falha aqui não derruba nada: o avaliador periódico recupera.
			out, err := combination.Evaluate(ctx, pool, combination.Options{AlertID: &res.AlertID})
			if err != nil {
				log.Error("Combination evaluation failed", "alertId", res.AlertID, "err", err.Error())
				return
			}
			autos.Run(ctx, out.Pending)
		}()
		wg.Wait()
	}
	srv := &http.Server{Addr: cfg.Addr, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("api no ar", "addr", cfg.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("servidor", "err", err.Error())
		os.Exit(1)
	}
}

func level(name string) slog.Level {
	switch name {
	case "debug", "trace":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error", "fatal":
		return slog.LevelError
	}
	return slog.LevelInfo
}
