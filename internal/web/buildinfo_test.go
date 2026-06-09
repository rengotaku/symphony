package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildInfoAPI_Get(t *testing.T) {
	r := gin.New()
	(&BuildInfoAPI{}).register(r)

	req := httptest.NewRequest(http.MethodGet, "/api/buildinfo", http.NoBody)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var resp BuildInfoResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))

	// In test binaries there is no embedded VCS revision, so the API falls
	// back to "dev". Either way the fields must be present and non-empty.
	assert.NotEmpty(t, resp.Commit)
	assert.NotEmpty(t, resp.Version)
	// built_at is allowed to be empty (no VCS stamp in tests)
}

func TestRoutes_BuildInfo(t *testing.T) {
	h := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/buildinfo", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	assert.Contains(t, rec.Body.String(), `"commit"`)
	assert.Contains(t, rec.Body.String(), `"version"`)
}
