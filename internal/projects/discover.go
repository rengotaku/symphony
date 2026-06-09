package projects

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// DiscoveredProject holds the IDs needed to work with a GitHub Projects v2 project.
type DiscoveredProject struct {
	ProjectID     string
	StatusFieldID string
	StatusOptions []StatusOption
}

// StatusOption represents one option in a single-select Status field.
type StatusOption struct {
	ID   string
	Name string
}

// DiscoverProject fetches a project's IDs from its URL.
// Supported URL formats:
//   - https://github.com/orgs/<owner>/projects/<number>[/...]
//   - https://github.com/users/<owner>/projects/<number>[/...]
//
// URL normalization (trailing slash, query string, fragment) is handled automatically.
func (c *Client) DiscoverProject(ctx context.Context, projectURL string) (*DiscoveredProject, error) {
	ownerType, owner, number, err := parseProjectURL(projectURL)
	if err != nil {
		return nil, fmt.Errorf("DiscoverProject: %w", err)
	}

	switch ownerType {
	case "orgs":
		return c.discoverOrgProject(ctx, owner, number)
	case "users":
		return c.discoverUserProject(ctx, owner, number)
	default:
		return nil, fmt.Errorf("DiscoverProject: unsupported owner type %q", ownerType)
	}
}

func (c *Client) discoverOrgProject(ctx context.Context, owner string, number int) (*DiscoveredProject, error) {
	resp, err := DiscoverOrgProject(ctx, c.gql, owner, number)
	if err != nil {
		return nil, fmt.Errorf("DiscoverOrgProject(%s, %d): %w", owner, number, err)
	}
	proj := resp.Organization.ProjectV2
	if proj.Id == "" {
		return nil, fmt.Errorf("project not found for org %q number %d", owner, number)
	}
	field, ok := proj.Field.(*DiscoverOrgProjectOrganizationProjectV2FieldProjectV2SingleSelectField)
	if !ok || field == nil {
		return nil, fmt.Errorf("project %q has no Status single-select field", proj.Id)
	}
	opts := make([]StatusOption, len(field.Options))
	for i, o := range field.Options {
		opts[i] = StatusOption{ID: o.Id, Name: o.Name}
	}
	return &DiscoveredProject{
		ProjectID:     proj.Id,
		StatusFieldID: field.Id,
		StatusOptions: opts,
	}, nil
}

func (c *Client) discoverUserProject(ctx context.Context, owner string, number int) (*DiscoveredProject, error) {
	resp, err := DiscoverUserProject(ctx, c.gql, owner, number)
	if err != nil {
		return nil, fmt.Errorf("DiscoverUserProject(%s, %d): %w", owner, number, err)
	}
	proj := resp.User.ProjectV2
	if proj.Id == "" {
		return nil, fmt.Errorf("project not found for user %q number %d", owner, number)
	}
	field, ok := proj.Field.(*DiscoverUserProjectUserProjectV2FieldProjectV2SingleSelectField)
	if !ok || field == nil {
		return nil, fmt.Errorf("project %q has no Status single-select field", proj.Id)
	}
	opts := make([]StatusOption, len(field.Options))
	for i, o := range field.Options {
		opts[i] = StatusOption{ID: o.Id, Name: o.Name}
	}
	return &DiscoveredProject{
		ProjectID:     proj.Id,
		StatusFieldID: field.Id,
		StatusOptions: opts,
	}, nil
}

// parseProjectURL parses a GitHub Project URL and returns the owner type ("orgs" or "users"),
// owner login, and project number.
//
// Accepted formats:
//
//	https://github.com/orgs/<owner>/projects/<number>[/...]
//	https://github.com/users/<owner>/projects/<number>[/...]
//
// Trailing slashes, query strings, and fragments are ignored.
func parseProjectURL(rawURL string) (ownerType, owner string, number int, err error) {
	u, parseErr := url.Parse(rawURL)
	if parseErr != nil {
		return "", "", 0, fmt.Errorf("invalid URL %q: %w", rawURL, parseErr)
	}

	if u.Scheme == "" || u.Host == "" {
		return "", "", 0, fmt.Errorf("invalid URL %q: missing scheme or host", rawURL)
	}

	if !strings.EqualFold(u.Host, "github.com") {
		return "", "", 0, fmt.Errorf("unsupported host %q: only github.com is supported", u.Host)
	}

	// Clean the path: remove query, fragment, and trailing slashes.
	path := strings.TrimRight(u.Path, "/")

	// Expected path prefix: /<ownerType>/<owner>/projects/<number>
	// Split into segments, filtering empty strings.
	rawSegments := strings.Split(path, "/")
	segments := make([]string, 0, len(rawSegments))
	for _, s := range rawSegments {
		if s != "" {
			segments = append(segments, s)
		}
	}

	// Minimum: ["orgs|users", "<owner>", "projects", "<number>"]
	if len(segments) < 4 {
		return "", "", 0, fmt.Errorf("URL %q: expected path /<orgs|users>/<owner>/projects/<number>", rawURL)
	}

	ownerTypeSeg := strings.ToLower(segments[0])
	if ownerTypeSeg != "orgs" && ownerTypeSeg != "users" {
		return "", "", 0, fmt.Errorf("URL %q: expected 'orgs' or 'users' as first path segment, got %q", rawURL, segments[0])
	}
	if !strings.EqualFold(segments[2], "projects") {
		return "", "", 0, fmt.Errorf("URL %q: expected 'projects' as third path segment, got %q", rawURL, segments[2])
	}

	num, convErr := strconv.Atoi(segments[3])
	if convErr != nil {
		return "", "", 0, fmt.Errorf("URL %q: project number %q is not an integer", rawURL, segments[3])
	}

	return ownerTypeSeg, segments[1], num, nil
}
