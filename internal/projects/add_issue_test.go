package projects

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addProjectItemResponse builds the GraphQL response for addProjectV2ItemById.
func addProjectItemResponse(t *testing.T, itemID string) []byte {
	t.Helper()
	return graphqlResponse(t, map[string]any{
		"addProjectV2ItemById": map[string]any{
			"item": map[string]any{"id": itemID},
		},
	})
}

// updateStatusResponse builds the GraphQL response for updateProjectV2ItemFieldValue.
func updateStatusResponse(t *testing.T, itemID string) []byte {
	t.Helper()
	return graphqlResponse(t, map[string]any{
		"updateProjectV2ItemFieldValue": map[string]any{
			"projectV2Item": map[string]any{"id": itemID},
		},
	})
}

func TestAddProjectItem_CallsGraphQL(t *testing.T) {
	var calls []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(addProjectItemResponse(t, "PVTI_new"))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	itemID, err := client.addProjectItem(context.Background(), "proj-1", "I_abc123")

	require.NoError(t, err)
	assert.Equal(t, "PVTI_new", itemID)
	require.Len(t, calls, 1)
	vars, _ := calls[0]["variables"].(map[string]any)
	assert.Equal(t, "proj-1", vars["projectId"])
	assert.Equal(t, "I_abc123", vars["contentId"])
}

func TestAddProjectItem_EmptyIDError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"addProjectV2ItemById": map[string]any{
				"item": map[string]any{"id": ""},
			},
		}))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	_, err := client.addProjectItem(context.Background(), "proj-1", "I_bad")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty item ID")
}

func TestAddIssueToProject_TwoMutationsInOrder(t *testing.T) {
	var opNames []string
	var requestCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		opNames = append(opNames, body["operationName"].(string))

		w.Header().Set("Content-Type", "application/json")
		if requestCount == 1 {
			_, _ = w.Write(addProjectItemResponse(t, "PVTI_created"))
		} else {
			_, _ = w.Write(updateStatusResponse(t, "PVTI_created"))
		}
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	err := client.AddIssueToProject(
		context.Background(),
		"proj-id", "I_nodeXYZ", "field-id", "option-backlog",
	)

	require.NoError(t, err)
	assert.Equal(t, 2, requestCount, "expected exactly 2 GraphQL mutations")
	assert.Equal(t, "SymphonyAddProjectV2Item", opNames[0], "first mutation must be addProjectV2ItemById")
	assert.Equal(t, "UpdateItemStatus", opNames[1], "second mutation must be UpdateItemStatus")
}

func TestAddIssueToProject_PropagatesAddError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errors":[{"message":"unauthorized"}]}`))
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	err := client.AddIssueToProject(context.Background(), "proj-id", "I_bad", "field-id", "opt")

	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "addProjectV2ItemById"), "error should mention mutation name")
}

func TestAddIssueToProject_PropagatesStatusUpdateError(t *testing.T) {
	var requestCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")
		if requestCount == 1 {
			_, _ = w.Write(addProjectItemResponse(t, "PVTI_ok"))
		} else {
			_, _ = w.Write([]byte(`{"errors":[{"message":"status update failed"}]}`))
		}
	}))
	defer srv.Close()

	client := newClientWithEndpoint("test-token", srv.URL)
	err := client.AddIssueToProject(context.Background(), "proj-id", "I_node", "field-id", "opt")

	require.Error(t, err)
	assert.Equal(t, 2, requestCount, "both mutations should be attempted")
}
