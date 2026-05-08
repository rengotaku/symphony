package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassify(t *testing.T) {
	tests := []struct {
		name     string
		title    string
		wantType TaskType
	}{
		{title: "feat: add logging", wantType: TaskTypeFeat},
		{title: "feat: 機能追加", wantType: TaskTypeFeat},
		{title: "feat：全角コロン", wantType: TaskTypeFeat},
		{title: "feat(scope): scoped commit", wantType: TaskTypeFeat},
		{title: "feat(claude-hook): git push 前にチェック", wantType: TaskTypeFeat},
		{title: "fix: null pointer", wantType: TaskTypeFix},
		{title: "fix：全角コロン", wantType: TaskTypeFix},
		{title: "fix(runner): sandbox path", wantType: TaskTypeFix},
		{title: "docs: update README", wantType: TaskTypeDocs},
		{title: "docs：全角コロン", wantType: TaskTypeDocs},
		{title: "docs(api): openapi spec", wantType: TaskTypeDocs},
		{title: "議論: design proposal", wantType: TaskTypeSkip},
		{title: "議論：全角コロン", wantType: TaskTypeSkip},
		{title: "chore: update deps", wantType: TaskTypeDefault},
		{title: "refactor: clean up", wantType: TaskTypeDefault},
		{title: "test: add coverage", wantType: TaskTypeDefault},
		{title: "perf: optimize query", wantType: TaskTypeDefault},
		{title: "no prefix at all", wantType: TaskTypeDefault},
		{name: "empty title", title: "", wantType: TaskTypeDefault},
		{title: "Feat: capital F is not matched", wantType: TaskTypeDefault},
		{title: "FEAT: all caps", wantType: TaskTypeDefault},
	}

	for _, tt := range tests {
		name := tt.name
		if name == "" {
			name = tt.title
		}
		t.Run(name, func(t *testing.T) {
			got, err := Classify(tt.title)
			require.NoError(t, err)
			assert.Equal(t, tt.wantType, got)
		})
	}
}
