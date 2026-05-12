package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// staticStub returns 200 with a marker body so SPA fallback assertions can
// distinguish "delegated to static handler" from "matched by an API route".
func staticStub() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("STATIC_STUB"))
	})
}

func TestRoutes_Healthz(t *testing.T) {
	h := Routes(staticStub(), nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/healthz", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"status":"ok"`)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/json")
}

func TestRoutes_HealthzPOSTNotAllowed(t *testing.T) {
	// /healthz is GET-only; POST should NOT match the route and instead fall
	// through to the SPA static handler (gin's NoRoute behavior).
	h := Routes(staticStub(), nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/healthz", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	// gin emits 404 with NoRoute → static stub → 200 "STATIC_STUB".
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "STATIC_STUB", rec.Body.String())
}

func TestRoutes_UnknownPathFallsBackToStatic(t *testing.T) {
	h := Routes(staticStub(), nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/some/spa/route", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "STATIC_STUB", rec.Body.String())
}

func TestRoutes_RootFallsBackToStatic(t *testing.T) {
	h := Routes(staticStub(), nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "STATIC_STUB", rec.Body.String())
}
