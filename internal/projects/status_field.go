package projects

import (
	"context"
	"fmt"

	"github.com/Khan/genqlient/graphql"
)

// StatusFieldOption represents one option in the Status single-select field,
// including its color and current description.
type StatusFieldOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// TargetStatusDescriptions maps Status option names to their canonical
// one-line descriptions. Source of truth: docs/status-lifecycle.md.
// Discussion and Tasks are excluded — they are scheduled for removal (#715/#716).
var TargetStatusDescriptions = map[string]string{
	"Backlog":     "議論中 / 実装待ち。bot は IssueOps として touch する。詳細: docs/status-lifecycle.md",
	"Commands":    "コマンドボード (#350) 用 Q&A スレッド。詳細: docs/status-lifecycle.md",
	"Ready":       "人間が実装開始を判定。Poller が runner を起動する。詳細: docs/status-lifecycle.md",
	"In progress": "runner 実行中。bot は touch しない。詳細: docs/status-lifecycle.md",
	"In review":   "PR open 中。bot は PROps として review 駆動。詳細: docs/status-lifecycle.md",
	"Done":        "マージ完了の終端 status。詳細: docs/status-lifecycle.md",
	"Failed":      "PR が merge されず close。bot.retry で Backlog に戻す。詳細: docs/status-lifecycle.md",
}

const getStatusFieldOptionsQuery = `
query SymphonyGetStatusFieldOptions($fieldId: ID!) {
  node(id: $fieldId) {
    ... on ProjectV2SingleSelectField {
      options {
        id
        name
        color
        description
      }
    }
  }
}`

type getStatusFieldOptionsVars struct {
	FieldID string `json:"fieldId"`
}

type getStatusFieldOptionsResp struct {
	Node struct {
		Options []StatusFieldOption `json:"options"`
	} `json:"node"`
}

// GetStatusFieldOptions fetches all options of the given single-select field,
// including their current colors and descriptions.
func (c *Client) GetStatusFieldOptions(ctx context.Context, fieldID string) ([]StatusFieldOption, error) {
	req := &graphql.Request{
		OpName:    "SymphonyGetStatusFieldOptions",
		Query:     getStatusFieldOptionsQuery,
		Variables: getStatusFieldOptionsVars{FieldID: fieldID},
	}
	var raw getStatusFieldOptionsResp
	resp := &graphql.Response{Data: &raw}
	if err := c.gql.MakeRequest(ctx, req, resp); err != nil {
		return nil, fmt.Errorf("GetStatusFieldOptions: %w", err)
	}
	return raw.Node.Options, nil
}

const updateStatusFieldQuery = `
mutation SymphonyUpdateStatusFieldDescriptions($projectId: ID!, $fieldId: ID!, $options: [ProjectV2SingleSelectFieldOptionInput!]!) {
  updateProjectV2Field(input: {
    projectId: $projectId
    fieldId: $fieldId
    singleSelectOptions: $options
  }) {
    projectV2Field {
      ... on ProjectV2SingleSelectField {
        options {
          id
          name
          color
          description
        }
      }
    }
  }
}`

type singleSelectOptionInput struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

type updateStatusFieldVars struct {
	ProjectID string                    `json:"projectId"`
	FieldID   string                    `json:"fieldId"`
	Options   []singleSelectOptionInput `json:"options"`
}

type updateStatusFieldResp struct {
	UpdateProjectV2Field struct {
		ProjectV2Field struct {
			Options []StatusFieldOption `json:"options"`
		} `json:"projectV2Field"`
	} `json:"updateProjectV2Field"`
}

// UpdateStatusFieldOptions replaces all options of the Status single-select
// field. options MUST include every existing option — omitting one deletes it.
// Colors are preserved from the input; only descriptions change.
func (c *Client) UpdateStatusFieldOptions(ctx context.Context, projectID, fieldID string, options []StatusFieldOption) ([]StatusFieldOption, error) {
	inputs := make([]singleSelectOptionInput, len(options))
	for i, o := range options {
		inputs[i] = singleSelectOptionInput{
			ID: o.ID, Name: o.Name, Color: o.Color, Description: o.Description,
		}
	}
	req := &graphql.Request{
		OpName: "SymphonyUpdateStatusFieldDescriptions",
		Query:  updateStatusFieldQuery,
		Variables: updateStatusFieldVars{
			ProjectID: projectID,
			FieldID:   fieldID,
			Options:   inputs,
		},
	}
	var raw updateStatusFieldResp
	resp := &graphql.Response{Data: &raw}
	if err := c.gql.MakeRequest(ctx, req, resp); err != nil {
		return nil, fmt.Errorf("UpdateStatusFieldOptions: %w", err)
	}
	return raw.UpdateProjectV2Field.ProjectV2Field.Options, nil
}
