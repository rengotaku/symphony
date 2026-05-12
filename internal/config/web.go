package config

import (
	"context"
	"time"

	"github.com/sethvargo/go-envconfig"
)

// WebConfig holds runtime configuration for the `symphony web` subcommand.
//
// Loaded separately from the main Config because the web UI runs without
// GitHub credentials and must not fail when GH_CLASSIC_TOKEN /
// SYMPHONY_SANDBOX_PAT are unset.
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
func LoadWeb(ctx context.Context) (*WebConfig, error) {
	var cfg WebConfig
	if err := envconfig.Process(ctx, &cfg); err != nil {
		return nil, err
	}

	tf, ok := loadTomlFile()
	if !ok {
		return &cfg, nil
	}

	applyTomlString("SYMPHONY_WEB_ADDR", tf.Web.Addr, &cfg.Addr)
	applyTomlDuration("SYMPHONY_WEB_SHUTDOWN_TIMEOUT", tf.Web.ShutdownTimeout, &cfg.ShutdownTimeout)
	applyTomlDuration("SYMPHONY_WEB_READ_TIMEOUT", tf.Web.ReadTimeout, &cfg.ReadTimeout)
	applyTomlDuration("SYMPHONY_WEB_WRITE_TIMEOUT", tf.Web.WriteTimeout, &cfg.WriteTimeout)
	applyTomlDuration("SYMPHONY_WEB_IDLE_TIMEOUT", tf.Web.IdleTimeout, &cfg.IdleTimeout)

	return &cfg, nil
}
