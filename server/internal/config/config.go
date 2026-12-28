// Package config loads the API server configuration from environment
// variables, with sane defaults for local development.
package config

import (
	"os"
)

// Config holds every knob the API server needs to start.
type Config struct {
	RabbitURL     string
	WorkspaceRoot string
	// HTTPAddr is the listen address for the Gin HTTP server.
	HTTPAddr string

	// DatabaseURL is the PostgreSQL connection string (postgres://...).
	DatabaseURL string

	// RuntimeAddr is the gRPC address of the Python Agent Runtime
	// (host:port), e.g. "localhost:50051".
	RuntimeAddr string
}

// Load reads configuration from the environment, applying defaults for
// values that are not set.
func Load() Config {
	return Config{
		RabbitURL:     getenv("RABBITMQ_URL", "amqp://guest:guest@localhost:5672/"),
		WorkspaceRoot: getenv("WORKSPACE_ROOT", "./workspaces"),
		HTTPAddr:      getenv("HTTP_ADDR", "127.0.0.1:8080"),
		DatabaseURL:   getenv("DATABASE_URL", "postgres://green:green@localhost:5432/green_agent?sslmode=disable"),
		RuntimeAddr:   getenv("RUNTIME_ADDR", "localhost:50051"),
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
