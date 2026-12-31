package client

import "context"

// Agent is one entry from GET /api/agents.
//
// Fields are transcribed from the dashboard handler, pkg/dashboard/api_agents.go
// (handleAgentsList / agentListEntry) — the authoritative source; nothing here
// is invented or guessed from the live response. dashboard/openapi.json
// documents /api/agents too (kubestellar/hive#5023 widened it from 32
// documented operations to 255 paths), but its response schema lags the
// handler: it still lists only the identity fields, not pauseOwner/repos/
// watchedRepos (schema drift tracked by #28740).
//
// Two things the design doc's contract table implied this struct might need —
// a "last activity" timestamp and a running/paused/idle status string — are
// NOT part of this payload. handleAgentsList sets Name, ID, DisplayName,
// Enabled, Managed, Backend, Model, PauseOwner, Repos and WatchedRepos;
// activity and live state live elsewhere (e.g. /api/status), not here. A
// future task that needs those fields renders from a different endpoint
// rather than this struct inventing fields outside the handler's payload.
type Agent struct {
	// Name is the agent's config key — what hivectl and the dashboard use to
	// address it in every other endpoint (/api/pause/{name}, /api/kick/{name},
	// /api/config/agent/{name}, ...).
	Name string `json:"name"`

	// ID is the agent's stable identifier, distinct from Name (agentListEntry.ID
	// is populated from cfg.ID, not derived from the map key).
	ID string `json:"id"`

	// DisplayName is the human-facing label. The handler falls back to Name
	// when the config has none, but still marshals it with `omitempty` — so an
	// agent whose config carries no display name at all can (in principle)
	// arrive as an empty string on the wire; callers should fall back to Name
	// exactly as the handler does when this is empty.
	DisplayName string `json:"displayName,omitempty"`

	// Enabled reports whether the agent is turned on in config.
	Enabled bool `json:"enabled"`

	// Managed is true for CRUD-created agents, false for base/pack-defined
	// agents — the latter cannot be deleted (see handleAgentDelete).
	Managed bool `json:"managed"`

	// Backend is the agent's configured backend, e.g. "claude", "copilot",
	// "codex".
	Backend string `json:"backend"`

	// Model is the agent's configured model.
	Model string `json:"model"`

	// PauseOwner is an ownership claim on the agent's pause/run state, not a
	// "paused by" label: the dashboard stamps it "operator"
	// (config.FieldOwnerOperator) when an operator creates the agent by hand
	// or explicitly resumes it, and never clears it, so a running
	// operator-created agent still carries pauseOwner "operator". Empty means
	// no operator claim (pack-created agents). Whether the agent is actually
	// paused is /api/status's answer, not this field's.
	PauseOwner string `json:"pauseOwner,omitempty"`

	// Repos is the agent's declared repository scope and WatchedRepos that
	// scope intersected with project.repos (dashboard agentListEntry, #6204).
	// Both are absent for an unscoped agent.
	Repos        []string `json:"repos,omitempty"`
	WatchedRepos []string `json:"watchedRepos,omitempty"`
}

// Agents lists every configured agent (managed and pack-defined) with its
// core identity and current backend/model, from GET /api/agents.
func (c *Client) Agents(ctx context.Context) ([]Agent, error) {
	var agents []Agent
	if err := c.getJSON(ctx, "/api/agents", &agents); err != nil {
		return nil, err
	}
	return agents, nil
}
