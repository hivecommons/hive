package client

import (
	"context"
	"fmt"
	"net/url"
)

// Per-agent controls beyond pause/resume, model and kick (hivecommons/hive#23375):
// restart, reset restarts, reasoning effort, backend switch and pin/unpin. Each
// is the endpoint the web dashboard's agent card calls, with the same path and
// no request body (static/index.html restartAgent, resetRestarts, switchEffort,
// switchCli, togglePin). All six are owner-only (requireOwnerRole in
// pkg/dashboard/api_agent_control.go), so a non-owner gets an APIError with 403;
// use IsForbidden to tell it apart.

// Pin dimensions accepted by POST /api/pin/{agent}/{dimension} and its unpin
// twin (handlePin rejects anything else with 400).
const (
	PinDimensionCLI   = "cli"
	PinDimensionModel = "model"
)

// EffortDefault is the {effort} path value that clears an agent's stored
// reasoning effort back to its backend's own default. A path segment cannot be
// empty, so handleEffortSet maps this word to "".
const EffortDefault = "default"

// AgentSettings is the part of one agent's GET /api/status entry
// (dashboard.FrontendAgent, pkg/dashboard/server.go) that the controls act on:
// what it runs, at which effort, what is pinned and how often it restarted.
//
// It is read from /api/status rather than /api/agents because the pins, the
// effective backend after a runtime switch, and the restart count are runtime
// state that only the status document carries.
type AgentSettings struct {
	Name string `json:"name"`
	// CLI is the backend the agent runs on now, including a runtime switch.
	CLI   string `json:"cli"`
	Model string `json:"model"`
	// ReasoningEffort is empty when the backend's own default applies.
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	PinnedCli       bool   `json:"pinnedCli"`
	PinnedModel     bool   `json:"pinnedModel"`
	// PinnedBoth is the legacy whole-agent pin; the web card treats it as
	// both dimensions pinned.
	PinnedBoth bool `json:"pinnedBoth"`
	// Restarts is the supervisor's restart count for the agent.
	Restarts int `json:"restarts"`
}

// BackendPinned reports whether the governor is held off the agent's backend,
// the same test the web card's CLI pin icon uses.
func (s AgentSettings) BackendPinned() bool { return s.PinnedBoth || s.PinnedCli }

// ModelPinned reports whether the governor is held off the agent's model.
func (s AgentSettings) ModelPinned() bool { return s.PinnedBoth || s.PinnedModel }

// agentSettingsDoc is the slice of /api/status this file decodes.
type agentSettingsDoc struct {
	Agents []AgentSettings `json:"agents"`
}

// AgentSettings reads one agent's current settings from GET /api/status. An
// agent the status document does not list is an error, never a zero value a
// caller could mistake for "unpinned, default effort".
func (c *Client) AgentSettings(ctx context.Context, agent string) (AgentSettings, error) {
	if agent == "" {
		return AgentSettings{}, fmt.Errorf("GET /api/status: agent name is required")
	}
	var doc agentSettingsDoc
	if err := c.getJSON(ctx, "/api/status", &doc); err != nil {
		return AgentSettings{}, err
	}
	for _, a := range doc.Agents {
		if a.Name == agent {
			return a, nil
		}
	}
	return AgentSettings{}, fmt.Errorf("agent %q is not in the hive's status", agent)
}

// BackendCatalogEntry is one entry of GET /api/config/backends
// (handleBackends, pkg/dashboard/api_models.go), reduced to the reasoning-effort
// levels the web dashboard reads for its effort dropdown.
type BackendCatalogEntry struct {
	ID string `json:"id"`
	// ReasoningEfforts maps a model id to the levels it accepts, for backends
	// whose effort belongs to the model (omp, copilot, litellm).
	ReasoningEfforts map[string][]string `json:"reasoning_efforts,omitempty"`
	// DefaultReasoningEfforts maps a model id to the effort it advertises as
	// its own default. It only labels the "default" choice.
	DefaultReasoningEfforts map[string]string `json:"default_reasoning_efforts,omitempty"`
}

// BackendCatalog reads GET /api/config/backends.
func (c *Client) BackendCatalog(ctx context.Context) ([]BackendCatalogEntry, error) {
	var entries []BackendCatalogEntry
	if err := c.getJSON(ctx, "/api/config/backends", &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// gatewayListDoc is GET /api/config/governor/gateways reduced to the names.
type gatewayListDoc struct {
	Gateways []struct {
		Name string `json:"name"`
	} `json:"gateways"`
}

// GatewayNames lists the configured model gateways by name. The web dashboard
// offers each one as a backend an agent can switch to (fetchConfiguredGateways).
func (c *Client) GatewayNames(ctx context.Context) ([]string, error) {
	var doc gatewayListDoc
	if err := c.getJSON(ctx, "/api/config/governor/gateways", &doc); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(doc.Gateways))
	for _, g := range doc.Gateways {
		if g.Name != "" {
			names = append(names, g.Name)
		}
	}
	return names, nil
}

// AgentControlResult is the response shared by the six control writes. Each
// handler sets a subset of these fields; the rest stay zero.
type AgentControlResult struct {
	OK     bool   `json:"ok"`
	Status string `json:"status"`
	// Agent is the name the server resolved and acted on.
	Agent string `json:"agent"`

	// Backend is set by the backend switch.
	Backend string `json:"backend,omitempty"`
	// ReasoningEffort is set by the effort write; empty means cleared.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// Dimension and Value are set by pin and unpin.
	Dimension string `json:"dimension,omitempty"`
	Value     string `json:"value,omitempty"`

	// Applied is false when a backend switch was saved for an agent that is
	// not running, so no session restarted; Message then says when it
	// applies. Absent (nil) on every other response.
	Applied *bool  `json:"applied,omitempty"`
	Message string `json:"message,omitempty"`
	// Warning reports a model id the server rewrote for the new backend.
	Warning string `json:"warning,omitempty"`

	// KickCancelled reports that a restart cancelled a kick still being
	// delivered (#7363): it is not replayed into the new session.
	KickCancelled bool `json:"kickCancelled,omitempty"`
}

// SavedNotApplied reports a change the server stored without restarting a
// session, because the agent is not running.
func (r AgentControlResult) SavedNotApplied() bool { return r.Applied != nil && !*r.Applied }

// RestartAgent kills the agent's session so the supervisor starts a fresh one,
// via POST /api/restart/{agent}.
func (c *Client) RestartAgent(ctx context.Context, agent string) (AgentControlResult, error) {
	return c.agentControl(ctx, "/api/restart/", agent)
}

// ResetAgentRestarts zeroes the agent's restart counter, via
// POST /api/reset-restarts/{agent}.
func (c *Client) ResetAgentRestarts(ctx context.Context, agent string) (AgentControlResult, error) {
	return c.agentControl(ctx, "/api/reset-restarts/", agent)
}

// SetAgentReasoningEffort stores the agent's reasoning effort and restarts its
// session, via POST /api/effort/{agent}/{effort}. An empty effort is sent as
// EffortDefault, which clears it. The server validates the level against the
// agent's backend and model and answers 400 for one they do not accept.
func (c *Client) SetAgentReasoningEffort(ctx context.Context, agent, effort string) (AgentControlResult, error) {
	if effort == "" {
		effort = EffortDefault
	}
	return c.agentControl(ctx, "/api/effort/", agent, effort)
}

// SwitchAgentBackend moves the agent to another backend (a CLI, an inference
// backend or a configured gateway), via POST /api/switch/{agent}/{backend}.
func (c *Client) SwitchAgentBackend(ctx context.Context, agent, backend string) (AgentControlResult, error) {
	if backend == "" {
		return AgentControlResult{}, fmt.Errorf("POST /api/switch/: backend is required")
	}
	return c.agentControl(ctx, "/api/switch/", agent, backend)
}

// PinAgent pins one dimension (PinDimensionCLI or PinDimensionModel) at its
// current value, via POST /api/pin/{agent}/{dimension}. No body is sent, so the
// server pins what the agent runs now, as the web card does.
func (c *Client) PinAgent(ctx context.Context, agent, dimension string) (AgentControlResult, error) {
	return c.agentControl(ctx, "/api/pin/", agent, dimension)
}

// UnpinAgent releases one pinned dimension, via
// POST /api/unpin/{agent}/{dimension}.
func (c *Client) UnpinAgent(ctx context.Context, agent, dimension string) (AgentControlResult, error) {
	return c.agentControl(ctx, "/api/unpin/", agent, dimension)
}

// agentControl POSTs prefix + agent [+ "/" + arg] with no body. Every segment
// is path-escaped, for the reason agentAction gives.
func (c *Client) agentControl(ctx context.Context, prefix, agent string, args ...string) (AgentControlResult, error) {
	if agent == "" {
		return AgentControlResult{}, fmt.Errorf("POST %s: agent name is required", prefix)
	}
	path := prefix + url.PathEscape(agent)
	for _, arg := range args {
		if arg == "" {
			return AgentControlResult{}, fmt.Errorf("POST %s: empty path parameter", prefix)
		}
		path += "/" + url.PathEscape(arg)
	}
	var result AgentControlResult
	if err := c.postJSON(ctx, path, nil, &result); err != nil {
		return AgentControlResult{}, err
	}
	return result, nil
}
