package sandboxauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// withTestServer replaces the package-level apiBase and httpClient for the
// duration of fn, pointing them at ts. Restored after fn returns.
func withTestServer(t *testing.T, ts *httptest.Server, fn func()) {
	t.Helper()
	origBase := apiBase
	origClient := httpClient
	t.Cleanup(func() {
		apiBase = origBase
		httpClient = origClient
	})
	apiBase = ts.URL
	httpClient = ts.Client()
	fn()
}

func TestVerifyPushScope_EmptyPAT(t *testing.T) {
	// Must return nil without making any HTTP call.
	err := VerifyPushScope(context.Background(), "", "owner", "repo")
	if err != nil {
		t.Fatalf("empty PAT: want nil, got %v", err)
	}
}

func TestVerifyPushScope_PushTrue(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"permissions":{"push":true}}`))
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_test", "owner", "repo")
		if err != nil {
			t.Fatalf("push=true: want nil, got %v", err)
		}
	})
}

func TestVerifyPushScope_PushFalse(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"permissions":{"push":false}}`))
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_test", "owner", "repo")
		if !errors.Is(err, ErrNoPushScope) {
			t.Fatalf("push=false: want ErrNoPushScope, got %v", err)
		}
	})
}

func TestVerifyPushScope_HTTP401(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_invalid", "owner", "repo")
		if !errors.Is(err, ErrInvalidPAT) {
			t.Fatalf("HTTP 401: want ErrInvalidPAT, got %v", err)
		}
	})
}

func TestVerifyPushScope_HTTP403(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_test", "owner", "repo")
		if !errors.Is(err, ErrNoPushScope) {
			t.Fatalf("HTTP 403: want ErrNoPushScope, got %v", err)
		}
	})
}

func TestVerifyPushScope_HTTP404(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_test", "owner", "repo")
		if !errors.Is(err, ErrRepoNotVisible) {
			t.Fatalf("HTTP 404: want ErrRepoNotVisible, got %v", err)
		}
	})
}

func TestVerifyPushScope_HTTP5xx_FailOpen(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_test", "owner", "repo")
		if err != nil {
			t.Fatalf("5xx fail-open: want nil, got %v", err)
		}
	})
}

func TestVerifyPushScope_NetworkError_FailOpen(t *testing.T) {
	// Point at a port that refuses connections.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	ts.Close() // close immediately so the connection is refused

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_test", "owner", "repo")
		if err != nil {
			t.Fatalf("network error fail-open: want nil, got %v", err)
		}
	})
}

func TestVerifyPushScope_RequestURL(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"permissions":{"push":true}}`))
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		_ = VerifyPushScope(context.Background(), "github_pat_test", "myowner", "myrepo")
	})

	want := "/repos/myowner/myrepo"
	if gotPath != want {
		t.Fatalf("URL path: want %q, got %q", want, gotPath)
	}
}

func TestVerifyPushScope_BearerAuthHeader(t *testing.T) {
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"permissions":{"push":true}}`))
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		_ = VerifyPushScope(context.Background(), "mytoken", "owner", "repo")
	})

	want := "bearer mytoken"
	if gotAuth != want {
		t.Fatalf("Auth header: want %q, got %q", want, gotAuth)
	}
}

func TestVerifyPushScope_ParseError_FailOpen(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`not-valid-json`))
	}))
	defer ts.Close()

	withTestServer(t, ts, func() {
		err := VerifyPushScope(context.Background(), "github_pat_test", "owner", "repo")
		if err != nil {
			t.Fatalf("parse error fail-open: want nil, got %v", err)
		}
	})
}
