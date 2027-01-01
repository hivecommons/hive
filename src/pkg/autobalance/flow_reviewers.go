package autobalance

import (
	"fmt"
	"strconv"
	"time"
)

// Reviewer capacity, the last lever of the Flow panel's plan step 3
// (hivecommons/hive#28692): "when review is the limit and pull requests wait
// with no verdict while every reviewer is busy, one more on the existing
// autoscale maximum; one fewer when none wait. Only with its own switch on."
// The rule is pure and lives here beside AdviseFlow; applying it is Auto's,
// in the dashboard, and only with governor.flow_balance.bounds.reviewers on.

// FlowReviewersMode marks a Change that moves reviewer capacity rather than
// a producer's cadence: Agent is the reviewer lane's base agent and From and
// To are the most reviewers the lane may run, before and after.
const FlowReviewersMode = "reviewers"

// FlowReviewers is what the reviewer rule reads: the reviewer autoscaler's
// state and what Auto has already added above the owner's maximum.
type FlowReviewers struct {
	// Lane is the reviewer lane's base agent. Empty while the reviewer
	// autoscaler is off: there is then no maximum to move.
	Lane string
	// Max is the most reviewers the lane may run now, Added included; Cap is
	// the most it can ever run (the replica cap).
	Max, Cap int
	// Added is how many of Max Auto added; only those are taken back.
	Added int
	// Running is how many reviewers the lane runs now, and Waiting how many
	// changes wait for a review no reviewer has taken.
	Running, Waiting int
	// LastChange is when reviewer capacity last moved, by Auto or an undo.
	LastChange time.Time
}

// AdviseFlowReviewers says whether to move reviewer capacity one step, and
// returns nil when not. Every hold the advice has stops it too — but the
// cool-down it keeps is its own (the same wait, from the last change of
// reviewer capacity): a producer's cadence change says nothing about whether
// the reviewers keep up, and the two levers would otherwise starve each
// other.
//
//	review is the limit, changes wait, every reviewer the lane may run runs,
//	and the lane is below the cap                       -> one more
//	no change waits, and Auto added some                -> one fewer
//	anything else                                       -> nothing
func AdviseFlowReviewers(r FlowReadings, t FlowTargets, rv FlowReviewers) *Change {
	if rv.Lane == "" || rv.Max <= 0 {
		return nil
	}
	held := r
	held.LastChange = time.Time{}
	if _, ok := flowHeld(held); ok {
		return nil
	}
	if !rv.LastChange.IsZero() && r.Now.Before(rv.LastChange.Add(r.cooldown())) {
		return nil
	}
	step := func(to int, reason string) *Change {
		return &Change{Agent: rv.Lane, Mode: FlowReviewersMode, From: strconv.Itoa(rv.Max), To: strconv.Itoa(to), Reason: reason}
	}
	limit := flowLimit(r, t)
	switch {
	case limit != nil && limit.Stage == FlowLimitReview && rv.Waiting > 0 && rv.Running >= rv.Max && rv.Max < rv.Cap:
		return step(rv.Max+1, fmt.Sprintf("Review is the limit: %s for a reviewer and all %d reviewers are running.", flowCount(rv.Waiting, "change waits", "changes wait"), rv.Running))
	case rv.Waiting == 0 && rv.Added > 0 && rv.Max > 1:
		return step(rv.Max-1, "No change waits for a reviewer, so one reviewer the hive added goes back.")
	}
	return nil
}
