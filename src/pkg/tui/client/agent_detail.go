package client

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

// AgentPaneLines is how many lines of an agent's terminal the detail view asks
// GET /api/pane/{agent} for. The handler defaults to 100 and caps at 1000; a
// terminal shows far fewer, so this is a tail with room to spare rather than
// the web dashboard's scrollback.
const AgentPaneLines = 200

// PaneOutput is the response of GET /api/pane/{agent}: the tail of the agent's
// terminal, already token-redacted by the handler (handlePane,
// pkg/dashboard/api.go).
type PaneOutput struct {
	// Agent is the name the server resolved the path value to.
	Agent string   `json:"agent"`
	Lines []string `json:"lines"`
	Count int      `json:"count"`
}

// KickOutcome is one kick as GET /api/kick-outcomes shows it
// (kickoutcome.View, and the detail fields of kickoutcome.Detail that a
// one-line row has room for). Summary is the line every role may see; the
// other fields are present only for owner and read-write roles.
type KickOutcome struct {
	ID      string    `json:"id"`
	Agent   string    `json:"agent"`
	Kind    string    `json:"kind"`
	Summary string    `json:"summary"`
	At      time.Time `json:"at"`

	TriggerKind string `json:"trigger_kind,omitempty"`
	PRNumber    int    `json:"pr_number,omitempty"`
	RefusalCode string `json:"refusal_code,omitempty"`
}

// AgentKickOutcomes is the response of GET /api/kick-outcomes?agent={agent}
// (handleKickOutcomes, pkg/dashboard/api_kick_outcomes.go). With Detail the
// server lists the agent's recent kicks in Kicks, newest first; without it a
// read-only caller gets only Latest, which is nil when the agent has no kick
// on record.
type AgentKickOutcomes struct {
	Detail bool          `json:"detail"`
	Agent  string        `json:"agent"`
	Kicks  []KickOutcome `json:"kicks"`
	Latest *KickOutcome  `json:"latest,omitempty"`
}

// Outcomes returns the kicks this response carries, newest first: the detail
// list, or the single latest summary a read-only caller is allowed. Empty means
// the agent has no kick on record, not that the read failed.
func (o AgentKickOutcomes) Outcomes() []KickOutcome {
	if o.Detail {
		return o.Kicks
	}
	if o.Latest != nil {
		return []KickOutcome{*o.Latest}
	}
	return nil
}

// AgentPane reads the tail of one agent's terminal via GET /api/pane/{agent}.
// The handler answers 404 when the agent is unknown or has no session to read.
func (c *Client) AgentPane(ctx context.Context, agent string) (PaneOutput, error) {
	const prefix = "/api/pane/"
	if agent == "" {
		return PaneOutput{}, fmt.Errorf("GET %s: agent name is required", prefix)
	}
	path := prefix + url.PathEscape(agent) + "?lines=" + strconv.Itoa(AgentPaneLines)
	var out PaneOutput
	if err := c.getJSON(ctx, path, &out); err != nil {
		return PaneOutput{}, err
	}
	return out, nil
}

// AgentKickOutcomes reads one agent's recent kick outcomes via
// GET /api/kick-outcomes?agent={agent}. The filter is the server's, so no
// other agent's kicks are ever returned. A hive without the outcome record
// answers 503.
func (c *Client) AgentKickOutcomes(ctx context.Context, agent string) (AgentKickOutcomes, error) {
	const prefix = "/api/kick-outcomes"
	if agent == "" {
		return AgentKickOutcomes{}, fmt.Errorf("GET %s: agent name is required", prefix)
	}
	var out AgentKickOutcomes
	if err := c.getJSON(ctx, prefix+"?agent="+url.QueryEscape(agent), &out); err != nil {
		return AgentKickOutcomes{}, err
	}
	return out, nil
}
