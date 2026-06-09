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

func TestGetStatusFieldOptions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"node": map[string]any{
				"__typename": "ProjectV2SingleSelectField",
				"options": []any{
					map[string]any{"id": "aaa", "name": "Backlog", "color": "GRAY", "description": "old desc"},
					map[string]any{"id": "bbb", "name": "Ready", "color": "GREEN", "description": ""},
				},
			},
		}))
	}))
	defer srv.Close()

	c := newClientWithEndpoint("tok", srv.URL)
	opts, err := c.GetStatusFieldOptions(context.Background(), "FIELD_1")
	require.NoError(t, err)
	require.Len(t, opts, 2)
	assert.Equal(t, "Backlog", opts[0].Name)
	assert.Equal(t, "GRAY", opts[0].Color)
	assert.Equal(t, "old desc", opts[0].Description)
	assert.Equal(t, "Ready", opts[1].Name)
	assert.Equal(t, "", opts[1].Description)
}

func TestGetStatusFieldOptions_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errors":[{"message":"not found"}]}`))
	}))
	defer srv.Close()

	c := newClientWithEndpoint("tok", srv.URL)
	_, err := c.GetStatusFieldOptions(context.Background(), "FIELD_X")
	assert.Error(t, err)
}

func TestUpdateStatusFieldOptions(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(graphqlResponse(t, map[string]any{
			"updateProjectV2Field": map[string]any{
				"projectV2Field": map[string]any{
					"__typename": "ProjectV2SingleSelectField",
					"options": []any{
						map[string]any{"id": "aaa", "name": "Backlog", "color": "GRAY", "description": "new desc"},
						map[string]any{"id": "bbb", "name": "Ready", "color": "GREEN", "description": "ready desc"},
					},
				},
			},
		}))
	}))
	defer srv.Close()

	c := newClientWithEndpoint("tok", srv.URL)
	opts, err := c.UpdateStatusFieldOptions(context.Background(), "PROJ_1", "FIELD_1", []StatusFieldOption{
		{ID: "aaa", Name: "Backlog", Color: "GRAY", Description: "new desc"},
		{ID: "bbb", Name: "Ready", Color: "GREEN", Description: "ready desc"},
	})
	require.NoError(t, err)
	require.Len(t, opts, 2)
	assert.Equal(t, "new desc", opts[0].Description)

	// Verify all fields sent to API
	vars := capturedBody["variables"].(map[string]any)
	assert.Equal(t, "PROJ_1", vars["projectId"])
	assert.Equal(t, "FIELD_1", vars["fieldId"])
	inputOpts := vars["options"].([]any)
	require.Len(t, inputOpts, 2)
	opt := inputOpts[0].(map[string]any)
	assert.Equal(t, "aaa", opt["id"])
	assert.Equal(t, "Backlog", opt["name"])
	assert.Equal(t, "GRAY", opt["color"])
	assert.Equal(t, "new desc", opt["description"])
}

func TestTargetStatusDescriptions_Completeness(t *testing.T) {
	expected := []string{"Backlog", "Commands", "Ready", "In progress", "In review", "Done", "Failed"}
	for _, name := range expected {
		desc, ok := TargetStatusDescriptions[name]
		assert.True(t, ok, "missing description for %q", name)
		assert.NotEmpty(t, desc, "empty description for %q", name)
	}
	// Discussion and Tasks must NOT have descriptions
	assert.NotContains(t, TargetStatusDescriptions, "Discussion")
	assert.NotContains(t, TargetStatusDescriptions, "Tasks")
}
