package github

import "time"

// Agent actions the relay performed on an agent's behalf (hivecommons/hive#18916).
//
// The per-kick outcome record needs to know what a kick came to. The relay is
// where an agent's GitHub writes happen, so it tells one observer, with ids
// only: which agent, what kind of write, where. The hook is told after the
// write succeeded; a failed or denied request is never reported.

// Agent action kinds.
const (
	AgentActionPush          = "push"
	AgentActionComment       = "comment"
	AgentActionReview        = "review"
	AgentActionLabel         = "label"
	AgentActionClaim         = "claim"
	AgentActionClose         = "close"
	AgentActionRequestReview = "request_review"
	AgentActionEditPR        = "edit_pr"
	AgentActionIssueCreate   = "issue"
)

// AgentAction is one write the relay made for an agent.
type AgentAction struct {
	Agent  string
	Kind   string
	Repo   string
	Number int
	Branch string
	SHA    string
	At     time.Time
	// NoOp says the request succeeded but wrote nothing new: an issue or
	// comment reused instead of posted, a review request whose reviewers
	// were all already pending, a label or PR edit that named nothing. It
	// still counts as agent activity, never as an action the agent took.
	NoOp bool
}

// AgentActionHook is told of each AgentAction.
type AgentActionHook func(AgentAction)

// SetAgentActionHook installs (or with nil, removes) the hook. Safe to call
// before or after the watchers start.
func (c *Client) SetAgentActionHook(fn AgentActionHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.agentActionHook.Store(nil)
		return
	}
	c.agentActionHook.Store(&fn)
}

// notifyAgentAction reports a completed write to the installed hook, if any.
func (c *Client) notifyAgentAction(a AgentAction) {
	if c == nil || a.Agent == "" {
		return
	}
	if hook := c.agentActionHook.Load(); hook != nil && *hook != nil {
		(*hook)(a)
	}
}

// notifyAgentActivity maps a completed issue request to an AgentAction and
// notifies the hook. Called for all successful relay writes to drive the
// dashboard's responsive agent-list indicators (hivecommons/hive#22386).
func (c *Client) notifyAgentActivity(req IssueRequest, kind string, resp IssueResponse, at time.Time) {
	if c == nil || req.Agent == "" {
		return
	}
	var actionKind string
	noOp := false
	switch kind {
	case "comment":
		actionKind = AgentActionComment
		noOp = resp.AlreadyExisted
	case "label":
		actionKind = AgentActionLabel
		noOp = len(resp.LabelsAdded)+len(resp.LabelsRemoved) == 0
	case "claim":
		actionKind = AgentActionClaim
	case "close":
		actionKind = AgentActionClose
	case "request_review":
		actionKind = AgentActionRequestReview
		noOp = len(resp.ReviewersRequested)+len(resp.TeamReviewersRequested) == 0
	case "edit_pr":
		actionKind = AgentActionEditPR
		noOp = len(resp.Edited) == 0
	case "issue":
		actionKind = AgentActionIssueCreate
		// A reused or consolidated issue filed nothing. A consolidated
		// finding is usually left as a comment on the twin, but the
		// per-issue comment budget can fold it silently, so it is not
		// reported as a comment either.
		noOp = resp.AlreadyExisted || resp.Consolidated
	default:
		return
	}
	c.notifyAgentAction(AgentAction{
		Agent:  req.Agent,
		Kind:   actionKind,
		Repo:   req.Repo,
		Number: resp.Number,
		At:     at,
		NoOp:   noOp,
	})
}
