package config

import (
	"context"
	"os"
	"time"
)

// WebConfig holds runtime configuration for the `symphony web` subcommand.
//
// Loaded separately from the main Config because the web UI runs without
// GitHub credentials and must not fail when GH_CLASSIC_TOKEN is unset.
//
// Override via SYMPHONY_WEB_* env vars or the [web] section of
// ~/.config/symphony/config.toml.
type WebConfig struct {
	// Addr is the bind address (host:port). Default 127.0.0.1:7117 is a
	// localhost-only placeholder; #43 will replace this with a deterministic
	// allocation scheme.
	Addr string `env:"SYMPHONY_WEB_ADDR,default=127.0.0.1:7117"`
	// ShutdownTimeout caps how long graceful shutdown waits for in-flight
	// requests to drain before forcing exit.
	ShutdownTimeout time.Duration `env:"SYMPHONY_WEB_SHUTDOWN_TIMEOUT,default=10s"`
	// ReadTimeout / WriteTimeout / IdleTimeout protect the server from
	// slow-loris-style clients and idle connection pile-up. Defaults match
	// rengotaku/my-boilerplate go-react-spa.
	ReadTimeout  time.Duration `env:"SYMPHONY_WEB_READ_TIMEOUT,default=10s"`
	WriteTimeout time.Duration `env:"SYMPHONY_WEB_WRITE_TIMEOUT,default=10s"`
	IdleTimeout  time.Duration `env:"SYMPHONY_WEB_IDLE_TIMEOUT,default=60s"`
}

// LoadWeb reads web subcommand configuration from env vars (with TOML defaults
// from ~/.config/symphony/config.toml [web]).
//
// Distinct from Load to keep the web subcommand free of GitHub credential
// requirements — `symphony web` is meant to run locally with no secrets.
func LoadWeb(_ context.Context) (*WebConfig, error) {
	cfg := &WebConfig{
		Addr:            "127.0.0.1:7117",
		ShutdownTimeout: 10 * time.Second,
		ReadTimeout:     10 * time.Second,
		WriteTimeout:    10 * time.Second,
		IdleTimeout:     60 * time.Second,
	}

	// Env vars override defaults.
	if v := os.Getenv("SYMPHONY_WEB_ADDR"); v != "" {
		cfg.Addr = v
	}
	if v := os.Getenv("SYMPHONY_WEB_SHUTDOWN_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.ShutdownTimeout = d
		}
	}
	if v := os.Getenv("SYMPHONY_WEB_READ_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.ReadTimeout = d
		}
	}
	if v := os.Getenv("SYMPHONY_WEB_WRITE_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.WriteTimeout = d
		}
	}
	if v := os.Getenv("SYMPHONY_WEB_IDLE_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.IdleTimeout = d
		}
	}

	// TOML overrides defaults but not env vars.
	if tomlMap, ok := loadTomlMap(); ok {
		if webSection, ok := tomlMap["web"].(map[string]any); ok {
			if v, ok := webSection["addr"].(string); ok && v != "" && os.Getenv("SYMPHONY_WEB_ADDR") == "" {
				cfg.Addr = v
			}
			applyWebDuration(webSection, "shutdown_timeout", "SYMPHONY_WEB_SHUTDOWN_TIMEOUT", &cfg.ShutdownTimeout)
			applyWebDuration(webSection, "read_timeout", "SYMPHONY_WEB_READ_TIMEOUT", &cfg.ReadTimeout)
			applyWebDuration(webSection, "write_timeout", "SYMPHONY_WEB_WRITE_TIMEOUT", &cfg.WriteTimeout)
			applyWebDuration(webSection, "idle_timeout", "SYMPHONY_WEB_IDLE_TIMEOUT", &cfg.IdleTimeout)
		}
	}

	return cfg, nil
}

func applyWebDuration(section map[string]any, key, envVar string, target *time.Duration) {
	if os.Getenv(envVar) != "" {
		return
	}
	v, ok := section[key].(string)
	if !ok || v == "" {
		return
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return
	}
	*target = d
}
