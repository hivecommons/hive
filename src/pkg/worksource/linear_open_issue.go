package worksource

import (
	"context"
	"encoding/json"
	"fmt"
)

const linearOpenIssueQuery = `query($key: String!, $title: String!, $marker: String!) {
  issues(filter: {
    team: { key: { eq: $key } }, title: { eq: $title },
    description: { contains: $marker }, state: { type: { nin: ["completed", "canceled"] } }
  }, first: 1) { nodes { id identifier number url title } }
}`

// FindOpenIssue looks up a team issue by exact title and a caller-supplied
// body marker, so callers sharing a Linear team do not reuse each other's work.
func (s *LinearSource) FindOpenIssue(ctx context.Context, teamKey, title, marker string) (*LinearCreatedIssue, error) {
	raw, err := linearGraphQL(ctx, s.client, s.cfg.BaseURL, s.cfg.APIKey, linearOpenIssueQuery,
		map[string]any{"key": teamKey, "title": title, "marker": marker})
	if err != nil {
		return nil, fmt.Errorf("linear: find matching open issue: %w", err)
	}
	var response struct {
		Data struct {
			Issues *struct {
				Nodes []LinearCreatedIssue `json:"nodes"`
			} `json:"issues"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("linear: decode matching open issue: %w", err)
	}
	if response.Data.Issues == nil || response.Data.Issues.Nodes == nil {
		return nil, fmt.Errorf("linear: missing issue lookup results")
	}
	if len(response.Data.Issues.Nodes) == 0 {
		return nil, nil
	}
	issue := &response.Data.Issues.Nodes[0]
	if issue.Number <= 0 || issue.Identifier == "" || issue.URL == "" {
		return nil, fmt.Errorf("linear: matching open issue has no usable identity")
	}
	return issue, nil
}
