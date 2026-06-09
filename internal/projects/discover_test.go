package projects

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// parseProjectURL tests
// ---------------------------------------------------------------------------

func TestParseProjectURL_OrgProject(t *testing.T) {
	ownerType, owner, number, err := parseProjectURL("https://github.com/orgs/myorg/projects/5")
	require.NoError(t, err)
	assert.Equal(t, "orgs", ownerType)
	assert.Equal(t, "myorg", owner)
	assert.Equal(t, 5, number)
}

func TestParseProjectURL_UserProject(t *testing.T) {
	ownerType, owner, number, err := parseProjectURL("https://github.com/users/myuser/projects/3")
	require.NoError(t, err)
	assert.Equal(t, "users", ownerType)
	assert.Equal(t, "myuser", owner)
	assert.Equal(t, 3, number)
}

func TestParseProjectURL_TrailingSlash(t *testing.T) {
	ownerType, owner, number, err := parseProjectURL("https://github.com/orgs/myorg/projects/2/")
	require.NoError(t, err)
	assert.Equal(t, "orgs", ownerType)
	assert.Equal(t, "myorg", owner)
	assert.Equal(t, 2, number)
}

func TestParseProjectURL_QueryString(t *testing.T) {
	ownerType, owner, number, err := parseProjectURL("https://github.com/orgs/myorg/projects/7?query=foo&bar=baz")
	require.NoError(t, err)
	assert.Equal(t, "orgs", ownerType)
	assert.Equal(t, "myorg", owner)
	assert.Equal(t, 7, number)
}

func TestParseProjectURL_Fragment(t *testing.T) {
	ownerType, owner, number, err := parseProjectURL("https://github.com/orgs/myorg/projects/4#section")
	require.NoError(t, err)
	assert.Equal(t, "orgs", ownerType)
	assert.Equal(t, "myorg", owner)
	assert.Equal(t, 4, number)
}

func TestParseProjectURL_ViewSuffix(t *testing.T) {
	ownerType, owner, number, err := parseProjectURL("https://github.com/orgs/myorg/projects/1/views/3")
	require.NoError(t, err)
	assert.Equal(t, "orgs", ownerType)
	assert.Equal(t, "myorg", owner)
	assert.Equal(t, 1, number)
}

func TestParseProjectURL_InvalidURL(t *testing.T) {
	_, _, _, err := parseProjectURL("not-a-url")
	assert.Error(t, err)
}

func TestParseProjectURL_WrongHost(t *testing.T) {
	_, _, _, err := parseProjectURL("https://gitlab.com/orgs/myorg/projects/1")
	assert.Error(t, err)
}

func TestParseProjectURL_MissingOwnerType(t *testing.T) {
	_, _, _, err := parseProjectURL("https://github.com/myorg/projects/1")
	assert.Error(t, err)
}

func TestParseProjectURL_NonNumericNumber(t *testing.T) {
	_, _, _, err := parseProjectURL("https://github.com/orgs/myorg/projects/abc")
	assert.Error(t, err)
}

func TestParseProjectURL_MissingProjectsSegment(t *testing.T) {
	_, _, _, err := parseProjectURL("https://github.com/orgs/myorg/boards/1")
	assert.Error(t, err)
}

func TestParseProjectURL_TooShortPath(t *testing.T) {
	_, _, _, err := parseProjectURL("https://github.com/orgs/myorg")
	assert.Error(t, err)
}

// ---------------------------------------------------------------------------
// DiscoverProject tests
// ---------------------------------------------------------------------------

// discoverOrgResponse builds a fake GraphQL response for DiscoverOrgProject.
func discoverOrgResponse(t *testing.T, projectID, fieldID string, options []map[string]string) []byte {
	t.Helper()
	optNodes := make([]any, 0, len(options))
	for _, o := range options {
		optNodes = append(optNodes, map[string]any{"id": o["id"], "name": o["name"]})
	}
	return graphqlResponse(t, map[string]any{
		"organization": map[string]any{
			"projectV2": map[string]any{
				"id": projectID,
				"field": map[string]any{
					"__typename": "ProjectV2SingleSelectField",
					"id":         fieldID,
					"options":    optNodes,
				},
			},
		},
	})
}

// discoverUserResponse builds a fake GraphQL response for DiscoverUserProject.
func discoverUserResponse(t *testing.T, projectID, fieldID string, options []map[string]string) []byte {
	t.Helper()
	optNodes := make([]any, 0, len(options))
	for _, o := range options {
		optNodes = append(optNodes, map[string]any{"id": o["id"], "name": o["name"]})
	}
	return graphqlResponse(t, map[string]any{
		"user": map[string]any{
			"projectV2": map[string]any{
				"id": projectID,
				"field": map[string]any{
					"__typename": "ProjectV2SingleSelectField",
					"id":         fieldID,
					"options":    optNodes,
				},
			},
		},
	})
}

var defaultOptions = []map[string]string{
	{"id": "opt-discussion", "name": "Discussion"},
	{"id": "opt-tasks", "name": "Tasks"},
	{"id": "opt-ready", "name": "Ready"},
	{"id": "opt-in-review", "name": "In review"},
	{"id": "opt-backlog", "name": "Backlog"},
	{"id": "opt-in-progress", "name": "In progress"},
	{"id": "opt-done", "name": "Done"},
	{"id": "opt-failed", "name": "Failed"},
	{"id": "opt-commands", "name": "Commands"},
}

func TestDiscoverProject_OrgProject(t *testing.T) {
	var capturedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedBody, _ = io_ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(discoverOrgResponse(t, "PVT_kwHO_ABC123", "PVTSSF_field1", defaultOptions))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	dp, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/rengotaku/projects/1")

	require.NoError(t, err)
	require.NotNil(t, dp)
	assert.Equal(t, "PVT_kwHO_ABC123", dp.ProjectID)
	assert.Equal(t, "PVTSSF_field1", dp.StatusFieldID)
	require.Len(t, dp.StatusOptions, len(defaultOptions))
	assert.Equal(t, "opt-discussion", dp.StatusOptions[0].ID)
	assert.Equal(t, "Discussion", dp.StatusOptions[0].Name)
	assert.Equal(t, "opt-commands", dp.StatusOptions[len(dp.StatusOptions)-1].ID)
	assert.Equal(t, "Commands", dp.StatusOptions[len(dp.StatusOptions)-1].Name)

	// Confirm the GraphQL request contained the org-based query
	assert.Contains(t, string(capturedBody), "organization")
}

func TestDiscoverProject_UserProject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(discoverUserResponse(t, "PVT_kwHO_USER99", "PVTSSF_user1", []map[string]string{
			{"id": "u-ready", "name": "Ready"},
			{"id": "u-done", "name": "Done"},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	dp, err := client.DiscoverProject(context.Background(), "https://github.com/users/alice/projects/2")

	require.NoError(t, err)
	require.NotNil(t, dp)
	assert.Equal(t, "PVT_kwHO_USER99", dp.ProjectID)
	assert.Equal(t, "PVTSSF_user1", dp.StatusFieldID)
	require.Len(t, dp.StatusOptions, 2)
}

func TestDiscoverProject_TrailingSlash(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(discoverOrgResponse(t, "PVT_x", "PVTSSF_x", defaultOptions))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	dp, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/myorg/projects/1/")

	require.NoError(t, err)
	require.NotNil(t, dp)
}

func TestDiscoverProject_QueryStringAndFragment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(discoverOrgResponse(t, "PVT_x", "PVTSSF_x", defaultOptions))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	dp, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/myorg/projects/3?query=foo#section")

	require.NoError(t, err)
	require.NotNil(t, dp)
}

func TestDiscoverProject_NoStatusField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"organization": map[string]any{
				"projectV2": map[string]any{
					"id":    "PVT_kwHO_ABC",
					"field": nil,
				},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	_, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/myorg/projects/1")

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "Status")
}

func TestDiscoverProject_ProjectNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"organization": map[string]any{
				"projectV2": nil,
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	_, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/myorg/projects/999")

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestDiscoverProject_GraphQLError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errors":[{"message":"insufficient permissions"}]}`))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	_, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/myorg/projects/1")

	assert.Error(t, err)
}

func TestDiscoverProject_EmptyOptions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(discoverOrgResponse(t, "PVT_x", "PVTSSF_x", []map[string]string{}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	dp, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/myorg/projects/1")

	require.NoError(t, err)
	require.NotNil(t, dp)
	assert.Empty(t, dp.StatusOptions)
}

func TestDiscoverProject_InvalidURL(t *testing.T) {
	client := newClientWithEndpoint("test-token", "http://localhost")
	_, err := client.DiscoverProject(context.Background(), "not-a-url")

	assert.Error(t, err)
}

func TestDiscoverProject_UserProject_NotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"user": map[string]any{
				"projectV2": nil,
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	_, err := client.DiscoverProject(context.Background(), "https://github.com/users/alice/projects/999")

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestDiscoverProject_UserProject_NoStatusField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"user": map[string]any{
				"projectV2": map[string]any{
					"id":    "PVT_kwHO_USR",
					"field": nil,
				},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	_, err := client.DiscoverProject(context.Background(), "https://github.com/users/alice/projects/2")

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "Status")
}

func TestDiscoverProject_OptionNameIDMap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(discoverOrgResponse(t, "PVT_kwHO_ABC123", "PVTSSF_field1", defaultOptions))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	dp, err := client.DiscoverProject(context.Background(), "https://github.com/orgs/rengotaku/projects/1")
	require.NoError(t, err)

	// Build name→id map and verify all expected options are present
	nameToID := make(map[string]string, len(dp.StatusOptions))
	for _, o := range dp.StatusOptions {
		nameToID[o.Name] = o.ID
	}

	expectedNames := []string{"Discussion", "Tasks", "Ready", "In review", "Backlog", "In progress", "Done", "Failed", "Commands"}
	for _, name := range expectedNames {
		id, ok := nameToID[name]
		assert.True(t, ok, "expected option %q to be present", name)
		assert.NotEmpty(t, id, "option %q should have non-empty ID", name)
	}
}

// io_ReadAll is a helper to avoid importing io in tests (it's declared here to keep the import minimal).
func io_ReadAll(r interface{ Read([]byte) (int, error) }) ([]byte, error) {
	var result []byte
	buf := make([]byte, 512)
	for {
		n, err := r.Read(buf)
		result = append(result, buf[:n]...)
		if err != nil {
			break
		}
	}
	return result, nil
}
