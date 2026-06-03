package runner

import (
	"context"
	"strings"
	"testing"
)

// fakeHeadroom is a test double for HeadroomProvider.
type fakeHeadroom struct {
	healthy bool
	baseURL string
}

func (f fakeHeadroom) Healthy() bool   { return f.healthy }
func (f fakeHeadroom) BaseURL() string { return f.baseURL }

func TestHeadroomBaseURL_Gating(t *testing.T) {
	t.Run("nil provider → empty", func(t *testing.T) {
		if got := HeadroomBaseURL(nil); got != "" {
			t.Errorf("HeadroomBaseURL(nil) = %q, want empty", got)
		}
	})
	t.Run("unhealthy → empty (fallback)", func(t *testing.T) {
		p := fakeHeadroom{healthy: false, baseURL: "http://127.0.0.1:8787"}
		if got := HeadroomBaseURL(p); got != "" {
			t.Errorf("HeadroomBaseURL(unhealthy) = %q, want empty", got)
		}
	})
	t.Run("healthy → base url", func(t *testing.T) {
		p := fakeHeadroom{healthy: true, baseURL: "http://127.0.0.1:8787"}
		if got := HeadroomBaseURL(p); got != "http://127.0.0.1:8787" {
			t.Errorf("HeadroomBaseURL(healthy) = %q, want the base url", got)
		}
	})
}

func TestBuildBwrapArgs_HeadroomBaseURL_Injected(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath:    "/home/user/repos/proj--issue1",
		Home:            "/home/user",
		ContextFile:     "/tmp/symphony-context-test.md",
		EventsLogPath:   "/home/user/.config/symphony/logs/x-events.jsonl",
		HeadroomBaseURL: "http://127.0.0.1:8787",
	}
	argStr := strings.Join(buildBwrapArgsForTest(t, cfg), " ")

	want := "--setenv ANTHROPIC_BASE_URL http://127.0.0.1:8787"
	if !strings.Contains(argStr, want) {
		t.Errorf("ANTHROPIC_BASE_URL setenv missing, want %q in args:\n%s", want, argStr)
	}
}

func TestBuildBwrapArgs_HeadroomBaseURL_Empty_NoInject(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath:  "/home/user/repos/proj--issue1",
		Home:          "/home/user",
		ContextFile:   "/tmp/symphony-context-test.md",
		EventsLogPath: "/home/user/.config/symphony/logs/x-events.jsonl",
		// HeadroomBaseURL intentionally empty → identical to a build without
		// headroom: no ANTHROPIC_BASE_URL setenv at all.
	}
	argStr := strings.Join(buildBwrapArgsForTest(t, cfg), " ")

	if strings.Contains(argStr, "ANTHROPIC_BASE_URL") {
		t.Errorf("empty HeadroomBaseURL must not emit ANTHROPIC_BASE_URL, got:\n%s", argStr)
	}
}

// TestBuildWorkSandboxConfig_PropagatesHeadroomBaseURL covers the shared
// builder used by all three call sites (#629): the gated URL the caller resolves
// must round-trip verbatim into WorkSandboxConfig so buildBwrapArgs can emit it.
func TestBuildWorkSandboxConfig_PropagatesHeadroomBaseURL(t *testing.T) {
	cfg := BuildWorkSandboxConfig(WorkSandboxInputs{
		Home:            "/home/user",
		WorktreePath:    "/home/user/repos/proj--issue1",
		HeadroomBaseURL: "http://127.0.0.1:9999",
	})
	if cfg.HeadroomBaseURL != "http://127.0.0.1:9999" {
		t.Errorf("HeadroomBaseURL = %q, want propagated", cfg.HeadroomBaseURL)
	}

	empty := BuildWorkSandboxConfig(WorkSandboxInputs{Home: "/home/user"})
	if empty.HeadroomBaseURL != "" {
		t.Errorf("absent HeadroomBaseURL = %q, want empty", empty.HeadroomBaseURL)
	}
}

func TestWithHeadroomRunFunc(t *testing.T) {
	// capture records the HeadroomBaseURL that reaches the inner RunFunc.
	var captured string
	inner := RunFunc(func(_ context.Context, opts BotRunOptions) (BotRunResult, error) {
		captured = opts.HeadroomBaseURL
		return BotRunResult{}, nil
	})

	t.Run("nil provider does not stamp; opts pass through verbatim", func(t *testing.T) {
		got := WithHeadroomRunFunc(nil, inner)

		// Empty stays empty (no stamping logic runs at all).
		captured = "before"
		_, _ = got(context.Background(), BotRunOptions{})
		if captured != "" {
			t.Errorf("nil provider must not stamp a URL, got %q", captured)
		}

		// A pre-set value passes through untouched (proves inner is invoked
		// directly with the caller's opts).
		captured = ""
		_, _ = got(context.Background(), BotRunOptions{HeadroomBaseURL: "http://preset:1234"})
		if captured != "http://preset:1234" {
			t.Errorf("nil provider must pass opts through verbatim, got %q", captured)
		}
	})

	t.Run("healthy stamps the gated URL", func(t *testing.T) {
		captured = ""
		p := fakeHeadroom{healthy: true, baseURL: "http://127.0.0.1:8787"}
		wrapped := WithHeadroomRunFunc(p, inner)
		_, _ = wrapped(context.Background(), BotRunOptions{})
		if captured != "http://127.0.0.1:8787" {
			t.Errorf("healthy provider must stamp the URL, got %q", captured)
		}
	})

	t.Run("unhealthy leaves it empty (fallback)", func(t *testing.T) {
		captured = "sentinel"
		p := fakeHeadroom{healthy: false, baseURL: "http://127.0.0.1:8787"}
		wrapped := WithHeadroomRunFunc(p, inner)
		_, _ = wrapped(context.Background(), BotRunOptions{})
		if captured != "" {
			t.Errorf("unhealthy provider must leave URL empty, got %q", captured)
		}
	})

	t.Run("preserves a pre-set HeadroomBaseURL", func(t *testing.T) {
		captured = ""
		p := fakeHeadroom{healthy: true, baseURL: "http://127.0.0.1:8787"}
		wrapped := WithHeadroomRunFunc(p, inner)
		_, _ = wrapped(context.Background(), BotRunOptions{HeadroomBaseURL: "http://preset:1234"})
		if captured != "http://preset:1234" {
			t.Errorf("explicit HeadroomBaseURL must win, got %q", captured)
		}
	})
}
