package bot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHasAllowedRocketReaction(t *testing.T) {
	t.Run("rocket from allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "alice"}},
		}
		assert.True(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("rocket from non-allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "stranger"}},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("non-rocket from allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "heart", User: &commentUser{Login: "alice"}},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("rocket case-insensitive author", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "ALICE"}},
		}
		assert.True(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("empty reactions", func(t *testing.T) {
		assert.False(t, HasAllowedRocketReaction(nil, []string{"alice"}))
	})
	t.Run("missing user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: nil},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
}


// TestDeleteIssueReaction_HappyPath verifies the API call shape.
func TestDeleteIssueReaction_HappyPath(t *testing.T) {
	var called bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/repos/o/r/issues/7/reactions/42", r.URL.Path)
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	hc := &http.Client{Transport: &rewriteToServer{target: srv.URL}}
	err := DeleteIssueReaction(context.Background(), hc, "o", "r", 7, 42)
	require.NoError(t, err)
	assert.True(t, called)
}

// TestDeleteIssueReaction_Non2xx verifies non-204 propagates as an error.
func TestDeleteIssueReaction_Non2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	hc := &http.Client{Transport: &rewriteToServer{target: srv.URL}}
	err := DeleteIssueReaction(context.Background(), hc, "o", "r", 7, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}
