package client

import (
	"context"
	"fmt"
)

// ContributorTask is the slice of a contributor's in-flight assignment the TUI
// renders. It mirrors the identifying fields of dashboard.WSTaskAssign
// (src/pkg/dashboard/contribute_ws.go); everything else on that object is
// dispatch detail the read-only roster does not show.
type ContributorTask struct {
	TaskID string `json:"task_id"`
	Kind   string `json:"kind"`
	Stage  string `json:"stage,omitempty"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
}

// Contributor is one row of GET /api/contributors.
//
// The fields are transcribed from dashboard.ContributorProfile
// (src/pkg/dashboard/contribute_profiles.go) as handleContributorsList fills
// it, which is a superset of what dashboard/openapi.json documents
// (contributor_id, github_username, trust_tier, active). Credentials are
// blanked by the server before the response is written and are not modeled.
//
// ID is the row's identity. GitHubUsername is a display name: two relay
// registrations can share one login, and the roster must keep them as two
// rows rather than folding them together.
type Contributor struct {
	ID             string `json:"contributor_id"`
	GitHubUsername string `json:"github_username"`
	TrustTier      string `json:"trust_tier"`

	// Active is a live relay connection; Online is the presence tracker's
	// heartbeat verdict. The server sends both on the list response only.
	Active   bool `json:"active"`
	Online   bool `json:"online"`
	Sessions int  `json:"sessions"`

	LastActive  string            `json:"last_active,omitempty"`
	CLIBackend  string            `json:"cli_backend,omitempty"`
	Model       string            `json:"model,omitempty"`
	CurrentTask *ContributorTask  `json:"current_task,omitempty"`
	ActiveTasks []ContributorTask `json:"active_tasks,omitempty"`
}

// contributorsEnvelope is the wire wrapper. The list is a pointer so a body
// that lacks the key entirely can be told apart from an empty roster.
type contributorsEnvelope struct {
	Contributors *[]Contributor `json:"contributors"`
}

// Contributors returns the hive's contributor roster from GET /api/contributors
// in the order the server sent it.
//
// A successful read of an empty roster returns a non-nil empty slice. A body
// without a `contributors` list is an error, not an empty roster: the TUI must
// never tell an operator "no contributors" because a response could not be
// understood.
func (c *Client) Contributors(ctx context.Context) ([]Contributor, error) {
	var env contributorsEnvelope
	if err := c.getJSON(ctx, "/api/contributors", &env); err != nil {
		return nil, err
	}
	if env.Contributors == nil {
		return nil, fmt.Errorf("GET /api/contributors: response has no contributors list")
	}
	out := *env.Contributors
	if out == nil {
		out = []Contributor{}
	}
	return out, nil
}
