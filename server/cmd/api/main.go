// Command api starts the Green Agent Cloud control plane: a Gin HTTP server
// backed by PostgreSQL, speaking gRPC to the Python Agent Runtime.
package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"

	"github.com/5120212727/green-agent-cloud/server/internal/api"
	"github.com/5120212727/green-agent-cloud/server/internal/config"
	"github.com/5120212727/green-agent-cloud/server/internal/db"
	runtimeclient "github.com/5120212727/green-agent-cloud/server/internal/runtime"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg := config.Load()

	gdb, err := db.Open(cfg.DatabaseURL)
	if err != nil {
		log.Error("database", "error", err)
		os.Exit(1)
	}
	log.Info("database connected")

	rt, err := runtimeclient.NewClient(context.Background(), cfg.RuntimeAddr)
	if err != nil {
		log.Error("runtime client", "error", err)
		os.Exit(1)
	}
	defer rt.Close()
	log.Info("runtime client ready", "addr", cfg.RuntimeAddr)

	router := gin.Default()
	root, err := filepath.Abs(cfg.WorkspaceRoot)
	if err != nil {
		log.Error("workspace root", "error", err)
		os.Exit(1)
	}
	api.New(gdb, rt, log, root).Register(router)

	log.Info("http listening", "addr", cfg.HTTPAddr)
	if err := router.Run(cfg.HTTPAddr); err != nil {
		log.Error("http server", "error", err)
		os.Exit(1)
	}
}
