// Package config loads settings from environment variables, so the same
// image runs unchanged in Docker Compose, Kubernetes and on a laptop.
package config

import (
	"fmt"
	"log/slog"
	"os"
)

// Config holds every setting the binaries read at startup.
type Config struct {
	HTTPAddr    string     // HTTP_ADDR, listen address for the game server
	DatabaseURL string     // DATABASE_URL, PostgreSQL connection string
	RedisURL    string     // REDIS_URL, e.g. redis://localhost:6379/0
	LogLevel    slog.Level // LOG_LEVEL: debug, info, warn or error
	AuthSecret  string     // AUTH_SECRET, signs guest tokens; empty means a random one per start
	InstanceID  string     // INSTANCE_ID, defaults to the hostname (the pod name in Kubernetes)
	EnginePath  string     // ENGINE_PATH, the Stockfish program for the engine worker
}

// Load reads the configuration from the process environment.
func Load() (Config, error) {
	return load(os.Getenv)
}

func load(getenv func(string) string) (Config, error) {
	cfg := Config{
		HTTPAddr:    envOr(getenv, "HTTP_ADDR", ":8080"),
		DatabaseURL: envOr(getenv, "DATABASE_URL", "postgres://chess:chess@localhost:5432/chess?sslmode=disable"),
		RedisURL:    envOr(getenv, "REDIS_URL", "redis://localhost:6379/0"),
		AuthSecret:  getenv("AUTH_SECRET"),
		InstanceID:  getenv("INSTANCE_ID"),
		EnginePath:  envOr(getenv, "ENGINE_PATH", "stockfish"),
	}

	if err := cfg.LogLevel.UnmarshalText([]byte(envOr(getenv, "LOG_LEVEL", "info"))); err != nil {
		return Config{}, fmt.Errorf("LOG_LEVEL: %w", err)
	}

	if cfg.InstanceID == "" {
		host, err := os.Hostname()
		if err != nil {
			return Config{}, fmt.Errorf("INSTANCE_ID is not set and the hostname is unavailable: %w", err)
		}
		cfg.InstanceID = host
	}

	return cfg, nil
}

func envOr(getenv func(string) string, key, fallback string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return fallback
}
