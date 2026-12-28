package dashboard

import "testing"

// On hivecommons/hive on 2026-12-28 several approved pull requests waited for the
// one base-refresh slot of v6, and their rows said they were waiting for a
// verdict.
func TestStageTrackerSlotWaitCaptionSaysApproved(t *testing.T) {
	const stockLead = "Review swarm requested; waiting for a verdict on the current head — "
	for _, reason := range []string{baseRefreshSlotsInUse, baseRefreshGitHubCurrent} {
		wait := humanizeStageReason(reason)
		row := func(state string) *StageTrackerItem {
			return &StageTrackerItem{Kind: "pr", Number: 27425, Head: "abc1234", Stage: trackerNumberReviewPending,
				Reason: reason, Caption: stockLead + wait, Actor: "review swarm",
				StageActor:     &StageTrackerActor{Kind: StageActorHive, Why: "review swarm — waiting for a verdict on the current head"},
				ReviewActivity: &StageTrackerActivity{Head: "abc1234", State: state, PerspectivesDone: 5, PerspectivesTotal: 5}}
		}

		it := row("approved")
		stageTrackerApplyTrainQueuedCaption(it)
		if want := "Approved 5/5 · " + wait; it.Caption != want {
			t.Errorf("approved row with %s: caption = %q, want %q", reason, it.Caption, want)
		}
		if want := "approved — " + wait; it.StageActor.Why != want {
			t.Errorf("approved row with %s: why = %q, want %q", reason, it.StageActor.Why, want)
		}
		if it.Actor != "automerge lane" {
			t.Errorf("approved row with %s: actor = %q, want the automerge lane", reason, it.Actor)
		}

		it = row("reviewing")
		stageTrackerApplyTrainQueuedCaption(it)
		if want := stockLead + wait; it.Caption != want {
			t.Errorf("row under review with %s: caption = %q, want %q", reason, it.Caption, want)
		}
	}
}
