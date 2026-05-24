package ghclient

import (
	"context"
	"testing"
	"time"
)

type fakeRecorder struct {
	calls []recordedCall
}

type recordedCall struct {
	subcommand string
	endpoint   string
	repo       string
	exitCode   int
}

func (f *fakeRecorder) RecordGitHubAPICall(_ context.Context, subcommand, endpoint, repo string, exitCode int, _ int64, _ time.Time) error {
	f.calls = append(f.calls, recordedCall{subcommand, endpoint, repo, exitCode})
	return nil
}

func TestExtractSubcommand(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"pr"}, "pr"},
		{[]string{"pr", "--flag"}, "pr"},
		{[]string{"pr", "view"}, "pr view"},
		{[]string{"pr", "list", "--repo", "owner/repo"}, "pr list"},
		{[]string{"pr", "close", "https://github.com/o/r/pull/1"}, "pr close"},
	}
	for _, c := range cases {
		got := extractSubcommand(c.args)
		if got != c.want {
			t.Errorf("extractSubcommand(%v) = %q, want %q", c.args, got, c.want)
		}
	}
}

func TestExtractEndpointAndRepo(t *testing.T) {
	cases := []struct {
		args         []string
		wantEndpoint string
		wantRepo     string
	}{
		{[]string{"pr", "view", "https://github.com/owner/repo/pull/1"}, "https://github.com/owner/repo/pull/1", "owner/repo"},
		{[]string{"pr", "list", "--repo", "owner/repo", "--head", "branch"}, "", "owner/repo"},
		{[]string{"pr", "close", "https://github.com/owner/repo/pull/2", "--delete-branch=false"}, "https://github.com/owner/repo/pull/2", "owner/repo"},
		{[]string{"pr", "edit", "https://github.com/owner/repo/pull/3", "--body", "text"}, "https://github.com/owner/repo/pull/3", "owner/repo"},
		{[]string{"pr", "view"}, "", ""},
	}
	for _, c := range cases {
		ep, repo := extractEndpointAndRepo(c.args)
		if ep != c.wantEndpoint || repo != c.wantRepo {
			t.Errorf("extractEndpointAndRepo(%v) = (%q, %q), want (%q, %q)", c.args, ep, repo, c.wantEndpoint, c.wantRepo)
		}
	}
}

func TestClient_NilRecorder_NoRecording(t *testing.T) {
	c := New(nil)
	// Should not panic even without a recorder.
	c.record(context.Background(), []string{"pr", "view"}, 0, 0, time.Now())
}

func TestClient_RecorderCalledOnSuccess(t *testing.T) {
	rec := &fakeRecorder{}
	c := New(rec)

	// Manually call record to simulate a successful gh output call.
	c.record(context.Background(), []string{"pr", "view", "https://github.com/o/r/pull/1"}, 0, 50, time.Now())

	if len(rec.calls) != 1 {
		t.Fatalf("expected 1 recorded call, got %d", len(rec.calls))
	}
	got := rec.calls[0]
	if got.subcommand != "pr view" {
		t.Errorf("subcommand = %q, want %q", got.subcommand, "pr view")
	}
	if got.endpoint != "https://github.com/o/r/pull/1" {
		t.Errorf("endpoint = %q", got.endpoint)
	}
	if got.repo != "o/r" {
		t.Errorf("repo = %q, want %q", got.repo, "o/r")
	}
	if got.exitCode != 0 {
		t.Errorf("exitCode = %d, want 0", got.exitCode)
	}
}

func TestClient_RecorderCalledOnFailure(t *testing.T) {
	rec := &fakeRecorder{}
	c := New(rec)

	c.record(context.Background(), []string{"pr", "close", "https://github.com/o/r/pull/2"}, 1, 30, time.Now())

	if len(rec.calls) != 1 {
		t.Fatalf("expected 1 recorded call, got %d", len(rec.calls))
	}
	if rec.calls[0].exitCode != 1 {
		t.Errorf("exitCode = %d, want 1", rec.calls[0].exitCode)
	}
}

func TestClient_RecorderCalledOnRepoFlag(t *testing.T) {
	rec := &fakeRecorder{}
	c := New(rec)

	c.record(context.Background(),
		[]string{"pr", "list", "--repo", "myorg/myrepo", "--head", "branch"},
		0, 10, time.Now())

	if len(rec.calls) != 1 {
		t.Fatalf("expected 1 recorded call, got %d", len(rec.calls))
	}
	if rec.calls[0].repo != "myorg/myrepo" {
		t.Errorf("repo = %q, want %q", rec.calls[0].repo, "myorg/myrepo")
	}
}

func TestRepoFromURL(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://github.com/owner/repo/pull/1", "owner/repo"},
		{"https://github.com/owner/repo/issues/2", "owner/repo"},
		{"https://github.com/owner/repo", "owner/repo"},
		{"https://github.com/owner", ""},
		{"https://example.com/owner/repo/pull/1", ""},
		{"", ""},
	}
	for _, c := range cases {
		got := repoFromURL(c.url)
		if got != c.want {
			t.Errorf("repoFromURL(%q) = %q, want %q", c.url, got, c.want)
		}
	}
}
