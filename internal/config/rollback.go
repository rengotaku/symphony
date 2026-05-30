package config

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// rollbackThreshold is the number of consecutive startup attempts before rolling back.
	rollbackThreshold = 2

	// PendingMarker is the filename of the config-pending marker (created by sub-issue #468).
	PendingMarker = "config.toml.pending"
	// BackupFile is the filename of the previous-generation config backup.
	BackupFile = "config.toml.bk"
	// ConfigFile is the primary config file.
	ConfigFile = "config.toml"
	// AttemptsFile tracks how many consecutive startup attempts have been made with a pending config.
	AttemptsFile = ".config_attempts"
	// LastRollbackFile records the ISO8601 timestamp of the most recent automatic rollback.
	LastRollbackFile = ".config_last_rollback"

	// BootSuccessDelay is how long after the main service starts before declaring boot success.
	BootSuccessDelay = 30 * time.Second
)

// ConfigStatusResponse is the JSON shape returned by GET /api/config/status.
type ConfigStatusResponse struct {
	LastRollbackAt string `json:"last_rollback_at"`
	HasBackup      bool   `json:"has_backup"`
	Pending        bool   `json:"pending"`
}

// CheckPendingAndMaybeRollback inspects the config directory at startup.
//
// No pending marker → no-op.
// Pending + no backup → logs error, returns nil (startup continues as-is; rollback impossible).
// Pending + attempts < threshold → increments counter, returns nil.
// Pending + attempts ≥ threshold → renames .bk → config.toml, deletes markers, records
// last_rollback_at, and calls onRollback when non-nil. Returns nil in all cases so the
// caller's startup sequence continues with whatever config is now on disk.
//
// onRollback is called after file operations succeed. The web process uses it to notify
// the daemon to restart; pass nil from daemon (daemon does not notify web).
func CheckPendingAndMaybeRollback(ctx context.Context, onRollback func(ctx context.Context)) error {
	dir, err := symphonyConfigDir()
	if err != nil {
		return err
	}
	return checkPendingAndMaybeRollback(ctx, dir, onRollback)
}

// MarkBootSuccess removes the pending marker and attempts counter after a successful boot.
// Called 30 seconds after the main service starts so "still alive" implies "started ok".
func MarkBootSuccess() {
	ctx := context.Background()
	dir, err := symphonyConfigDir()
	if err != nil {
		slog.WarnContext(ctx, "rollback: MarkBootSuccess: cannot resolve config dir", "err", err)
		return
	}
	markBootSuccess(ctx, dir)
}

// ReadConfigStatus returns the current rollback status for GET /api/config/status.
func ReadConfigStatus() (ConfigStatusResponse, error) {
	dir, err := symphonyConfigDir()
	if err != nil {
		return ConfigStatusResponse{}, err
	}
	return readConfigStatus(dir)
}

// ─── internal ───────────────────────────────────────────────────────────────

func symphonyConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config dir: %w", err)
	}
	return filepath.Join(home, ".config", "symphony"), nil
}

func checkPendingAndMaybeRollback(ctx context.Context, dir string, onRollback func(ctx context.Context)) error {
	pendingPath := filepath.Join(dir, PendingMarker)
	if _, err := os.Stat(pendingPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat pending marker: %w", err)
	}

	bkPath := filepath.Join(dir, BackupFile)
	if _, err := os.Stat(bkPath); err != nil {
		if os.IsNotExist(err) {
			// Cannot rollback without a backup; log and let startup continue.
			slog.ErrorContext(ctx, "rollback: pending marker exists but backup is missing; cannot rollback; starting with current config",
				"pending", pendingPath, "backup", bkPath)
			return nil
		}
		return fmt.Errorf("stat backup: %w", err)
	}

	attemptsPath := filepath.Join(dir, AttemptsFile)
	attempts, err := readAttempts(attemptsPath)
	if err != nil {
		slog.WarnContext(ctx, "rollback: cannot read attempts counter; treating as 0", "err", err)
		attempts = 0
	}
	attempts++

	if attempts < rollbackThreshold {
		if werr := writeAttempts(attemptsPath, attempts); werr != nil {
			slog.WarnContext(ctx, "rollback: cannot write attempts counter", "err", werr)
		}
		slog.InfoContext(ctx, "rollback: new config on probation",
			"attempts", attempts, "threshold", rollbackThreshold)
		return nil
	}

	slog.WarnContext(ctx, "rollback: boot failure threshold reached; rolling back config",
		"attempts", attempts, "threshold", rollbackThreshold)
	if err := performRollback(ctx, dir); err != nil {
		return fmt.Errorf("rollback: %w", err)
	}
	if onRollback != nil {
		onRollback(ctx)
	}
	return nil
}

func performRollback(ctx context.Context, dir string) error {
	bkPath := filepath.Join(dir, BackupFile)
	cfgPath := filepath.Join(dir, ConfigFile)
	pendingPath := filepath.Join(dir, PendingMarker)
	attemptsPath := filepath.Join(dir, AttemptsFile)
	lastRollbackPath := filepath.Join(dir, LastRollbackFile)

	if err := os.Rename(bkPath, cfgPath); err != nil {
		return fmt.Errorf("rename %s → %s: %w", bkPath, cfgPath, err)
	}
	slog.WarnContext(ctx, "rollback: config restored from backup", "config", cfgPath)

	if err := os.Remove(pendingPath); err != nil && !os.IsNotExist(err) {
		slog.WarnContext(ctx, "rollback: cannot remove pending marker", "path", pendingPath, "err", err)
	}
	if err := os.Remove(attemptsPath); err != nil && !os.IsNotExist(err) {
		slog.WarnContext(ctx, "rollback: cannot remove attempts counter", "path", attemptsPath, "err", err)
	}

	ts := time.Now().UTC().Format(time.RFC3339)
	if err := os.WriteFile(lastRollbackPath, []byte(ts+"\n"), 0o644); err != nil {
		slog.WarnContext(ctx, "rollback: cannot write last_rollback timestamp", "err", err)
	}
	slog.WarnContext(ctx, "rollback: completed", "last_rollback_at", ts)
	return nil
}

func markBootSuccess(ctx context.Context, dir string) {
	pendingPath := filepath.Join(dir, PendingMarker)
	attemptsPath := filepath.Join(dir, AttemptsFile)

	if err := os.Remove(pendingPath); err != nil && !os.IsNotExist(err) {
		slog.WarnContext(ctx, "rollback: MarkBootSuccess: cannot remove pending marker", "err", err)
	}
	if err := os.Remove(attemptsPath); err != nil && !os.IsNotExist(err) {
		slog.WarnContext(ctx, "rollback: MarkBootSuccess: cannot remove attempts counter", "err", err)
	}
	slog.InfoContext(ctx, "rollback: boot confirmed stable; markers cleared")
}

func readConfigStatus(dir string) (ConfigStatusResponse, error) {
	var s ConfigStatusResponse
	_, err := os.Stat(filepath.Join(dir, BackupFile))
	s.HasBackup = err == nil
	_, err = os.Stat(filepath.Join(dir, PendingMarker))
	s.Pending = err == nil
	data, err := os.ReadFile(filepath.Join(dir, LastRollbackFile))
	if err == nil {
		s.LastRollbackAt = strings.TrimSpace(string(data))
	}
	return s, nil
}

func readAttempts(path string) (int, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("parse attempts %q: %w", string(data), err)
	}
	return n, nil
}

func writeAttempts(path string, n int) error {
	return os.WriteFile(path, []byte(strconv.Itoa(n)+"\n"), 0o644)
}
