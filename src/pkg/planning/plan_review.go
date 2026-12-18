package planning

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux/agentparse"
	"github.com/hivecommons/hive/pkg/beads"
)

// This file implements the Phase 2 plan-review gate transitions and readers.
// Phase 1 (decompose.go) drafts a plan (epic plan_status=draft, children tagged
// parent_epic + execution). beads.Store.Ready() withholds a draft epic's
// children. The functions here let a human inspect the plan (PlanTree), edit it
// before approval (RetagChild / RemoveChild), and approve or reject it
// (ApprovePlan / RejectPlan). Approval flips the epic to plan_status=approved,
// which releases the children through Ready().

// PlanChild summarizes one child bead of a plan for the review UI.
type PlanChild struct {
	// ID is the child bead's ID.
	ID string `json:"id"`
	// Title is the child bead's title.
	Title string `json:"title"`
	// Execution is the child's execution tag (agent_suitable / human_required).
	Execution string `json:"execution"`
	// PlanRef is the planner's local task ref (e.g. "T1"), if any.
	PlanRef string `json:"planRef,omitempty"`
	// Status is the child bead's current status.
	Status beads.Status `json:"status"`
	// DependsOn holds the child bead IDs this child depends on. These are the
	// intra-plan dependency edges for the review DAG.
	DependsOn []string `json:"dependsOn,omitempty"`
	// ClaimedBy is who is on the task (MetaClaimedBy), or "" if nobody has
	// claimed it yet (hivecommons/hive#8011).
	ClaimedBy string `json:"claimedBy,omitempty"`
	// PRURL is the pull request carrying the task's work: MetaPRURL when set,
	// else the child's ExternalRef when it is a PR URL (hivecommons/hive#8011).
	PRURL string `json:"prUrl,omitempty"`
	// Repo/RepoRole/Wave describe a multi-repo run participant, when present.
	Repo     string `json:"repo,omitempty"`
	RepoRole string `json:"repoRole,omitempty"`
	Wave     string `json:"wave,omitempty"`
	// Verify is the step's behaviour check (MetaVerify), if the planner gave one.
	Verify string `json:"verify,omitempty"`
	// LandingGap is non-empty when the step is closed but nothing shows it
	// landed: LandingGapNoPR or LandingGapNoVerify (hivecommons/hive#21369).
	LandingGap string `json:"landingGap,omitempty"`
	// RoutedTo is the agent this child was routed to (its bead store holds the
	// claimable copy), or "" when the child has not been routed
	// (hivecommons/hive#24362).
	RoutedTo string `json:"routedTo,omitempty"`
	// RoutedStatus is the routed copy's status in the target store. It is the
	// step's real progress after routing; empty when not routed.
	RoutedStatus beads.Status `json:"routedStatus,omitempty"`
}

// Landing gaps reported on a closed plan step (hivecommons/hive#21369). A step
// closed without a carrying PR may have silently fallen out of the plan; a step
// with a PR but no behaviour check, in a plan where a sibling has one, has only
// been shown to keep outputs consistent, not to change what the system does.
const (
	LandingGapNoPR     = "no_pr"
	LandingGapNoVerify = "no_verify"
)

// removedInPlanReview is the close reason RemoveChild stamps; a step removed
// in review was dropped on purpose and has nothing to land.
const removedInPlanReview = "removed in plan review"

// stepLandingGap reports why a closed plan step cannot be shown to have
// landed, or "" when it is still open, was removed in review, or has nothing
// missing. A missing behaviour check counts only when planUsesVerify: plans
// decomposed before [verify:<check>] existed carry none on any step.
func stepLandingGap(c *beads.Bead, planUsesVerify bool) string {
	if c.Status != beads.StatusDone && c.Status != beads.StatusClosed {
		return ""
	}
	if c.Meta("close_reason") == removedInPlanReview {
		return ""
	}
	if childPRURL(c) == "" {
		return LandingGapNoPR
	}
	if planUsesVerify && strings.TrimSpace(c.Meta(MetaVerify)) == "" {
		return LandingGapNoVerify
	}
	return ""
}

// childPRURL resolves a child's PR link: an explicit pr_url wins; otherwise a
// PR-shaped ExternalRef (".../pull/N") counts, so a bead that was minted from
// or attached to a PR shows it without anyone tagging it.
func childPRURL(c *beads.Bead) string {
	if u := c.Meta(MetaPRURL); u != "" {
		return u
	}
	if strings.Contains(c.ExternalRef, "/pull/") {
		return c.ExternalRef
	}
	return ""
}

// PlanTree is the review view of a decomposed epic: the epic plus its children
// (in creation order) with their execution tags and dependency edges.
type PlanTree struct {
	// EpicID is the epic bead's ID.
	EpicID string `json:"epicId"`
	// EpicTitle is the epic bead's title.
	EpicTitle string `json:"epicTitle"`
	// PlanStatus is the epic's current plan_status ("draft" / "approved"), or
	// "" if the epic was never decomposed.
	PlanStatus string `json:"planStatus"`
	// Approved is true when PlanStatus == PlanStatusApproved.
	Approved bool `json:"approved"`
	// DesignStatus / DesignRevision expose Gate 1 state.
	DesignStatus   string `json:"designStatus,omitempty"`
	DesignRevision int    `json:"designRevision,omitempty"`
	DesignVia      string `json:"designVia,omitempty"`
	RunKey         string `json:"runKey,omitempty"`
	// PendingDecompose / DecomposeFailed / DecomposeAttempts mirror the plan
	// list's queued-vs-stuck state so the review modal can say why a plan has
	// no children yet (hivecommons/hive#8010).
	PendingDecompose  bool `json:"pendingDecompose"`
	DecomposeFailed   bool `json:"decomposeFailed"`
	DecomposeAttempts int  `json:"decomposeAttempts,omitempty"`
	// DecomposeFailedReason mirrors PlanSummary.DecomposeFailedReason.
	DecomposeFailedReason string `json:"decomposeFailedReason,omitempty"`
	// Children are the epic's child beads, in creation order.
	Children []PlanChild `json:"children"`
}

// loadEpic fetches an epic bead and verifies it is of type epic. It is the
// shared guard for the review transitions below.
func loadEpic(store *beads.Store, epicID string) (*beads.Bead, error) {
	if store == nil {
		return nil, fmt.Errorf("planning: store is nil")
	}
	epic, err := store.Get(epicID)
	if err != nil {
		return nil, fmt.Errorf("planning: epic %s not found: %w", epicID, err)
	}
	if epic.Type != beads.TypeEpic {
		return nil, fmt.Errorf("planning: bead %s is type %q, not an epic", epicID, epic.Type)
	}
	return epic, nil
}

// childrenOf returns the child beads of epicID (those tagged parent_epic ==
// epicID), in creation order.
func childrenOf(store *beads.Store, epicID string) []*beads.Bead {
	var out []*beads.Bead
	for _, b := range store.List(beads.ListFilter{}) {
		if b.Meta(MetaParentEpic) == epicID {
			out = append(out, b)
		}
	}
	return out
}

// PlanTree returns the review view of a decomposed epic. It errors if the epic
// does not exist or is not of type epic. An epic that was never decomposed
// returns an empty PlanStatus and no children (not an error).
//
// The whole view is projected in one pass under the store's read lock
// (Store.ReadEach): Get and List hand back the store's live *Bead pointers,
// so reading the epic's metadata off them races any concurrent Update of the
// same epic — a checkpoint payload built for one approver while another
// approver's ApprovePlan rewrites plan_status (hivecommons/hive#10119).
func GetPlanTree(store *beads.Store, epicID string) (*PlanTree, error) {
	if store == nil {
		return nil, fmt.Errorf("planning: store is nil")
	}
	var (
		tree     *PlanTree
		epicType beads.BeadType
		children []PlanChild
		// gaps holds each child's landing gap without and with the plan-wide
		// verify requirement, read under the store lock.
		gaps []struct{ base, withVerify string }
	)
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		switch {
		case b.ID == epicID:
			epicType = b.Type
			status := b.Meta(MetaPlanStatus)
			tree = &PlanTree{
				EpicID:                b.ID,
				EpicTitle:             b.Title,
				PlanStatus:            status,
				Approved:              status == PlanStatusApproved,
				DesignStatus:          DesignStatus(b),
				DesignRevision:        DesignRevision(b),
				DesignVia:             b.Meta(MetaDesignVia),
				RunKey:                b.Meta(MetaRunKey),
				PendingDecompose:      DecomposePending(b),
				DecomposeFailed:       DecomposeStuck(b),
				DecomposeAttempts:     DecomposeAttempts(b),
				DecomposeFailedReason: DecomposeFailedReason(b),
			}
		case b.Meta(MetaParentEpic) == epicID:
			gaps = append(gaps, struct{ base, withVerify string }{stepLandingGap(b, false), stepLandingGap(b, true)})
			children = append(children, PlanChild{
				ID:        b.ID,
				Title:     b.Title,
				Execution: b.Meta(MetaExecution),
				PlanRef:   b.Meta(MetaPlanRef),
				Status:    b.Status,
				DependsOn: append([]string(nil), b.DependsOn...),
				ClaimedBy: b.Meta(MetaClaimedBy),
				PRURL:     childPRURL(b),
				Repo:      b.Meta(MetaPlanRepo),
				RepoRole:  b.Meta(MetaPlanRepoRole),
				Wave:      b.Meta(MetaPlanWave),
				Verify:    b.Meta(MetaVerify),
			})
		}
	})
	if tree == nil {
		return nil, fmt.Errorf("planning: epic %s not found: bead %s not found", epicID, epicID)
	}
	if epicType != beads.TypeEpic {
		return nil, fmt.Errorf("planning: bead %s is type %q, not an epic", epicID, epicType)
	}
	if tree.Approved {
		planUsesVerify := false
		for _, c := range children {
			if strings.TrimSpace(c.Verify) != "" {
				planUsesVerify = true
				break
			}
		}
		for i := range children {
			children[i].LandingGap = gaps[i].base
			if planUsesVerify {
				children[i].LandingGap = gaps[i].withVerify
			}
		}
	}
	tree.Children = children
	return tree, nil
}

// ApprovePlan approves a decomposed epic's plan by setting its plan_status to
// approved, which releases the epic's children through beads.Store.Ready(). It
// errors if the epic does not exist, is not an epic, was never decomposed
// (plan_status unset), or is already approved (so a double-approve is surfaced
// rather than silently succeeding).
func ApprovePlan(store *beads.Store, epicID string) error {
	epic, err := loadEpic(store, epicID)
	if err != nil {
		return err
	}
	switch epic.Meta(MetaPlanStatus) {
	case "":
		return fmt.Errorf("planning: epic %s has no plan to approve (not decomposed)", epicID)
	case PlanStatusApproved:
		return fmt.Errorf("planning: epic %s plan is already approved", epicID)
	}
	if err := store.SetMetadata(epicID, MetaPlanStatus, PlanStatusApproved); err != nil {
		return fmt.Errorf("planning: approving plan for epic %s: %w", epicID, err)
	}
	// An approval is the fresh review a stale_plan hold waits for; leaving
	// the hold in place keeps the run reading waiting_on=human past it
	// (hivecommons/hive#10087).
	if err := clearStalePlanHold(store, epicID); err != nil {
		return fmt.Errorf("planning: clearing stale plan hold on epic %s: %w", epicID, err)
	}
	return nil
}

// RejectPlan returns a plan to draft state (plan_status=draft), re-gating the
// epic's children. It is the inverse of ApprovePlan — used when a reviewer
// approved by mistake or wants to force re-review after editing. It errors if
// the epic does not exist, is not an epic, or was never decomposed.
func RejectPlan(store *beads.Store, epicID string) error {
	epic, err := loadEpic(store, epicID)
	if err != nil {
		return err
	}
	if epic.Meta(MetaPlanStatus) == "" {
		return fmt.Errorf("planning: epic %s has no plan to reject (not decomposed)", epicID)
	}
	if err := store.SetMetadata(epicID, MetaPlanStatus, PlanStatusDraft); err != nil {
		return fmt.Errorf("planning: rejecting plan for epic %s: %w", epicID, err)
	}
	return nil
}

// RetagChild changes a child bead's execution tag before approval. execution
// must be agent_suitable or human_required. It errors if the child does not
// exist, is not a child of epicID, or the execution value is invalid.
func RetagChild(store *beads.Store, epicID, childID, execution string) error {
	switch execution {
	case agentparse.ExecutionAgentSuitable, agentparse.ExecutionHumanRequired:
		// ok
	default:
		return fmt.Errorf("planning: invalid execution %q (want %q or %q)",
			execution, agentparse.ExecutionAgentSuitable, agentparse.ExecutionHumanRequired)
	}
	if err := verifyChild(store, epicID, childID); err != nil {
		return err
	}
	if err := store.SetMetadata(childID, MetaExecution, execution); err != nil {
		return fmt.Errorf("planning: retagging child %s: %w", childID, err)
	}
	return nil
}

// RemoveChild removes a child bead from a plan before approval by closing it.
// The bead is closed rather than deleted so the audit trail (and any dependency
// references from siblings) is preserved. It errors if the child does not exist
// or is not a child of epicID.
func RemoveChild(store *beads.Store, epicID, childID string) error {
	if err := verifyChild(store, epicID, childID); err != nil {
		return err
	}
	if err := store.CloseHiveFiled(childID, removedInPlanReview); err != nil {
		return fmt.Errorf("planning: removing child %s: %w", childID, err)
	}
	return nil
}

// verifyChild confirms childID exists and is tagged parent_epic == epicID.
func verifyChild(store *beads.Store, epicID, childID string) error {
	if store == nil {
		return fmt.Errorf("planning: store is nil")
	}
	child, err := store.Get(childID)
	if err != nil {
		return fmt.Errorf("planning: child %s not found: %w", childID, err)
	}
	if child.Meta(MetaParentEpic) != epicID {
		return fmt.Errorf("planning: bead %s is not a child of epic %s", childID, epicID)
	}
	return nil
}

// GetPlanTreeAcross is GetPlanTree for a dashboard that holds every agent's
// bead store. It augments each child with the state of its routed copy in the
// claimant's store (hivecommons/hive#24362): after routing, the origin child
// stays open in the architect's store, so the review view would otherwise
// never show a plan step being worked or completed. It returns the same error
// as GetPlanTree when no store holds the epic.
func GetPlanTreeAcross(stores map[string]*beads.Store, epicID string) (*PlanTree, error) {
	store, _ := FindEpicStore(stores, epicID)
	if store == nil {
		return nil, fmt.Errorf("planning: epic %s not found in any bead store", epicID)
	}
	tree, err := GetPlanTree(store, epicID)
	if err != nil {
		return nil, err
	}
	// Index routed copies by the origin child they link to. Reads happen under
	// each store's lock; only copied scalars escape the callback.
	statusByOrigin := make(map[string]beads.Status)
	for _, s := range stores {
		if s == nil {
			continue
		}
		s.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
			if originID := b.Meta(MetaOriginBead); originID != "" {
				statusByOrigin[originID] = b.Status
			}
		})
	}
	for i := range tree.Children {
		child := &tree.Children[i]
		if child.RoutedTo == "" {
			if origin, err := store.Get(child.ID); err == nil {
				child.RoutedTo = origin.Meta(MetaRoutedTo)
			}
		}
		if status, ok := statusByOrigin[child.ID]; ok {
			child.RoutedStatus = status
		}
	}
	return tree, nil
}
