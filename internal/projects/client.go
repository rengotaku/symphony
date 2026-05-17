// Package projects wraps the genqlient-generated GitHub Projects v2 GraphQL client.
package projects

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Khan/genqlient/graphql"
)

const githubGraphQLEndpoint = "https://api.github.com/graphql"

// Item represents a GitHub Project v2 item backed by an Issue.
type Item struct {
	ID             string
	URL            string
	NameWithOwner  string
	Number         int
	Title          string
	Body           string
	StatusOptionID string
}

// Client wraps the genqlient GraphQL client for GitHub Projects v2.
type Client struct {
	gql graphql.Client
}

// NewClient creates a Client authenticated with the given token.
func NewClient(token string) *Client {
	return newClientWithEndpoint(token, githubGraphQLEndpoint)
}

// NewClientWithHTTP creates a Client backed by a caller-supplied *http.Client.
// The http.Client is responsible for authentication (e.g. a ghinstallation
// transport that injects a GitHub App installation token). Useful for the
// bot feature, which must call GraphQL as the GitHub App rather than as a
// classic-token user.
func NewClientWithHTTP(hc *http.Client) *Client {
	return &Client{gql: graphql.NewClient(githubGraphQLEndpoint, hc)}
}

func newClientWithEndpoint(token, endpoint string) *Client {
	transport := &authTransport{token: token, base: http.DefaultTransport}
	hc := &http.Client{Transport: transport}
	return &Client{gql: graphql.NewClient(endpoint, hc)}
}

// FetchItems fetches all items in the project, returning those whose Status matches any of the given option IDs.
// Pass nil or empty slice to return all items.
func (c *Client) FetchItems(ctx context.Context, projectID string, filterOptionIDs ...string) ([]Item, error) {
	resp, err := GetProjectItems(ctx, c.gql, projectID)
	if err != nil {
		return nil, fmt.Errorf("GetProjectItems: %w", err)
	}

	proj, ok := resp.Node.(*GetProjectItemsNodeProjectV2)
	if !ok {
		return nil, fmt.Errorf("node is not a ProjectV2")
	}

	filter := make(map[string]bool, len(filterOptionIDs))
	for _, id := range filterOptionIDs {
		filter[id] = true
	}

	var items []Item
	for _, node := range proj.Items.Nodes {
		issue, ok := node.Content.(*GetProjectItemsNodeProjectV2ItemsProjectV2ItemConnectionNodesProjectV2ItemContentIssue)
		if !ok {
			continue
		}

		var optionID string
		if sv, ok := node.FieldValueByName.(*GetProjectItemsNodeProjectV2ItemsProjectV2ItemConnectionNodesProjectV2ItemFieldValueByNameProjectV2ItemFieldSingleSelectValue); ok {
			optionID = sv.OptionId
		}

		if len(filter) > 0 && !filter[optionID] {
			continue
		}

		items = append(items, Item{
			ID:             node.Id,
			URL:            issue.Url,
			NameWithOwner:  issue.Repository.NameWithOwner,
			Number:         issue.Number,
			Title:          issue.Title,
			Body:           issue.Body,
			StatusOptionID: optionID,
		})
	}
	return items, nil
}

// FetchItemStatus returns the current Status option ID for a single project item.
// Returns ("", nil) when the item exists but has no status set.
// Returns an error when the item cannot be found or the API call fails.
func (c *Client) FetchItemStatus(ctx context.Context, projectID, itemID string) (string, error) {
	items, err := c.FetchItems(ctx, projectID)
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if item.ID == itemID {
			return item.StatusOptionID, nil
		}
	}
	return "", fmt.Errorf("item %q not found in project", itemID)
}

// UpdateStatus sets the Status field of an item to the given option ID.
func (c *Client) UpdateStatus(ctx context.Context, projectID, itemID, fieldID, optionID string) error {
	_, err := UpdateItemStatus(ctx, c.gql, projectID, itemID, fieldID, optionID)
	if err != nil {
		return fmt.Errorf("UpdateItemStatus: %w", err)
	}
	return nil
}

// authTransport injects the Authorization header.
type authTransport struct {
	token string
	base  http.RoundTripper
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "bearer "+t.token)
	return t.base.RoundTrip(clone)
}
