package bot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewPermissionModeLabelResolver_NilOnEmptyArgs verifies the constructor
// returns nil when label or http.Client is missing.
func TestNewPermissionModeLabelResolver_NilOnEmptyArgs(t *testing.T) {
	assert.Nil(t, NewPermissionModeLabelResolver("", http.DefaultClient), "empty label must disable resolver")
	assert.Nil(t, NewPermissionModeLabelResolver("claude:auto-mode", nil), "nil http client must disable resolver")
}

// TestPermissionModeResolver_LabelPresent verifies that the label triggers auto mode.
func TestPermissionModeResolver_LabelPresent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/repos/o/r/issues/7/labels", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"name":"bug"},{"name":"claude:auto-mode"}]`))
	}))
	defer srv.Close()

	c := NewPermissionModeLabelResolver("claude:auto-mode", srv.Client()).(*labelPermissionModeResolver)
	c.withBaseURL(srv.URL)

	got := c.Resolve(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 7})
	assert.Equal(t, PermissionModeAuto, got)
}

// TestPermissionModeResolver_LabelAbsent verifies that "" is returned when the
// label is not present.
func TestPermissionModeResolver_LabelAbsent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"name":"bug"}]`))
	}))
	defer srv.Close()

	c := NewPermissionModeLabelResolver("claude:auto-mode", srv.Client()).(*labelPermissionModeResolver)
	c.withBaseURL(srv.URL)

	got := c.Resolve(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 7})
	assert.Equal(t, "", got)
}

// TestPermissionModeResolver_404IsSafe verifies that a 404 from the API
// returns "" without an error (fail-safe).
func TestPermissionModeResolver_404IsSafe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewPermissionModeLabelResolver("claude:auto-mode", srv.Client()).(*labelPermissionModeResolver)
	c.withBaseURL(srv.URL)

	got := c.Resolve(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 7})
	assert.Equal(t, "", got, "404 must fail-safe to bypassPermissions")
}

// TestPermissionModeResolver_APIErrorIsSafe verifies that a server error
// returns "" (fail-safe, not a panic or hard error).
func TestPermissionModeResolver_APIErrorIsSafe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`internal error`))
	}))
	defer srv.Close()

	c := NewPermissionModeLabelResolver("claude:auto-mode", srv.Client()).(*labelPermissionModeResolver)
	c.withBaseURL(srv.URL)

	got := c.Resolve(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 7})
	assert.Equal(t, "", got, "API error must fail-safe to bypassPermissions")
}

// TestPermissionModeResolver_CacheTTL verifies that the result is cached and
// re-used within the TTL, and re-fetched after expiry.
func TestPermissionModeResolver_CacheTTL(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"name":"claude:auto-mode"}]`))
	}))
	defer srv.Close()

	now := time.Now()
	c := &labelPermissionModeResolver{
		label:   "claude:auto-mode",
		hc:      srv.Client(),
		baseURL: srv.URL,
		ttl:     10 * time.Minute,
		now:     func() time.Time { return now },
		cache:   make(map[ThreadKey]permissionModeCacheEntry),
	}

	th := ThreadKey{NameWithOwner: "o/r", Number: 99}

	// First call: cache miss → API request.
	require.Equal(t, PermissionModeAuto, c.Resolve(context.Background(), th))
	assert.Equal(t, int32(1), calls.Load())

	// Second call within TTL: cache hit → no new API request.
	require.Equal(t, PermissionModeAuto, c.Resolve(context.Background(), th))
	assert.Equal(t, int32(1), calls.Load(), "second call must hit cache")

	// Advance time past TTL.
	now = now.Add(11 * time.Minute)
	require.Equal(t, PermissionModeAuto, c.Resolve(context.Background(), th))
	assert.Equal(t, int32(2), calls.Load(), "expired cache must re-fetch")
}
