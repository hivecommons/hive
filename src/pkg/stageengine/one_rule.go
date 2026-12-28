package stageengine

import (
	"sync/atomic"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// The stage engine consults the one rule for asking a person
// (hivecommons/hive#27691, pkg/askpolicy) where it derives a person's stage
// from a lane reason, so a park the rule does not ask about is lifted at its
// source and the row no longer has to say "still parked"
// (hivecommons/hive#27747).

// oneRuleEnforced is decisions.one_rule.mode == enforce, set at boot and on
// every configuration reload. Off, the engine derives stages as it did
// before the rule.
var oneRuleEnforced atomic.Bool

// SetOneRuleEnforced tells the engine whether the one rule is enforced.
func SetOneRuleEnforced(on bool) { oneRuleEnforced.Store(on) }

// OneRuleEnforced reports what SetOneRuleEnforced last said.
func OneRuleEnforced() bool { return oneRuleEnforced.Load() }

// stageParkReason reports whether a lane reason derives the decision stage:
// it is one of stageNeedsHumanReasons and, once the rule is enforced, a
// reason the rule parks a pull request for. A reason that is only ever the
// hive's own work (a merge queue that keeps rejecting the head) then falls
// through to the stage the head's own progress gives it.
func stageParkReason(reason string) bool {
	if !stageNeedsHumanReasons[reason] {
		return false
	}
	return !oneRuleEnforced.Load() || askpolicy.ReasonParksPR(reason)
}

// linkedIssueParks reports whether the reason a pull request carries for the
// open issue it closes derives the decision stage. Before the rule is
// enforced it always does. Enforced, it does where the rule holds the pull
// request with its issue (the issue is on hold); where the issue waits on a
// person the ask is the issue's, and the pull request falls through to the
// stage its own progress gives it while the merge lane keeps refusing the
// merge (hivecommons/hive#27747).
func linkedIssueParks(reason string) bool {
	return !oneRuleEnforced.Load() || !askpolicy.ReasonKnown(reason) || askpolicy.ReasonParksPR(reason)
}
