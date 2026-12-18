package planning

import (
	"sort"

	"github.com/hivecommons/hive/pkg/beads"
)

// This file implements the plan-LISTING reader behind GET /api/plans: the
// dashboard's plan view needs to enumerate every plan across all bead stores
// before openPlanReview can drill into one, and until now no such reader
// existed — the PLANNING tile could only count plans (BuildPlanning), not name
// them (hivecommons/hive#7537).

// PlanSummary is one row of the dashboard plan list: an epic that has entered
// the planning flow (decomposed, or accepted and queued for the architect).
type PlanSummary struct {
	// EpicID is the epic bead's ID.
	EpicID string `json:"epicId"`
	// EpicTitle is the epic bead's title.
	EpicTitle string `json:"epicTitle"`
	// Agent is the name of the bead store holding the plan (the store key the
	// plan endpoints will locate it in).
	Agent string `json:"agent"`
	// PlanStatus is the epic's plan_status ("draft" / "approved"), or "" for an
	// accepted-but-not-yet-decomposed epic.
	PlanStatus string `json:"planStatus"`
	// PendingDecompose is true while the epic is queued for the architect
	// (children not yet materialized).
	PendingDecompose bool `json:"pendingDecompose"`
	// DecomposeFailed is true when the epic is STUCK, not queued: the architect
	// was kicked DecomposeMaxAttempts times without producing children, or its
	// last kick is older than DecomposeStuckAfter (hivecommons/hive#8010, #8011).
	// A human needs to re-request it.
	DecomposeFailed bool `json:"decomposeFailed"`
	// DecomposeAttempts counts architect kicks so far for a pending epic.
	DecomposeAttempts int `json:"decomposeAttempts,omitempty"`
	// DecomposeFailedReason says why the plan has no children yet (a rejected
	// plan file, or no plan after the attempt cap; hivecommons/hive#25156).
	DecomposeFailedReason string `json:"decomposeFailedReason,omitempty"`
	// DesignStatus/DesignRevision expose Gate 1 state for dashboard review.
	DesignStatus   string `json:"designStatus,omitempty"`
	DesignRevision int    `json:"designRevision,omitempty"`
	DesignVia      string `json:"designVia,omitempty"`
	RunKey         string `json:"runKey,omitempty"`
	// IssueRepo / IssueNumber / IssueURL trace an issue-sourced epic back to its
	// GitHub issue; zero values for bd-created epics.
	IssueRepo   string `json:"issueRepo,omitempty"`
	IssueNumber string `json:"issueNumber,omitempty"`
	IssueURL    string `json:"issueUrl,omitempty"`
	// ChildrenTotal / ChildrenOpen count the plan's child beads and how many of
	// them are still open or in progress. Counts aggregate across stores: a
	// child routed into a claimant's store counts once toward its origin epic.
	ChildrenTotal int `json:"childrenTotal"`
	// ChildrenOpen counts children with status open or in_progress.
	ChildrenOpen int `json:"childrenOpen"`
	// State is the one-word lifecycle bucket the dashboard renders as the
	// issue pill's plan chip (hivecommons/hive#8011): one of the PlanState*
	// constants, derived from the fields above by PlanStateOf.
	State string `json:"state"`
}

// Plan lifecycle buckets, coarse enough for a chip on an issue pill. Ordered
// by how badly a human is needed: stuck and review need one, queued and
// executing are the fleet's, done is finished.
const (
	// PlanStateStuck: the architect exhausted its attempts without producing
	// children; a human must re-request the plan.
	PlanStateStuck = "stuck"
	// PlanStateReview: decomposed, plan_status=draft, waiting for approval.
	PlanStateReview = "review"
	// PlanStateDesign: design is queued or the design kick is pending.
	PlanStateDesign = "design"
	// PlanStateDesignReview: design was posted/requested and is waiting on a human.
	PlanStateDesignReview = "design_review"
	// PlanStateDesignStuck: design revisions are exhausted and need a human.
	PlanStateDesignStuck = "design_stuck"
	// PlanStateQueued: accepted, waiting for the architect to decompose it.
	PlanStateQueued = "queued"
	// PlanStateExecuting: approved with at least one open child.
	PlanStateExecuting = "executing"
	// PlanStateDone: approved and every child is closed.
	PlanStateDone = "done"
)

// PlanStateOf buckets a summary into one PlanState* value. Stuck beats
// queued (same precedence as listOrder), review beats everything but stuck,
// and an approved plan is executing until its last child closes.
func PlanStateOf(p PlanSummary) string {
	switch {
	case p.DesignStatus == DesignStatusNeedsHuman:
		return PlanStateDesignStuck
	case p.DesignStatus == DesignStatusRequested:
		return PlanStateDesignReview
	case p.DesignStatus == DesignStatusQueued:
		return PlanStateDesign
	case p.DecomposeFailed:
		return PlanStateStuck
	case p.PendingDecompose:
		return PlanStateQueued
	case p.PlanStatus == PlanStatusDraft:
		return PlanStateReview
	case p.PlanStatus == PlanStatusApproved && p.ChildrenOpen > 0:
		return PlanStateExecuting
	case p.PlanStatus == PlanStatusApproved:
		return PlanStateDone
	}
	return PlanStateQueued
}

// NeedsHuman reports whether the plan is parked on a person: stuck (someone
// must re-request it) or awaiting review (someone must approve it).
func (p PlanSummary) NeedsHuman() bool {
	return p.State == PlanStateStuck || p.State == PlanStateReview || p.State == PlanStateDesignReview || p.State == PlanStateDesignStuck
}

// listOrder ranks summaries so human-action-required plans surface first:
// drafts awaiting review, then epics queued for the architect, then approved
// (executing) plans.
func listOrder(p PlanSummary) int {
	switch {
	case p.State == PlanStateDesignStuck || p.State == PlanStateDesignReview:
		return 0 // design needs a human
	case p.DecomposeFailed:
		return 0 // stuck — a human must re-request it
	case p.PlanStatus == PlanStatusDraft && !p.PendingDecompose:
		return 0 // decomposed, awaiting human review
	case p.PendingDecompose:
		return 1 // queued for the architect
	default:
		return 2 // approved / executing
	}
}

// planOrigin is one origin (non-routed) child bead's contribution to the plan
// counts, copied out of its store under the read lock.
type planOrigin struct {
	epicID string
	beadID string
	status beads.Status
}

// planCopy is one routed copy's contribution, keyed back to its origin child.
type planCopy struct {
	epicID   string
	originID string
	status   beads.Status
}

// activeStatus reports whether a status means the step still needs work.
func activeStatus(s beads.Status) bool {
	return s == beads.StatusOpen || s == beads.StatusInProgress
}

// ListPlans enumerates every plan across the given bead stores: each epic bead
// that carries a plan_status (set at decompose time, and at mint time for
// issue-sourced epics). The result is ordered drafts-first (see listOrder),
// ties broken by title then ID so the listing is stable across refreshes.
//
// Child counts aggregate ACROSS stores. A plan's children are created in the
// architect's store, but an approved agent-suitable child is routed into its
// claimant's store (MetaOriginBead links the copy to the origin; a routed copy
// carries parent_epic but never counts as its own child). Each origin child is
// counted once, and its EFFECTIVE open state is taken from the routed copy
// when one exists, so a copy that is claimed or closed moves the plan's
// progress without double-counting. An orphaned copy (its origin was culled)
// is counted under its parent_epic so work is never silently lost.
func ListPlans(stores map[string]*beads.Store) []PlanSummary {
	var out []PlanSummary
	var origins []planOrigin
	var copies []planCopy

	for name, store := range stores {
		if store == nil {
			continue
		}
		// Read under the store lock: List hands out live *Bead pointers that
		// a concurrent ApprovePlan/SetMetadata mutates in place.
		store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
			if b.Type == beads.TypeEpic && b.Meta(MetaPlanStatus) != "" {
				out = append(out, PlanSummary{
					EpicID:                b.ID,
					EpicTitle:             b.Title,
					Agent:                 name,
					PlanStatus:            b.Meta(MetaPlanStatus),
					PendingDecompose:      DecomposePending(b),
					DecomposeFailed:       DecomposeStuck(b),
					DecomposeAttempts:     DecomposeAttempts(b),
					DecomposeFailedReason: DecomposeFailedReason(b),
					DesignStatus:          DesignStatus(b),
					DesignRevision:        DesignRevision(b),
					DesignVia:             b.Meta(MetaDesignVia),
					RunKey:                b.Meta(MetaRunKey),
					IssueRepo:             b.Meta(MetaIssueRepo),
					IssueNumber:           b.Meta(MetaIssueNumber),
					IssueURL:              b.Meta(MetaIssueURL),
				})
			}
			epicID := b.Meta(MetaParentEpic)
			if epicID == "" {
				return
			}
			if originID := b.Meta(MetaOriginBead); originID != "" {
				copies = append(copies, planCopy{epicID: epicID, originID: originID, status: b.Status})
				return
			}
			origins = append(origins, planOrigin{epicID: epicID, beadID: b.ID, status: b.Status})
		})
	}

	// routedOpen tracks, per (epic, origin child), whether a routed copy is
	// still active. The origin child's own status stays "open" after routing,
	// so counting the origin alone would freeze the plan at 0/N forever.
	routedSeen := make(map[string]bool, len(copies))
	routedOpen := make(map[string]bool, len(copies))
	for _, c := range copies {
		key := c.epicID + "\x00" + c.originID
		routedSeen[key] = true
		if activeStatus(c.status) {
			routedOpen[key] = true
		}
	}

	total := make(map[string]int)
	open := make(map[string]int)
	originSeen := make(map[string]bool, len(origins))
	for _, o := range origins {
		originSeen[o.epicID+"\x00"+o.beadID] = true
		total[o.epicID]++
		key := o.epicID + "\x00" + o.beadID
		if routedSeen[key] {
			if routedOpen[key] {
				open[o.epicID]++
			}
			continue
		}
		if activeStatus(o.status) {
			open[o.epicID]++
		}
	}
	// Orphan copies: their origin child no longer exists in any store, so they
	// are the only surviving record of that step. Count them once.
	for _, c := range copies {
		if originSeen[c.epicID+"\x00"+c.originID] {
			continue
		}
		total[c.epicID]++
		if activeStatus(c.status) {
			open[c.epicID]++
		}
	}

	for i := range out {
		out[i].ChildrenTotal = total[out[i].EpicID]
		out[i].ChildrenOpen = open[out[i].EpicID]
		out[i].State = PlanStateOf(out[i])
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := listOrder(out[i]), listOrder(out[j]); a != b {
			return a < b
		}
		if out[i].EpicTitle != out[j].EpicTitle {
			return out[i].EpicTitle < out[j].EpicTitle
		}
		return out[i].EpicID < out[j].EpicID
	})
	return out
}
