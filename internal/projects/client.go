// Package projects wraps the genqlient-generated GitHub Projects v2 GraphQL client.
package projects

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/Khan/genqlient/graphql"
)

const maxFetchPages = 10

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
	// State is the underlying Issue's state — "OPEN" or "CLOSED" — sourced
	// from the GraphQL `Issue.state` field (#232). Empty for items where
	// the schema row didn't carry an Issue (DraftIssue etc.); treated as
	// open by callers. The string form keeps client.go decoupled from the
	// generated genqlient enum type.
	State string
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

// NewClientWithRateLimitSink creates a Client that records GitHub API rate
// limit headers into sink after each GraphQL response. Pass a nil sink to
// skip recording (equivalent to NewClient).
func NewClientWithRateLimitSink(token string, sink RateLimitSink) *Client {
	var base http.RoundTripper = http.DefaultTransport
	if sink != nil {
		base = &RateLimitCapturingTransport{Base: http.DefaultTransport, Sink: sink}
	}
	transport := &authTransport{token: token, base: base}
	hc := &http.Client{Transport: transport}
	return &Client{gql: graphql.NewClient(githubGraphQLEndpoint, hc)}
}

// FetchItems fetches all items in the project, returning those whose Status matches any of the given option IDs.
// Pass nil or empty slice to return all items.
// Pagination is handled automatically. If the project exceeds maxFetchPages*100 items, a warning is logged
// and the partial result is returned (daemon continues running).
// If a GraphQL error occurs mid-pagination, all partial results are discarded and the error is returned.
func (c *Client) FetchItems(ctx context.Context, projectID string, filterOptionIDs ...string) ([]Item, error) {
	filter := make(map[string]bool, len(filterOptionIDs))
	for _, id := range filterOptionIDs {
		filter[id] = true
	}

	var allItems []Item
	var cursor string

	for page := 0; ; page++ {
		resp, err := GetProjectItems(ctx, c.gql, projectID, cursor)
		if err != nil {
			return nil, fmt.Errorf("GetProjectItems (page %d): %w", page+1, err)
		}

		proj, ok := resp.Node.(*GetProjectItemsNodeProjectV2)
		if !ok {
			return nil, fmt.Errorf("node is not a ProjectV2")
		}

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

			allItems = append(allItems, Item{
				ID:             node.Id,
				URL:            issue.Url,
				NameWithOwner:  issue.Repository.NameWithOwner,
				Number:         issue.Number,
				Title:          issue.Title,
				Body:           issue.Body,
				StatusOptionID: optionID,
				State:          string(issue.State),
			})
		}

		if !proj.Items.PageInfo.HasNextPage {
			break
		}

		if page+1 >= maxFetchPages {
			slog.Warn("FetchItems reached page limit; some items may be missing",
				"projectID", projectID,
				"pageLimit", maxFetchPages,
				"itemsFetched", len(allItems),
			)
			break
		}

		cursor = proj.Items.PageInfo.EndCursor
	}

	return allItems, nil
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
