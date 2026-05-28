// Package bot implements GitHub App authentication for the symphony bot
// feature: building an *http.Client whose installation token is generated from
// a JWT and auto-refreshed on expiry.
package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"

	"symphony/internal/config"
)

// ErrIncomplete is returned when the GitHub App config is missing required
// fields. Callers can check this with errors.Is to decide whether to disable
// the bot feature gracefully.
var ErrIncomplete = errors.New("github app config incomplete")

// NewClient builds an *http.Client that authenticates as the GitHub App
// installation described by cfg. The underlying transport (ghinstallation)
// generates a JWT from the PEM at cfg.PrivateKeyPath, exchanges it for an
// installation token, and refreshes the token automatically before its
// 1-hour TTL expires.
//
// All three cfg fields are required. Returns ErrIncomplete (wrapped) when any
// of them is missing so the caller can disable the bot feature without
// confusing low-level parse errors.
func NewClient(cfg config.GithubAppConfig) (*http.Client, error) {
	if cfg.AppID == 0 || cfg.InstallationID == 0 || cfg.PrivateKeyPath == "" {
		return nil, fmt.Errorf("%w: app_id=%d installation_id=%d private_key_path=%q",
			ErrIncomplete, cfg.AppID, cfg.InstallationID, cfg.PrivateKeyPath)
	}

	keyPath, err := expandHome(cfg.PrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("expand private key path: %w", err)
	}

	tr, err := ghinstallation.NewKeyFromFile(http.DefaultTransport, cfg.AppID, cfg.InstallationID, keyPath)
	if err != nil {
		return nil, fmt.Errorf("github app transport: %w", err)
	}

	return &http.Client{
		Transport: tr,
		Timeout:   30 * time.Second,
	}, nil
}

// InstallationTokenSource mints a GitHub App installation token on demand.
// The returned string is the same short-lived (~1h) token the bot's host-side
// http.Client uses; injecting it into the sandbox lets the coding flow and
// bot dispatcher drive `git push` / `gh issue edit` / `gh pr edit` as the
// App's bot identity (#59 / #76) without keeping a long-lived write-capable
// PAT around.
//
// InstallationToken returns whatever the cached transport currently has.
// InstallationTokenWithMinTTL adds a freshness guarantee: when the cached
// token has less than minRemaining time left before expiry it mints a fresh
// token via a NEW transport instance (so the cache held by other callers is
// not perturbed). Long-running sandbox commands (`make ci`, large `git
// push`) use the WithMinTTL variant so a token minted just before launch
// does not expire mid-operation. The spec's threshold is 10 minutes — see
// #76 for derivation.
type InstallationTokenSource interface {
	InstallationToken(ctx context.Context) (string, error)
	InstallationTokenWithMinTTL(ctx context.Context, minRemaining time.Duration) (string, error)
	// ForceFreshInstallationToken bypasses the cache and always mints a new
	// token from the JWT. Use this when a cached token has been revoked
	// server-side — InstallationTokenWithMinTTL would return the still-cached
	// (but now invalid) value, so only a force-mint via a fresh transport can
	// recover.
	ForceFreshInstallationToken(ctx context.Context) (string, error)
}

// installationTokenSourceFunc is the closure adapter for
// InstallationTokenSource used by tests. The closure produces the token;
// InstallationTokenWithMinTTL just delegates because tests typically do not
// care about TTL semantics (they assert on what mint was called with).
type installationTokenSourceFunc func(ctx context.Context) (string, error)

func (f installationTokenSourceFunc) InstallationToken(ctx context.Context) (string, error) {
	return f(ctx)
}

func (f installationTokenSourceFunc) InstallationTokenWithMinTTL(ctx context.Context, _ time.Duration) (string, error) {
	return f(ctx)
}

func (f installationTokenSourceFunc) ForceFreshInstallationToken(ctx context.Context) (string, error) {
	return f(ctx)
}

// installationTokenSource is the production adapter. It holds the cached
// ghinstallation Transport for plain InstallationToken calls AND the App's
// credential coordinates so InstallationTokenWithMinTTL can spin up a fresh
// transport when the cached token is close to expiry.
//
// Why a fresh transport rather than poking the existing one:
//   - ghinstallation's `Transport.refreshToken` is unexported.
//   - We want the host-side http.Client (which embeds the cached transport)
//     to keep using the longer-cached value if it has not expired yet — only
//     the in-sandbox snapshot needs to be force-refreshed.
//
// keyPath stores the expanded form (~ → $HOME) so a force-mint never has to
// re-resolve the home dir; appID / installID mirror what the cached
// transport was constructed with.
type installationTokenSource struct {
	tr        *ghinstallation.Transport
	appID     int64
	installID int64
	keyPath   string
}

// NewInstallationTokenSource builds an InstallationTokenSource from the
// http.Client returned by NewClient. The Transport must be the
// ghinstallation transport (i.e. the client returned by NewClient — not a
// plain PAT-authenticated client) because only that transport exposes
// `Token(ctx)` for on-demand minting.
//
// cfg supplies the App credential coordinates needed to spin up a fresh
// transport in InstallationTokenWithMinTTL when the cached token is close
// to expiry. They MUST match the cfg used to build hc; this is a
// developer-side invariant (the daemon wires both from the same source).
func NewInstallationTokenSource(hc *http.Client, cfg config.GithubAppConfig) (InstallationTokenSource, error) {
	if hc == nil {
		return nil, errors.New("installation token source: http client is nil")
	}
	tr, ok := hc.Transport.(*ghinstallation.Transport)
	if !ok {
		return nil, fmt.Errorf("installation token source: transport is %T, want *ghinstallation.Transport", hc.Transport)
	}
	if cfg.AppID == 0 || cfg.InstallationID == 0 || cfg.PrivateKeyPath == "" {
		return nil, fmt.Errorf("%w: installation token source needs full GithubApp config (app_id=%d installation_id=%d private_key_path=%q)",
			ErrIncomplete, cfg.AppID, cfg.InstallationID, cfg.PrivateKeyPath)
	}
	keyPath, err := expandHome(cfg.PrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("expand private key path: %w", err)
	}
	return &installationTokenSource{
		tr:        tr,
		appID:     cfg.AppID,
		installID: cfg.InstallationID,
		keyPath:   keyPath,
	}, nil
}

// InstallationToken returns the cached token from the underlying transport.
// ghinstallation auto-refreshes on expiry, so a stale cache cannot leak —
// but the refresh window is "expiry - 1m", which is too tight for long
// sandbox runs. Use InstallationTokenWithMinTTL for those.
func (s *installationTokenSource) InstallationToken(ctx context.Context) (string, error) {
	return s.tr.Token(ctx)
}

// InstallationTokenWithMinTTL returns a token guaranteed to be valid for at
// least minRemaining from now. When the cached token has less time left it
// mints a fresh token via a NEW transport — the cached transport is left
// untouched so the host-side http.Client does not pay the round-trip cost
// for its own request stream.
//
// Implementation detail: Token(ctx) is called on the cached transport first
// to prime the cache (Expiry() returns "unknown" when the cache is empty);
// only then is the expiry inspected. When we need to force-mint, the fresh
// transport copies the BaseURL of the cached transport so test wiring (which
// points BaseURL at httptest.NewServer) is preserved.
func (s *installationTokenSource) InstallationTokenWithMinTTL(ctx context.Context, minRemaining time.Duration) (string, error) {
	cached, err := s.tr.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("installation token: prime cache: %w", err)
	}
	expiresAt, _, err := s.tr.Expiry()
	if err == nil && time.Until(expiresAt) >= minRemaining {
		return cached, nil
	}
	fresh, err := ghinstallation.NewKeyFromFile(http.DefaultTransport, s.appID, s.installID, s.keyPath)
	if err != nil {
		return "", fmt.Errorf("installation token: build fresh transport: %w", err)
	}
	if base := s.tr.BaseURL; base != "" {
		fresh.BaseURL = base
	}
	tok, err := fresh.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("installation token: fresh mint: %w", err)
	}
	return tok, nil
}

// ForceFreshInstallationToken bypasses the cached transport and always mints
// a new token via a fresh ghinstallation transport. It copies the cached
// transport's BaseURL so test wiring that points BaseURL at a fake server is
// preserved. The cached transport (and thus the host-side http.Client) is
// left untouched.
func (s *installationTokenSource) ForceFreshInstallationToken(ctx context.Context) (string, error) {
	fresh, err := ghinstallation.NewKeyFromFile(http.DefaultTransport, s.appID, s.installID, s.keyPath)
	if err != nil {
		return "", fmt.Errorf("installation token: build fresh transport for force-mint: %w", err)
	}
	if base := s.tr.BaseURL; base != "" {
		fresh.BaseURL = base
	}
	tok, err := fresh.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("installation token: force fresh mint: %w", err)
	}
	return tok, nil
}

// tokenedTransport is an http.RoundTripper that mints a fresh installation
// token before every outbound request via InstallationTokenWithMinTTL. Unlike
// the shared ghinstallation.Transport embedded in NewClient, there is no
// persistent token cache that can become stuck in a bad-token state — each
// request independently verifies (or refreshes) the token's TTL against
// minTTL before attaching Authorization.
type tokenedTransport struct {
	source InstallationTokenSource
	minTTL time.Duration
	base   http.RoundTripper
}

func (t *tokenedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tok, err := t.source.InstallationTokenWithMinTTL(req.Context(), t.minTTL)
	if err != nil {
		return nil, fmt.Errorf("tokened transport: mint token: %w", err)
	}
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "token "+tok)
	return t.base.RoundTrip(r)
}

// NewTokenedClient returns an *http.Client whose transport calls
// source.InstallationTokenWithMinTTL before every outbound request.
// Unlike NewClient (which embeds a shared ghinstallation.Transport cache),
// this client cannot become stuck in a 401 state caused by a bad cached
// token — every request gets an independently TTL-checked token. Use this
// for all GitHub API calls that must have the same liveness guarantees as
// the writeClient (InstallationTokenWithMinTTL) path.
//
// The 5-minute minTTL matches the value specified in #289: generous enough
// to survive typical GitHub REST round-trips while not over-minting.
func NewTokenedClient(source InstallationTokenSource) *http.Client {
	return &http.Client{
		Transport: &tokenedTransport{
			source: source,
			minTTL: 5 * time.Minute,
			base:   http.DefaultTransport,
		},
		Timeout: 30 * time.Second,
	}
}

// NewClassicTokenClient returns an *http.Client that authenticates with the
// given static GitHub Classic PAT. Used for REST API calls that require the
// Classic PAT scope (e.g. fetching issue node IDs for Projects v2 attachment)
// rather than the App installation token.
func NewClassicTokenClient(token string) *http.Client {
	return &http.Client{
		Transport: &classicTokenTransport{token: token},
		Timeout:   30 * time.Second,
	}
}

// resolveAllowedAuthors returns the case-insensitive set of GitHub logins
// whose `@<bot>` mentions are honored on the given repository (#75).
//
// Behaviour:
//   - configured is non-empty: returned as a lowercased copy. Repo owner
//     is NOT auto-added; if the operator wants the owner to mention the
//     bot they must list themselves explicitly. (Most installations do.)
//   - configured is empty: defaults to "{repo owner} only" for the given
//     repo. This is the fail-secure default — empty is intentionally NOT
//     "wide open" because the entire purpose of the allowlist is to shut
//     the door on third-party prompt-injection attempts.
//   - configured is empty AND repoOwner is empty: returns nil (no one
//     can pass the filter). This only happens when the repo string is
//     malformed, in which case dropping every mention on that repo is
//     the safer outcome.
//
// Whitespace and the optional "@" prefix are stripped from each entry so
// operators who write `["@alice", " bob "]` get the same effect as
// `["alice", "bob"]`.
func resolveAllowedAuthors(configured []string, repoOwner string) []string {
	if len(configured) > 0 {
		out := make([]string, 0, len(configured))
		for _, a := range configured {
			a = strings.TrimSpace(a)
			a = strings.TrimPrefix(a, "@")
			if a == "" {
				continue
			}
			out = append(out, strings.ToLower(a))
		}
		return out
	}
	owner := strings.TrimSpace(repoOwner)
	if owner == "" {
		return nil
	}
	return []string{strings.ToLower(owner)}
}

// repoOwnerOf returns the "owner" half of a "owner/repo" pair. Returns
// "" when the input has no slash or the slash sits at an edge.
func repoOwnerOf(nameWithOwner string) string {
	owner, _, ok := splitNameWithOwner(nameWithOwner)
	if !ok {
		return ""
	}
	return owner
}

// authorAllowed reports whether login is in the resolved allowlist. The
// allowlist is expected to be already lowercased by resolveAllowedAuthors;
// the input login is lowercased here so case differences between GitHub
// payloads (`Rengotaku` vs `rengotaku`) do not slip past the filter.
func authorAllowed(login string, allowedAuthors []string) bool {
	if login == "" {
		return false
	}
	want := strings.ToLower(login)
	for _, a := range allowedAuthors {
		if a == want {
			return true
		}
	}
	return false
}

// expandHome replaces a leading "~/" with the user's home directory so callers
// can write paths like "~/.config/symphony/github-app.pem" in env vars or toml.
func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}
