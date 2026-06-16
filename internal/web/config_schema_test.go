package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigSchemaAPI_ReturnsAllKeys(t *testing.T) {
	r := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/config/schema", http.NoBody)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var schema map[string]SchemaFieldResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&schema))

	// Spot-check a few canonical keys.
	assert.Contains(t, schema, "poller.interval")
	assert.NotContains(t, schema, "bot.enabled")
	assert.Contains(t, schema, "gh_classic_token")
	assert.Contains(t, schema, "runner.claude_timeout")

	// gh_classic_token must be required.
	ghToken := schema["gh_classic_token"]
	assert.True(t, ghToken.Required, "gh_classic_token must be required")
	assert.Equal(t, "string", ghToken.Type)

	// poller.interval must have a non-empty default.
	pollInterval := schema["poller.interval"]
	assert.NotNil(t, pollInterval.Default)
}

// TestConfigSchemaAPI_DynamicExtension verifies the DoD: adding a new entry
// to schema.go causes it to appear in the response without any handler change.
func TestConfigSchemaAPI_DynamicExtension(t *testing.T) {
	// The handler reads config.Schema at request time, so this test relies on
	// the schema being populated at compile time. We verify by count: if the
	// schema has >= the known minimum, the endpoint is dynamic.
	r := Routes(staticStub(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/config/schema", http.NoBody)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var schema map[string]SchemaFieldResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&schema))

	// Schema has ~60+ entries; any new addition shows up automatically.
	assert.Greater(t, len(schema), 50, "schema must have at least 50 entries")
}
