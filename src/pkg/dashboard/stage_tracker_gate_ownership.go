package dashboard

import "strings"

// The gate's ownership fallback (hivecommons/hive#26500).
//
// A row's wording and its controls came from two separate rule ladders that
// could disagree: decideIssueOwnership / decidePROwnership said whose turn a
// row is (the "Needs human" chip, Your turn) while the human gate and the
// decision ladder said which controls it offers, and neither read the other.
// Twenty-five rows on a hosted hive said a person was needed
// (ownership.your_turn) while human_gate.actions and decision_needed were
// both empty, so the row offered no control at all; seven more carried an
// enabled decision the row hid, because ownership did not know they were the
// owner's turn.
//
// stageTrackerOwnershipGateReason is the bridge: a row the ownership pass
// marks your turn, or one whose decision already has an enabled option,
// keeps at least the decide control (gate:decide posts the person's own
// "/hive decision …") even when no stage rule above matched. The SPA mirrors
// it in tracker-human-gate.js (stageTrackerHumanGateReasons), so the pill it
// draws and the server's human_gate cannot disagree.

// stageTrackerOwnershipGateReason is the gate reason a row owes for its
// ownership decision or its enabled decision options: gateReasonDecision
// when either ladder says a person is owed something and no stage rule
// already drew a reason, "" when neither does. A row whose ask has its own
// pill (an unauthorized step, a structured blocker, a "nothing to change"
// withhold) keeps that pill instead.
func stageTrackerOwnershipGateReason(it StageTrackerItem) string {
	if strings.TrimSpace(it.UnauthorizedStep) != "" || (it.Blocker != nil && strings.TrimSpace(it.Blocker.Short) != "") {
		return ""
	}
	// A row withheld as nothing to change (stage_tracker_real_blocker.go)
	// already has its pill: its wait names what moves it — the hive's CI
	// re-run, or a person's re-run on GitHub — never a decision the board
	// can record. Trading that wait for a Decide control would say a person
	// is owed something exactly where the row's wording says otherwise.
	if it.noChangeWait != "" {
		return ""
	}
	if o := it.Ownership; o != nil && o.YourTurn {
		return gateReasonDecision
	}
	if stageTrackerDecisionHasEnabledOption(it.DecisionNeeded) {
		return gateReasonDecision
	}
	return ""
}

// stageTrackerDecisionHasEnabledOption reports whether the row's decision
// offers at least one enabled option: a control the row must not hide.
func stageTrackerDecisionHasEnabledOption(d *StageTrackerDecision) bool {
	if d == nil {
		return false
	}
	for _, o := range d.Options {
		if o.Enabled {
			return true
		}
	}
	return false
}

// stageTrackerOwnershipReasonCode is the row's stored ownership reason code,
// "" when the snapshot carries no decision for it.
func stageTrackerOwnershipReasonCode(it StageTrackerItem) string {
	if o := it.Ownership; o != nil {
		return o.ReasonCode
	}
	return ""
}
