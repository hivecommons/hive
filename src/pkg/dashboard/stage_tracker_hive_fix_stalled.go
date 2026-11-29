package dashboard

import "strings"

// A hive PR stalled at 070 that nothing in the hive will fix keeps its 070
// stage, but the your-turn decision puts the next step on a person
// (ownership_hive_fix_stalled.go). The Activity monitor says the same: the
// row is Needs human with the decision's reason as its needs_human_why, and
// its next move is a person's instead of "the hive re-kicks it on its next
// cycle", so it is in the Waiting on you list too.

// needsHumanSourceHiveFixStalled names this wait as a needs_human_why
// source.
const needsHumanSourceHiveFixStalled = "hive-fix-stalled"

// stageTrackerHiveFixStalledAsk is the short ask on the row's chevron.
const stageTrackerHiveFixStalledAsk = "no hive agent will fix it"

// stageTrackerSetHiveFixStalled copies the stored decision's reason onto a
// PR row, with the head the row was built for.
func stageTrackerSetHiveFixStalled(it *StageTrackerItem, decisions map[string]Ownership) {
	it.hiveFixStalled, it.hiveFixStalledHead = "", ""
	if it.Kind != "pr" {
		return
	}
	o := ownershipFor(decisions, ownershipKindPR, it.Number)
	if o == nil || !o.YourTurn || o.ReasonCode != OwnershipReasonHivePRFixStalled || strings.TrimSpace(o.Reason) == "" {
		return
	}
	it.hiveFixStalled, it.hiveFixStalledHead = strings.TrimSpace(o.Reason), strings.TrimSpace(it.Head)
}

// stageTrackerHiveFixStalledReason is the row's reason, or "" when it has
// none, the row is no longer at 070, or a projection moved the row to
// another head since the decision was made.
func stageTrackerHiveFixStalledReason(it StageTrackerItem) string {
	if it.hiveFixStalled == "" || it.Stage != trackerNumberFixing || !strings.EqualFold(it.hiveFixStalledHead, strings.TrimSpace(it.Head)) {
		return ""
	}
	return it.hiveFixStalled
}
