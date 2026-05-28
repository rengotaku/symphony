package projects

import (
	"context"
	"fmt"

	"github.com/Khan/genqlient/graphql"
)

// addProjectV2ItemMutation adds an issue (or any content node) to a ProjectV2
// by its global node ID and returns the new project item's ID. It is
// intentionally NOT routed through genqlient — the existing queries.graphql is
// scoped to ProjectV2 reads and status updates; regenerating the whole file
// for one mutation would balloon generated.go without any user-facing benefit
// (same rationale as pr.go).
const addProjectV2ItemMutation = `
mutation SymphonyAddProjectV2Item($projectId: ID!, $contentId: ID!) {
  addProjectV2ItemById(input: {projectId: $projectId, contentId: $contentId}) {
    item {
      id
    }
  }
}`

type addProjectV2ItemVariables struct {
	ProjectID string `json:"projectId"`
	ContentID string `json:"contentId"`
}

type addProjectV2ItemResponse struct {
	AddProjectV2ItemById struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	} `json:"addProjectV2ItemById"`
}

// AddIssueToProject adds an issue to a ProjectV2 and immediately sets its
// Status field to statusOptionID. issueNodeID is the GraphQL global node ID
// of the issue (the `node_id` field from GitHub's REST API).
//
// It performs two sequential mutations:
//  1. addProjectV2ItemById  — adds the issue; returns the new project item ID
//  2. updateProjectV2ItemFieldValue — sets Status to statusOptionID
func (c *Client) AddIssueToProject(ctx context.Context, projectID, issueNodeID, fieldID, statusOptionID string) error {
	itemID, err := c.addProjectItem(ctx, projectID, issueNodeID)
	if err != nil {
		return err
	}
	return c.UpdateStatus(ctx, projectID, itemID, fieldID, statusOptionID)
}

// addProjectItem calls addProjectV2ItemById and returns the new project item's
// global node ID. Returns an error when the API call fails or returns an empty
// item ID (which would prevent the follow-up status update from succeeding).
func (c *Client) addProjectItem(ctx context.Context, projectID, contentID string) (string, error) {
	req := &graphql.Request{
		OpName: "SymphonyAddProjectV2Item",
		Query:  addProjectV2ItemMutation,
		Variables: addProjectV2ItemVariables{
			ProjectID: projectID,
			ContentID: contentID,
		},
	}
	var raw addProjectV2ItemResponse
	resp := &graphql.Response{Data: &raw}
	if err := c.gql.MakeRequest(ctx, req, resp); err != nil {
		return "", fmt.Errorf("addProjectV2ItemById: %w", err)
	}
	itemID := raw.AddProjectV2ItemById.Item.ID
	if itemID == "" {
		return "", fmt.Errorf("addProjectV2ItemById returned empty item ID for content %q", contentID)
	}
	return itemID, nil
}
