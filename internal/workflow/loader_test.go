package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLoad(t *testing.T) {
	content := Load()
	assert.NotEmpty(t, content)
	assert.Contains(t, content, "## feat")
	assert.Contains(t, content, "## fix")
	assert.Contains(t, content, "## docs")
}
