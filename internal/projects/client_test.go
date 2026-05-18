package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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

// issueNode builds a standard fake ProjectV2Item JSON node backed by an Issue.
func issueNode(id, url string, number int, title, body, nwo, optionID string) map[string]any {
	return map[string]any{
		"__typename": "ProjectV2Item",
		"id":         id,
		"content": map[string]any{
			"__typename": "Issue",
			"url":        url,
			"number":     number,
			"title":      title,
			"body":       body,
			"repository": map[string]any{"nameWithOwner": nwo},
		},
		"fieldValueByName": map[string]any{
			"__typename": "ProjectV2ItemFieldSingleSelectValue",
			"name":       "Ready",
			"optionId":   optionID,
		},
	}
}

// pageInfo builds a pageInfo JSON object.
func pageInfo(hasNextPage bool, endCursor string) map[string]any {
	return map[string]any{"hasNextPage": hasNextPage, "endCursor": endCursor}
}

// projectV2Response wraps nodes and pageInfo into the expected GraphQL response shape.
func projectV2Response(pi map[string]any, nodes []any) map[string]any {
	return map[string]any{
		"node": map[string]any{
			"__typename": "ProjectV2",
			"items": map[string]any{
				"pageInfo": pi,
				"nodes":    nodes,
			},
		},
	}
}

func TestFetchItems_SinglePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, projectV2Response(
			pageInfo(false, ""),
			[]any{issueNode("item-1", "https://github.com/a/b/issues/1", 1, "task-1", "", "a/b", "opt1")},
		)))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id")

	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "item-1", items[0].ID)
}

func TestFetchItems_MultiPage(t *testing.T) {
	var requestCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")

		var req struct {
			Variables struct {
				After string `json:"after"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		var data map[string]any
		if req.Variables.After == "" {
			data = projectV2Response(
				pageInfo(true, "cursor1"),
				[]any{issueNode("item-1", "https://github.com/a/b/issues/1", 1, "task-1", "", "a/b", "opt1")},
			)
		} else {
			data = projectV2Response(
				pageInfo(false, ""),
				[]any{issueNode("item-2", "https://github.com/a/b/issues/2", 2, "task-2", "", "a/b", "opt2")},
			)
		}
		_, _ = w.Write(graphqlResponse(t, data))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id")

	require.NoError(t, err)
	assert.Equal(t, 2, requestCount, "expected exactly 2 GraphQL requests")
	require.Len(t, items, 2)
	assert.Equal(t, "item-1", items[0].ID)
	assert.Equal(t, "item-2", items[1].ID)
}

func TestFetchItems_PageLimit(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	origDefault := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(origDefault) })

	var requestCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, projectV2Response(
			pageInfo(true, "cursor-next"),
			[]any{issueNode("item-x", "https://github.com/a/b/issues/1", 1, "task", "", "a/b", "opt1")},
		)))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id")

	require.NoError(t, err)
	assert.Equal(t, maxFetchPages, requestCount, "expected exactly maxFetchPages requests")
	assert.Len(t, items, maxFetchPages, "expected items from all fetched pages")
	assert.True(t, strings.Contains(buf.String(), "FetchItems reached page limit"), "expected warn log for page limit")
}

func TestFetchItems_ErrorMidPagination(t *testing.T) {
	var requestCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")

		if requestCount == 1 {
			_, _ = w.Write(graphqlResponse(t, projectV2Response(
				pageInfo(true, "cursor1"),
				[]any{issueNode("item-1", "https://github.com/a/b/issues/1", 1, "task-1", "", "a/b", "opt1")},
			)))
		} else {
			_, _ = w.Write([]byte(`{"errors":[{"message":"internal server error"}]}`))
		}
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	items, err := client.FetchItems(context.Background(), "proj-id")

	require.Error(t, err, "expected error when GraphQL fails mid-pagination")
	assert.Nil(t, items, "expected nil items when error occurs mid-pagination")
	assert.Equal(t, 2, requestCount, "expected 2 requests before error")
}
