package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/api"
	"github.com/5120212727/green-agent-cloud/server/internal/config"
	"github.com/5120212727/green-agent-cloud/server/internal/db"
	"github.com/5120212727/green-agent-cloud/server/internal/queue"
	runtimeclient "github.com/5120212727/green-agent-cloud/server/internal/runtime"
	"github.com/google/uuid"
)

func main() {
	cfg := config.Load()
	store, err := db.Open(cfg.DatabaseURL)
	if err != nil {
		slog.Error("database unavailable", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rt, err := runtimeclient.NewClient(ctx, cfg.RuntimeAddr)
	if err != nil {
		slog.Error("runtime unavailable", "error", err)
		os.Exit(1)
	}
	defer rt.Close()
	worker := uuid.NewString()
	svc := api.New(store, rt, slog.Default(), cfg.WorkspaceRoot)
	slog.Info("worker starting", "id", worker)
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for ctx.Err() == nil {
			if err := svc.RecoverExpired(ctx); err != nil {
				slog.Error("lease recovery", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	for ctx.Err() == nil {
		err := queue.Serve(ctx, cfg.RabbitURL, store, func(ctx context.Context, id uuid.UUID) error { return svc.ProcessRun(ctx, id, worker) })
		if ctx.Err() != nil {
			return
		}
		slog.Error("queue disconnected; reconnecting", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
