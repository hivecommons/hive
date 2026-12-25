package dashboard

import "strconv"

// stageTrackerFinishedParent reports a parent or tracker issue with nothing
// left under it that the hive will not close by itself (hivecommons/hive#26631).
// One that is still worked on is not finished.
func stageTrackerFinishedParent(it StageTrackerItem) bool {
	return it.Kind == "issue" && it.finishedParentWhy != "" && it.Children != nil && it.Children.AllClosed() && !it.Mirrored && !stageTrackerParentWorkedOn(it)
}

// stageTrackerParentWorkedOn reports a parent that a worker holds or an open
// pull request covers: its closed children say nothing about that work.
func stageTrackerParentWorkedOn(it StageTrackerItem) bool {
	switch it.Stage {
	case trackerNumberClaimed, trackerNumberPRInProgress:
		return true
	case trackerNumberCoveredByPR:
		return !stageTrackerCoverMerged(it)
	}
	return false
}

// decisionForFinishedParent asks whether to close it, Close first.
func decisionForFinishedParent(it StageTrackerItem, held bool) *StageTrackerDecision {
	n, question := it.Children.Total, "Its child issue is closed. Close this tracker?"
	if n > 1 {
		question = "All " + strconv.Itoa(n) + " child issues are closed. Close this tracker?"
	}
	d := &StageTrackerDecision{Question: question, Since: it.StageSince, AskedBy: decisionAskedByLane, BlockerReason: "finished-parent", Blocker: it.finishedParentWhy}
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	closeOpt := decisionOption(decisionActionCloseIssue, "Close as completed", true, "")
	closeOpt.Lead = true
	closeOpt.Consequence = "Closes this issue as completed, attributed to you"
	d.Options = []StageTrackerDecisionOption{closeOpt, decisionDelegateOption(held, "The hive decides under its policy, or says why it leaves it to you"),
		decisionOption(decisionActionDirection, "Say what is left…", true, ""), decisionHoldOption(held)}
	return d
}
