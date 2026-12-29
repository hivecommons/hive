package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The merge kinds nothing else states (hivecommons/hive#27747).

func readyPRRow(edit func(*StageTrackerItem)) StageTrackerItem {
	it := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 5, hiveAuthored: true,
		ReviewActivity: &StageTrackerActivity{State: reviewStateApproved},
		CIActivity:     &StageTrackerActivity{State: "unknown", ChecksTotal: 1, ChecksPassed: 1},
		Simple:         &StageTrackerSimple{}}
	edit(&it)
	return it
}

func TestAskFactsStateTheHeldMergeKinds(t *testing.T) {
	levelGate := func(it *StageTrackerItem) {
		it.levelGateOnly, it.Modifiers = true, []string{modHold}
	}
	cases := []struct {
		name  string
		row   func(*StageTrackerItem)
		state askpolicy.State
		kind  askpolicy.MergeKind
	}{
		{"a forward-merge with a red sign-off", func(it *StageTrackerItem) {
			it.forwardMerge, it.signOffRed, it.HumanMergeReason = true, true, "dco-missing"
		}, askpolicy.StateAsks, askpolicy.MergeKindForwardMerge},
		{"a forward-merge that needs a maintainer's merge commit", func(it *StageTrackerItem) {
			it.forwardMerge, it.Reason = true, "merge-refused:method-not-allowed"
		}, askpolicy.StateAsks, askpolicy.MergeKindForwardMerge},
		{"a forward-merge the hive can merge", func(it *StageTrackerItem) { it.forwardMerge = true }, askpolicy.StateMoving, ""},
		{"an ADOPTERS change", func(it *StageTrackerItem) { it.laneMergeKind = askpolicy.MergeKindAdoptersFile }, askpolicy.StateAsks, askpolicy.MergeKindAdoptersFile},
		{"an ADOPTERS change already approved", func(it *StageTrackerItem) {
			it.laneMergeKind, it.Labels = askpolicy.MergeKindAdoptersFile, []string{"lgtm", "approved"}
		}, askpolicy.StateMoving, ""},
		{"the level gate on a ready head", levelGate, askpolicy.StateAsks, askpolicy.MergeKindLevelGate},
		{"the level gate on a red head stays held", func(it *StageTrackerItem) {
			levelGate(it)
			it.CIActivity = &StageTrackerActivity{State: "failing", ChecksTotal: 1, ChecksFailed: 1}
		}, askpolicy.StateHeld, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := readyPRRow(tc.row)
			o := askpolicy.Resolve(stageTrackerAskFacts(row), stageTrackerAskTried(row))
			if o.State != tc.state {
				t.Fatalf("state = %q (%s), want %q", o.State, o.Line(), tc.state)
			}
			var kind askpolicy.MergeKind
			if o.Ask != nil {
				kind = o.Ask.MergeKind
			}
			if kind != tc.kind {
				t.Fatalf("merge kind = %q (%s), want %q", kind, o.Line(), tc.kind)
			}
		})
	}
}

func TestSetMergeKindsReadsTheHead(t *testing.T) {
	ci := &github.PRCIActivity{Head: "abc", Checks: []github.PRActivityCheck{{Name: "DCO", State: "completed", Conclusion: "action_required"}}}
	pr := github.PullRequest{HeadRef: "sync/v6-to-v7", HeadSHA: "abc"}
	rec := stagelabels.Record{MergeKind: "adopters-file", MergeKindHead: "older"}
	var it StageTrackerItem
	stageTrackerSetMergeKinds(&it, pr, ci, []string{github.DefaultReadyForReviewLabel}, "h1", rec)
	if !it.forwardMerge || !it.signOffRed || !it.levelGateOnly || it.laneMergeKind != "" {
		t.Fatalf("forwardMerge=%v signOffRed=%v levelGateOnly=%v laneMergeKind=%q", it.forwardMerge, it.signOffRed, it.levelGateOnly, it.laneMergeKind)
	}

	// A sign-off context that succeeded settles the verdict, as in the lanes,
	// and any other hold or park label beside the gate keeps the row held.
	ci.Checks = append(ci.Checks, github.PRActivityCheck{Name: "dco", State: "completed", Conclusion: "success", Kind: "commit_status"})
	pr.FromFork = true
	for _, other := range []string{"hold", askpolicy.LabelNeedsHuman} {
		stageTrackerSetMergeKinds(&it, pr, ci, []string{github.DefaultReadyForReviewLabel, other}, "h1", rec)
		if it.forwardMerge || it.signOffRed || it.levelGateOnly {
			t.Fatalf("%s: forwardMerge=%v signOffRed=%v levelGateOnly=%v, want none", other, it.forwardMerge, it.signOffRed, it.levelGateOnly)
		}
	}
}

// The waiver Copilot PR Automation posts on every [bot] author says nothing
// about the commits a forward-merge carries (hivecommons/hive#27970). Seen
// on hivecommons/hive#27877: DCO action_required beside this status.
func TestSetMergeKindsIgnoresTheCopilotSignOffWaiver(t *testing.T) {
	ci := &github.PRCIActivity{Head: "abc", Checks: []github.PRActivityCheck{
		{Name: "DCO", State: "completed", Conclusion: "action_required"},
		{Name: "dco", State: "completed", Conclusion: "success", Kind: "commit_status", Description: "DCO waived for Copilot"},
	}}
	pr := github.PullRequest{HeadRef: "sync/v6-to-v7", HeadSHA: "abc"}
	var it StageTrackerItem
	stageTrackerSetMergeKinds(&it, pr, ci, nil, "h1", stagelabels.Record{})
	if !it.forwardMerge || !it.signOffRed {
		t.Fatalf("forwardMerge=%v signOffRed=%v, want both", it.forwardMerge, it.signOffRed)
	}

	// The waiver with no failed sign-off beside it is not a red one.
	ci.Checks = ci.Checks[1:]
	stageTrackerSetMergeKinds(&it, pr, ci, nil, "h1", stagelabels.Record{})
	if it.signOffRed {
		t.Fatal("signOffRed = true with only the waiver on the head")
	}
}
