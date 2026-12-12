package client

import (
	"context"
	"errors"
)

// Contributor is one roster entry from GET /api/contributors.
//
// The fields are transcribed from dashboard.ContributorProfile
// (src/pkg/dashboard/contribute_profiles.go) as handleContributorsList
// (contribute_admin.go) fills it in: the stored profile plus the live overlay
// it adds per request (online, active, current/active tasks, sessions). Only
// what the TUI's read-only roster renders is modeled; the web dashboard's card
// (static-src/js/contributors.js renderContributors) is the reference for which
// fields an operator reads. Token and registration fields are never modeled,
// even though the handler blanks the secrets before sending.
type Contributor struct {
	// ContributorID is the stable identity of the entry. Two entries may share
	// a GitHubUsername (one person running two relays, or a re-registration),
	// so the ID, not the login, is what tells rows apart.
	ContributorID  string `json:"contributor_id"`
	GitHubUsername string `json:"github_username"`
	TrustTier      string `json:"trust_tier"`

	// Online is presence: a heartbeat inside the hub's presence window.
	// Active is the live hub state: a relay is connected and working. A
	// contributor can be online and idle, so the two are kept separate.
	Online bool `json:"online,omitempty"`
	Active bool `json:"active,omitempty"`

	// Sessions is how many relay sessions the contributor has open.
	Sessions int `json:"sessions,omitempty"`

	CurrentTask *ContributorTask  `json:"current_task,omitempty"`
	ActiveTasks []ContributorTask `json:"active_tasks,omitempty"`

	PreferredRole string `json:"preferred_role,omitempty"`
	CLIBackend    string `json:"cli_backend,omitempty"`
	Model         string `json:"model,omitempty"`

	TasksCompleted int `json:"total_tasks_completed"`
	TasksFailed    int `json:"total_tasks_failed"`

	// LastActive is the server's timestamp string, passed through as sent.
	LastActive string `json:"last_active,omitempty"`
}

// ContributorTask mirrors the dashboard.WSTaskAssign fields the roster shows.
type ContributorTask struct {
	TaskID string `json:"task_id"`
	Kind   string `json:"kind"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
}

// ContributorPool is the roster summary the handler sends alongside the list
// (dashboard.ContributorPoolStatus).
type ContributorPool struct {
	Active         int    `json:"active"`
	Online         int    `json:"online"`
	Registered     int    `json:"registered"`
	PresenceWindow string `json:"presence_window"`
}

// ContributorRoster is the decoded GET /api/contributors response.
type ContributorRoster struct {
	Contributors []Contributor
	// Pool is nil when the server sent no summary.
	Pool *ContributorPool
}

// errContributorRosterMissing is returned when a 200 carries no
// `contributors` array. The handler always sends one (an empty roster is
// `[]`), so its absence means the response is not the roster at all, and
// reporting it as an empty roster would hide that.
var errContributorRosterMissing = errors.New("GET /api/contributors: response has no contributors array")

// Contributors reads the contributor roster from GET /api/contributors.
//
// Entries are returned in server order and are never merged: the roster is
// keyed by contributor ID, and two entries with the same login are two
// entries.
func (c *Client) Contributors(ctx context.Context) (ContributorRoster, error) {
	var wire struct {
		Contributors *[]Contributor   `json:"contributors"`
		Pool         *ContributorPool `json:"contributorPool"`
	}
	if err := c.getJSON(ctx, "/api/contributors", &wire); err != nil {
		return ContributorRoster{}, err
	}
	if wire.Contributors == nil {
		return ContributorRoster{}, errContributorRosterMissing
	}
	roster := ContributorRoster{Contributors: *wire.Contributors, Pool: wire.Pool}
	if roster.Contributors == nil {
		roster.Contributors = []Contributor{}
	}
	return roster, nil
}
