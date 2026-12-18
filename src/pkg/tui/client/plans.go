package client

import (
	"context"
	"fmt"
	"net/url"
)

// Plan gate kinds. A design gate is Gate 1 (the architect's design waiting on
// the owner); a child gate is one task in a draft plan that the planner tagged
// human_required and that the owner can hand to the agent fleet.
const (
	PlanGateDesign = "design"
	PlanGateChild  = "child"
)

const (
	planStatusDraft         = "draft"
	designStatusRequested   = "requested"
	designStatusNeedsHuman  = "needs_human"
	executionHumanRequired  = "human_required"
	executionAgentSuitable  = "agent_suitable"
	planChildStatusOpen     = "open"
	planChildActionRetag    = "retag"
	planChildApprovedStatus = "approved for agents"
)

// PlanSummary is one row of GET /api/plans (planning.PlanSummary).
type PlanSummary struct {
	EpicID       string `json:"epicId"`
	EpicTitle    string `json:"epicTitle"`
	PlanStatus   string `json:"planStatus"`
	DesignStatus string `json:"designStatus,omitempty"`
	DesignVia    string `json:"designVia,omitempty"`
	RunKey       string `json:"runKey,omitempty"`
	IssueRepo    string `json:"issueRepo,omitempty"`
	IssueNumber  string `json:"issueNumber,omitempty"`
	State        string `json:"state"`
}

// PlanChild is one child of GET /api/plan/{epicID} (planning.PlanChild).
type PlanChild struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Execution string `json:"execution"`
	PlanRef   string `json:"planRef,omitempty"`
	Status    string `json:"status"`
}

// PlanTree is the plan of GET /api/plan/{epicID} (planning.PlanTree).
type PlanTree struct {
	EpicID       string      `json:"epicId"`
	EpicTitle    string      `json:"epicTitle"`
	PlanStatus   string      `json:"planStatus"`
	Approved     bool        `json:"approved"`
	DesignStatus string      `json:"designStatus,omitempty"`
	RunKey       string      `json:"runKey,omitempty"`
	Children     []PlanChild `json:"children"`
}

// PlanGate is one plan design or child gate waiting on the owner.
type PlanGate struct {
	Kind       string
	EpicID     string
	EpicTitle  string
	RunKey     string
	ChildID    string
	ChildTitle string
	ChildRef   string
}

// DesignAwaitingApproval reports whether a design status is one the dashboard
// accepts on POST /api/plan/{epicID}/design/approve.
func DesignAwaitingApproval(status string) bool {
	return status == designStatusRequested || status == designStatusNeedsHuman
}

// ChildAwaitingApproval reports whether child is a child gate of t: an open,
// human_required task in a plan that is still a draft.
func (t PlanTree) ChildAwaitingApproval(child PlanChild) bool {
	return !t.Approved && t.PlanStatus == planStatusDraft &&
		child.Execution == executionHumanRequired &&
		(child.Status == "" || child.Status == planChildStatusOpen)
}

// Child returns the child with id, if the plan holds it.
func (t PlanTree) Child(id string) (PlanChild, bool) {
	for _, child := range t.Children {
		if child.ID == id {
			return child, true
		}
	}
	return PlanChild{}, false
}

// Pending reports whether gate is still waiting on the owner in t. It is the
// re-check made immediately before an approval is sent, so a gate another
// operator already acted on is reported as changed rather than re-approved.
func (t PlanTree) Pending(gate PlanGate) bool {
	switch gate.Kind {
	case PlanGateDesign:
		return DesignAwaitingApproval(t.DesignStatus)
	case PlanGateChild:
		child, ok := t.Child(gate.ChildID)
		return ok && t.ChildAwaitingApproval(child)
	}
	return false
}

// Plans reads GET /api/plans.
func (c *Client) Plans(ctx context.Context) ([]PlanSummary, error) {
	var body struct {
		Plans []PlanSummary `json:"plans"`
	}
	if err := c.getJSON(ctx, "/api/plans", &body); err != nil {
		return nil, err
	}
	return body.Plans, nil
}

// Plan reads GET /api/plan/{epicID}.
func (c *Client) Plan(ctx context.Context, epicID string) (PlanTree, error) {
	if epicID == "" {
		return PlanTree{}, fmt.Errorf("GET /api/plan/{epicID}: plan epic id is required")
	}
	var body struct {
		Plan PlanTree `json:"plan"`
	}
	if err := c.getJSON(ctx, "/api/plan/"+url.PathEscape(epicID), &body); err != nil {
		return PlanTree{}, err
	}
	return body.Plan, nil
}

// PlanGates lists every design and child gate waiting on the owner. Design
// gates come straight from /api/plans; child gates need each draft plan's tree,
// so only draft plans are read.
func (c *Client) PlanGates(ctx context.Context) ([]PlanGate, error) {
	plans, err := c.Plans(ctx)
	if err != nil {
		return nil, err
	}
	var gates []PlanGate
	for _, plan := range plans {
		if DesignAwaitingApproval(plan.DesignStatus) {
			gates = append(gates, PlanGate{Kind: PlanGateDesign, EpicID: plan.EpicID, EpicTitle: plan.EpicTitle, RunKey: plan.RunKey})
		}
		if plan.PlanStatus != planStatusDraft {
			continue
		}
		tree, err := c.Plan(ctx, plan.EpicID)
		if err != nil {
			return nil, err
		}
		for _, child := range tree.Children {
			if !tree.ChildAwaitingApproval(child) {
				continue
			}
			gates = append(gates, PlanGate{
				Kind:       PlanGateChild,
				EpicID:     plan.EpicID,
				EpicTitle:  plan.EpicTitle,
				RunKey:     plan.RunKey,
				ChildID:    child.ID,
				ChildTitle: child.Title,
				ChildRef:   child.PlanRef,
			})
		}
	}
	return gates, nil
}

// ApproveDesign sends POST /api/plan/{epicID}/design/approve.
func (c *Client) ApproveDesign(ctx context.Context, epicID string) (PlanActionResult, error) {
	if epicID == "" {
		return PlanActionResult{}, fmt.Errorf("POST /api/plan/{epicID}/design/approve: plan epic id is required")
	}
	var result PlanActionResult
	path := "/api/plan/" + url.PathEscape(epicID) + "/design/approve"
	if err := c.postJSON(ctx, path, nil, &result); err != nil {
		return PlanActionResult{}, err
	}
	return result, nil
}

// ApproveChild hands a human_required child to the agent fleet: POST
// /api/plan/{epicID}/child/{childID} with {"action":"retag","execution":
// "agent_suitable"}, the same edit the web dashboard's plan review makes.
func (c *Client) ApproveChild(ctx context.Context, epicID, childID string) (PlanActionResult, error) {
	if epicID == "" || childID == "" {
		return PlanActionResult{}, fmt.Errorf("POST /api/plan/{epicID}/child/{childID}: plan epic id and child id are required")
	}
	body := map[string]string{"action": planChildActionRetag, "execution": executionAgentSuitable}
	var result PlanActionResult
	path := "/api/plan/" + url.PathEscape(epicID) + "/child/" + url.PathEscape(childID)
	if err := c.postJSON(ctx, path, body, &result); err != nil {
		return PlanActionResult{}, err
	}
	if result.Status == "" && result.OK {
		result.Status = planChildApprovedStatus
	}
	return result, nil
}
