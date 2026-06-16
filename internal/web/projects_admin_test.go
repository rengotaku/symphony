package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/projects"
)

// fakeProjectsClient implements projectsAdminClient for tests.
type fakeProjectsClient struct {
	options []projects.StatusFieldOption
	err     error

	capturedUpdate []projects.StatusFieldOption
}

func (f *fakeProjectsClient) GetStatusFieldOptions(_ context.Context, _ string) ([]projects.StatusFieldOption, error) {
	return f.options, f.err
}

func (f *fakeProjectsClient) UpdateStatusFieldOptions(_ context.Context, _, _ string, options []projects.StatusFieldOption) ([]projects.StatusFieldOption, error) {
	f.capturedUpdate = options
	if f.err != nil {
		return nil, f.err
	}
	return options, nil
}

func newProjectsAdminHandler(client projectsAdminClient) http.Handler {
	api := &ProjectsAdminAPI{
		Client:    client,
		ProjectID: "PROJ_1",
		FieldID:   "FIELD_1",
	}
	return Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, api)
}

func TestProjectsAdmin_GetStatusFieldOptions(t *testing.T) {
	client := &fakeProjectsClient{
		options: []projects.StatusFieldOption{
			{ID: "aaa", Name: "Backlog", Color: "GRAY", Description: "existing desc"},
			{ID: "bbb", Name: "Ready", Color: "GREEN", Description: ""},
		},
	}
	h := newProjectsAdminHandler(client)
	req := httptest.NewRequest(http.MethodGet, "/api/projects/status-field-options", http.NoBody)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp statusFieldOptionsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Options, 2)
	assert.Equal(t, "Backlog", resp.Options[0].Name)
	assert.Equal(t, "existing desc", resp.Options[0].Description)
}

func TestProjectsAdmin_GetStatusFieldOptions_Error(t *testing.T) {
	client := &fakeProjectsClient{err: errors.New("github api error")}
	h := newProjectsAdminHandler(client)
	req := httptest.NewRequest(http.MethodGet, "/api/projects/status-field-options", http.NoBody)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadGateway, w.Code)
}

func TestProjectsAdmin_UpdateStatusDescriptions_AllNew(t *testing.T) {
	client := &fakeProjectsClient{
		options: []projects.StatusFieldOption{
			{ID: "1", Name: "Backlog", Color: "GRAY", Description: ""},
			{ID: "2", Name: "Ready", Color: "GREEN", Description: ""},
			{ID: "3", Name: "Discussion", Color: "GRAY", Description: ""},
		},
	}
	h := newProjectsAdminHandler(client)
	req := httptest.NewRequest(http.MethodPost, "/api/projects/update-status-descriptions", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp updateDescriptionsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 2, resp.Changed) // Backlog + Ready updated; Discussion skipped
	assert.Equal(t, 0, resp.Noop)

	// Verify Discussion was preserved as-is in the mutation call
	require.Len(t, client.capturedUpdate, 3)
	var disc *projects.StatusFieldOption
	for i := range client.capturedUpdate {
		if client.capturedUpdate[i].Name == "Discussion" {
			disc = &client.capturedUpdate[i]
		}
	}
	require.NotNil(t, disc)
	assert.Equal(t, "", disc.Description, "Discussion description must not be changed")

	// Backlog should have target description
	var backlog *projects.StatusFieldOption
	for i := range client.capturedUpdate {
		if client.capturedUpdate[i].Name == "Backlog" {
			backlog = &client.capturedUpdate[i]
		}
	}
	require.NotNil(t, backlog)
	assert.Equal(t, projects.TargetStatusDescriptions["Backlog"], backlog.Description)
}

func TestProjectsAdmin_UpdateStatusDescriptions_Idempotent(t *testing.T) {
	// Pre-populate with the target descriptions → nothing should change
	opts := []projects.StatusFieldOption{
		{ID: "1", Name: "Backlog", Color: "GRAY", Description: projects.TargetStatusDescriptions["Backlog"]},
		{ID: "2", Name: "Ready", Color: "GREEN", Description: projects.TargetStatusDescriptions["Ready"]},
	}
	client := &fakeProjectsClient{options: opts}
	h := newProjectsAdminHandler(client)
	req := httptest.NewRequest(http.MethodPost, "/api/projects/update-status-descriptions", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp updateDescriptionsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, 0, resp.Changed)
	assert.Equal(t, 2, resp.Noop)
	// UpdateStatusFieldOptions must not have been called
	assert.Nil(t, client.capturedUpdate, "no API call expected when nothing changed")
}

func TestProjectsAdmin_UpdateStatusDescriptions_Error(t *testing.T) {
	client := &fakeProjectsClient{err: errors.New("forbidden")}
	h := newProjectsAdminHandler(client)
	req := httptest.NewRequest(http.MethodPost, "/api/projects/update-status-descriptions", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadGateway, w.Code)
}
