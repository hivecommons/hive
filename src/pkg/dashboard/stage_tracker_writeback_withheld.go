package dashboard

import "strings"

// A PR whose next hive step the write-back gate withholds (no opt-in label)
// is the owner's turn (ownership_writeback_withheld.go). The Activity
// monitor says the same thing: the row is Needs human with the decision's
// step as its needs_human_why reason, so it is in the Waiting on you list
// whatever stage the record holds; the stage itself is unchanged (a green,
// approved PR the lane refuses still reads 080). Before, neither that PR nor
// a red bot PR whose hand-off was withheld waited on anybody.

// needsHumanSourceWritebackWithheld names this wait as a needs_human_why
// source.
const needsHumanSourceWritebackWithheld = "writeback-withheld"

// stageTrackerSetWritebackWithheld copies the stored decision's step onto a
// PR row, with the head the row was built for.
func stageTrackerSetWritebackWithheld(it *StageTrackerItem, decisions map[string]Ownership) {
	it.writebackWithheld, it.writebackWithheldHead = "", ""
	if it.Kind != "pr" {
		return
	}
	o := ownershipFor(decisions, ownershipKindPR, it.Number)
	if o == nil || !o.YourTurn || o.ReasonCode != OwnershipReasonWritebackWithheld || strings.TrimSpace(o.Reason) == "" {
		return
	}
	it.writebackWithheld, it.writebackWithheldHead = strings.TrimSpace(o.Reason), strings.TrimSpace(it.Head)
}

// stageTrackerWritebackWithheldReason is the row's step, or "" when it has
// none or a projection moved the row to another head since the decision was
// made: the refusal was read for that head.
func stageTrackerWritebackWithheldReason(it StageTrackerItem) string {
	if it.writebackWithheld == "" || it.writebackWithheldHead == "" || !strings.EqualFold(it.writebackWithheldHead, strings.TrimSpace(it.Head)) {
		return ""
	}
	return it.writebackWithheld
}
