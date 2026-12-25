package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The children of a parent can be closed while a worker or a pull request is
// still doing what the parent itself lists. Closing it is not the question then.
func TestFinishedParentIsNotAskedWhileItIsWorkedOn(t *testing.T) {
	since := time.Now().Add(-10 * time.Minute)
	parent := func(stage int) StageTrackerItem {
		it := StageTrackerItem{Kind: "issue", Repo: "acme/api", Number: 7, Stage: stage, StageSince: &since, Modifiers: []string{},
			Children: &ghpkg.IssueChildren{Total: 1, Completed: 1}, finishedParentWhy: "The hive does not close an issue labelled partially-addressed by itself."}
		if stage == trackerNumberClaimed {
			it.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "dana", Since: &since, Source: claimantSourceClaimLedger}
		}
		it.DecisionNeeded = stageTrackerDecisionNeeded(it, nil, "")
		return it
	}
	for _, stage := range []int{trackerNumberClaimed, trackerNumberPRInProgress, trackerNumberCoveredByPR} {
		it := parent(stage)
		if it.DecisionNeeded != nil {
			t.Errorf("stage %d asks %q, want no question while it is worked on", stage, it.DecisionNeeded.Question)
		}
		if row := consistencyApply(it).Items[0].Simple; row.NeedsDecision {
			t.Errorf("stage %d row needs a decision (%q), want none", stage, row.Why)
		}
	}

	// Nobody works on it: the question stands.
	idle := parent(10)
	if d := idle.DecisionNeeded; d == nil || d.Question != "Its child issue is closed. Close this tracker?" {
		t.Errorf("an idle finished parent asks %+v, want whether to close it", d)
	}
	// Stage 040 with every listed item answered by a merged pull request and
	// none open is not work in progress either.
	merged := parent(trackerNumberCoveredByPR)
	merged.Reason = "every listed item is covered by an open or merged PR"
	if d := stageTrackerDecisionNeeded(merged, nil, ""); d == nil || d.Question != "Its child issue is closed. Close this tracker?" {
		t.Errorf("a parent whose pull requests all merged asks %+v, want whether to close it", d)
	}
}
