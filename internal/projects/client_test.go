package projects

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// graphqlResponse wraps a JSON data payload in the GraphQL envelope.
func graphqlResponse(t *testing.T, data any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"data": data})
	require.NoError(t, err)
	return b
}

func TestFetchItems_ReturnsIssueItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"node": map[string]any{
				"__typename": "ProjectV2",
				"items": map[string]any{
					"nodes": []any{
						map[string]any{
							"__typename": "ProjectV2Item",
							"id":         "PVTI_1",
							"content": map[string]any{
								"__typename": "Issue",
								"url":        "https://github.com/owner/repo/issues/1",
								"number":     1,
								"title":      "Fix bug",
								"body":       "description",
								"repository": map[string]any{"nameWithOwner": "owner/repo"},
							},
							"fieldValueByName": map[string]any{
								"__typename": "ProjectV2ItemFieldSingleSelectValue",
								"name":       "Ready",
								"optionId":   "61e5a76f",
							},
						},
					},
				},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id")

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "PVTI_1", items[0].ID)
	assert.Equal(t, "https://github.com/owner/repo/issues/1", items[0].URL)
	assert.Equal(t, "owner/repo", items[0].NameWithOwner)
	assert.Equal(t, 1, items[0].Number)
	assert.Equal(t, "Fix bug", items[0].Title)
	assert.Equal(t, "61e5a76f", items[0].StatusOptionID)
}

func TestFetchItems_FiltersByOptionID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"node": map[string]any{
				"__typename": "ProjectV2",
				"items": map[string]any{
					"nodes": []any{
						map[string]any{
							"__typename": "ProjectV2Item",
							"id":         "item-ready",
							"content": map[string]any{
								"__typename": "Issue",
								"url":        "https://github.com/a/b/issues/1",
								"number":     1, "title": "ready task", "body": "",
								"repository": map[string]any{"nameWithOwner": "a/b"},
							},
							"fieldValueByName": map[string]any{
								"__typename": "ProjectV2ItemFieldSingleSelectValue",
								"name":       "Ready", "optionId": "61e5a76f",
							},
						},
						map[string]any{
							"__typename": "ProjectV2Item",
							"id":         "item-done",
							"content": map[string]any{
								"__typename": "Issue",
								"url":        "https://github.com/a/b/issues/2",
								"number":     2, "title": "done task", "body": "",
								"repository": map[string]any{"nameWithOwner": "a/b"},
							},
							"fieldValueByName": map[string]any{
								"__typename": "ProjectV2ItemFieldSingleSelectValue",
								"name":       "Done", "optionId": "efec2bce",
							},
						},
					},
				},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id", "61e5a76f")

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "item-ready", items[0].ID)
}

func TestFetchItems_SkipsDraftIssues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"node": map[string]any{
				"__typename": "ProjectV2",
				"items": map[string]any{
					"nodes": []any{
						map[string]any{
							"__typename": "ProjectV2Item",
							"id":         "draft-1",
							"content": map[string]any{
								"__typename": "DraftIssue",
								"title":      "draft",
							},
							"fieldValueByName": nil,
						},
					},
				},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id")

	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestFetchItems_MultiRepoItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"node": map[string]any{
				"__typename": "ProjectV2",
				"items": map[string]any{
					"nodes": []any{
						map[string]any{
							"__typename": "ProjectV2Item",
							"id":         "item-a",
							"content": map[string]any{
								"__typename": "Issue",
								"url":        "https://github.com/owner/repo-a/issues/10",
								"number":     10, "title": "task-a", "body": "",
								"repository": map[string]any{"nameWithOwner": "owner/repo-a"},
							},
							"fieldValueByName": map[string]any{
								"__typename": "ProjectV2ItemFieldSingleSelectValue",
								"name":       "Ready", "optionId": "61e5a76f",
							},
						},
						map[string]any{
							"__typename": "ProjectV2Item",
							"id":         "item-b",
							"content": map[string]any{
								"__typename": "Issue",
								"url":        "https://github.com/owner/repo-b/issues/20",
								"number":     20, "title": "task-b", "body": "",
								"repository": map[string]any{"nameWithOwner": "owner/repo-b"},
							},
							"fieldValueByName": map[string]any{
								"__typename": "ProjectV2ItemFieldSingleSelectValue",
								"name":       "Ready", "optionId": "61e5a76f",
							},
						},
					},
				},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id")

	require.NoError(t, err)
	require.Len(t, items, 2)

	nwo := map[string]bool{}
	for _, it := range items {
		nwo[it.NameWithOwner] = true
	}
	assert.True(t, nwo["owner/repo-a"], "repo-a should be present")
	assert.True(t, nwo["owner/repo-b"], "repo-b should be present")
}

func TestUpdateStatus_CallsGraphQL(t *testing.T) {
	var called bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		assert.Equal(t, "bearer test-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"updateProjectV2ItemFieldValue": map[string]any{
				"projectV2Item": map[string]any{"id": "PVTI_1"},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	err := client.UpdateStatus(context.Background(), "proj-id", "PVTI_1", "field-id", "option-id")

	require.NoError(t, err)
	assert.True(t, called)
}
