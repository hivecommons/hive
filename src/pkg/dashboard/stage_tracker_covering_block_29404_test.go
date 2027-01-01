package dashboard

import "testing"

// An issue blocked only on the open pull request that covers it reads what
// that pull request reads, never "PR in progress · blocked"
// (hivecommons/hive#29404).
func TestStageTrackerIssueBlockedOnCoveringPRRidesIt(t *testing.T) {
	covered := func(number int) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: "issue", Stage: trackerNumberCoveredByPR, Modifiers: []string{modBlocked},
			BlockedOnPR: &StageTrackerBlockedOnPR{Repo: "acme/api", Number: 7, State: blockedOnPRStateOpen}}
	}
	review := consistencyPR(50, "passing", "reviewing")

	// No closing link at all: the listed pull request row is ridden.
	resp := consistencyApply(covered(3), review)
	pr, s := resp.Items[1].Simple, resp.Items[0].Simple
	if s.PR != 7 || s.Blocked || s.Marker != "" || s.Fact == simpleFactBlocked || s.Stage != pr.Stage {
		t.Fatalf("issue = %+v, want the state of its covering PR (%+v), not blocked", s, pr)
	}

	// Linked, but drawn under another issue: still ridden, asking nothing.
	linked := covered(3)
	linked.LinkedPRs = []StageTrackerLinkedPR{{Number: 7, Stage: 50, DrawnUnder: 4}}
	resp = consistencyApply(linked, review)
	if s := resp.Items[0].Simple; s.PR != 7 || s.Blocked || s.Marker != "" || s.NeedsDecision {
		t.Fatalf("linked issue = %+v, want its covering PR's state and no second ask", s)
	}

	// Blocked on something besides its pull request: the issue stays blocked.
	also := covered(3)
	also.BlockedOn = []string{"acme/api#2"}
	resp = consistencyApply(also, review)
	if s := resp.Items[0].Simple; s.PR != 0 || s.Marker != simpleMarkerBlocked {
		t.Fatalf("issue also blocked on #2 = %+v, want blocked", s)
	}
}

func TestStageTrackerBlockedOnCoveringPR(t *testing.T) {
	base := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: trackerNumberCoveredByPR,
		BlockedOnPR: &StageTrackerBlockedOnPR{Repo: "acme/api", Number: 7}}
	cases := []struct {
		name string
		edit func(*StageTrackerItem)
		want int
	}{
		{"covered at 040", func(*StageTrackerItem) {}, 7},
		{"named covering in the reason", func(it *StageTrackerItem) { it.Stage, it.Reason = 5, "open PR #7 covers it" }, 7},
		{"its linked PR", func(it *StageTrackerItem) { it.Stage, it.LinkedPR = 5, 7 }, 7},
		{"nothing says it covers the issue", func(it *StageTrackerItem) { it.Stage = 5 }, 0},
		{"another repository", func(it *StageTrackerItem) { it.BlockedOnPR.Repo = "acme/web" }, 0},
		{"merged", func(it *StageTrackerItem) { it.BlockedOnPR.State = blockedOnPRStateMerged }, 0},
		{"closed", func(it *StageTrackerItem) { it.BlockedOnPR.State = blockedOnPRStateClosed }, 0},
		{"also an outside event", func(it *StageTrackerItem) { it.BlockedOutsideReason = "waiting on a release" }, 0},
		{"also an owner step", func(it *StageTrackerItem) { it.BlockedOwnerReason = "needs an owner action" }, 0},
		{"a pull request row", func(it *StageTrackerItem) { it.Kind = "pr" }, 0},
		{"not blocked on a PR", func(it *StageTrackerItem) { it.BlockedOnPR = nil }, 0},
	}
	for _, c := range cases {
		it := base
		on := *base.BlockedOnPR
		it.BlockedOnPR = &on
		c.edit(&it)
		if got := stageTrackerBlockedOnCoveringPR(it); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
