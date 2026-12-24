package dashboard

import (
	"strings"
	"testing"
)

// hivecommons/hive#25848: #25831 read "every listed item is covered" at 040
// while the PR that was supposed to cover it (#25835) sat at stage 0 with no
// owner, no lane and no worker-presence row. The issue row looked like
// progress and suppressed anyone looking for work. Coverage that nobody is
// working must not be reported as coverage.
func TestCoveredByUnstagedPRDoesNotClaimCoverage(t *testing.T) {
	issue := func(linked ...StageTrackerLinkedPR) StageTrackerItem {
		return StageTrackerItem{
			Kind:   "issue",
			Repo:   "hivecommons/hive",
			Number: 25831,
			Stage:  40,
			Reason: "every listed item is covered by an open or merged PR",
			Caption: "An open PR covers this issue — every listed item is covered " +
				"by an open or merged PR",
			LinkedPRs: linked,
		}
	}

	// The stranded case: the only linked PR has no stage.
	items := []StageTrackerItem{issue(StageTrackerLinkedPR{Number: 25835})}
	stageTrackerCoveredByUnstagedPR(items)
	if !strings.Contains(items[0].Caption, "#25835") || !strings.Contains(items[0].Caption, "no stage yet") || !strings.Contains(items[0].Caption, "not progressing") {
		t.Fatalf("stranded coverage still reads as progress: %q", items[0].Caption)
	}
	if items[0].Caption == "An open PR covers this issue" {
		t.Fatal("the coverage claim survived verbatim")
	}

	// Genuine coverage: a staged linked PR keeps the ordinary caption.
	staged := issue(StageTrackerLinkedPR{Number: 25835, Stage: 50})
	items = []StageTrackerItem{staged}
	stageTrackerCoveredByUnstagedPR(items)
	if items[0].Caption != staged.Caption {
		t.Fatalf("a staged covering PR was rewritten: %q", items[0].Caption)
	}

	// One staged PR among several is enough: the work is being carried.
	mixed := issue(StageTrackerLinkedPR{Number: 1}, StageTrackerLinkedPR{Number: 2, Stage: 80})
	items = []StageTrackerItem{mixed}
	stageTrackerCoveredByUnstagedPR(items)
	if items[0].Caption != mixed.Caption {
		t.Fatalf("a mixed set with a staged PR was rewritten: %q", items[0].Caption)
	}

	// No linked PR and every listed item answered: nothing is open, so the
	// caption must not say an open PR covers it.
	items = []StageTrackerItem{issue()}
	stageTrackerCoveredByUnstagedPR(items)
	if got := items[0].Caption; !strings.HasPrefix(got, "No open PR covers this issue") {
		t.Fatalf("an issue with no open PR still claims one: %q", got)
	}

	// A PR row, and an issue NOT at 040, are left alone.
	pr := StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25835, Stage: 0, Caption: "New"}
	actionable := StageTrackerItem{Kind: "issue", Repo: "hivecommons/hive", Number: 1, Stage: 10, Caption: "Actionable", LinkedPRs: []StageTrackerLinkedPR{{Number: 2}}}
	items = []StageTrackerItem{pr, actionable}
	stageTrackerCoveredByUnstagedPR(items)
	if items[0].Caption != pr.Caption || items[1].Caption != actionable.Caption {
		t.Fatalf("non-040 rows were rewritten: %q / %q", items[0].Caption, items[1].Caption)
	}
}
