package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// botOptionalRedEvidence is a human-merge-required head, approved, with one
// non-required check failed: the evidence the hand-off is for.
func botOptionalRedEvidence() stagelabels.Evidence {
	return stagelabels.Evidence{
		Head:       "sha",
		Verdict:    stagelabels.VerdictApproved,
		LaneReason: prstage.AutoMergeReasonHumanMergeRequired,
		Checks:     stagelabels.CheckSummary{Known: true, Total: 4, Green: 3, Red: []string{"e2e"}, Failed: []string{"e2e"}},
	}
}

// The evidence test both the stage pass and passDecision read: it allows
// only a person's merge no approval releases, with nothing else asking a
// person or the author something, and in keep mode tolerates a failed read.
func TestBotAuthorOptionalRedEvidence(t *testing.T) {
	if !BotAuthorOptionalRedEvidence(botOptionalRedEvidence(), false) {
		t.Fatal("the base evidence does not hand off")
	}
	cases := []struct {
		name       string
		mod        func(*stagelabels.Evidence)
		hand, keep bool
	}{
		// A trusted merger's approval releases these, and then the lane
		// merges past a red optional check itself.
		{"owner-approval human-merge path", func(e *stagelabels.Evidence) { e.ManualMerge, e.ApprovalReleasesPathHold = true, true }, false, false},
		{"workflow-path fence an approval releases", func(e *stagelabels.Evidence) {
			e.LaneReason, e.ManualMerge, e.ApprovalReleasesFence = prstage.ContributorLaneReasonWorkflowPath, true, true
		}, false, false},
		{"a manual-merge rule no approval releases", func(e *stagelabels.Evidence) {
			e.LaneReason, e.ManualMerge = prstage.ContributorLaneReasonWorkflowPath, true
		}, true, true},
		{"a lane that merges it itself", func(e *stagelabels.Evidence) { e.LaneReason = "queued" }, false, false},
		{"hold", func(e *stagelabels.Evidence) { e.Holds = []string{"hold"} }, false, false},
		{"sentinel", func(e *stagelabels.Evidence) { e.Sentinel = true }, false, false},
		{"requires_human", func(e *stagelabels.Evidence) { e.Verdict = stagelabels.VerdictRequiresHuman }, false, false},
		{"changes_requested", func(e *stagelabels.Evidence) { e.Verdict = stagelabels.VerdictChangesRequested }, false, false},
		{"conflict", func(e *stagelabels.Evidence) { e.Conflict = true }, false, false},
		{"required check missing", func(e *stagelabels.Evidence) { e.Checks.Missing = []string{"ShellCheck"} }, false, false},
		{"green", func(e *stagelabels.Evidence) { e.Checks.Red, e.Checks.Failed, e.Checks.Green = nil, nil, 4 }, false, false},
		{"re-running", func(e *stagelabels.Evidence) { e.Checks.Red, e.Checks.Failed, e.Checks.Pending = nil, nil, 1 }, true, true},
		// A failed read never hands off, and never ends a park.
		{"digest unread", func(e *stagelabels.Evidence) { e.Checks = stagelabels.CheckSummary{} }, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := botOptionalRedEvidence()
			tc.mod(&e)
			if got := BotAuthorOptionalRedEvidence(e, false); got != tc.hand {
				t.Fatalf("hand off = %v, want %v", got, tc.hand)
			}
			if got := BotAuthorOptionalRedEvidence(e, true); got != tc.keep {
				t.Fatalf("keep = %v, want %v", got, tc.keep)
			}
		})
	}
}

func TestBotAuthorOptionalRedKeep(t *testing.T) {
	park := stagelabels.Record{Stage: stagelabels.NeedsDecision, Reason: stagelabels.LaneReasonBotAuthorOptionalRedPrefix + "e2e", ActivityHead: "sha"}
	if !BotAuthorOptionalRedKeep(park, true, "sha") {
		t.Fatal("the same head's park is not kept")
	}
	other := park
	other.Reason = stagelabels.LaneReasonBotAuthorFinding
	for name, ok := range map[string]bool{
		"no record":    BotAuthorOptionalRedKeep(park, false, "sha"),
		"a new head":   BotAuthorOptionalRedKeep(park, true, "sha2"),
		"another park": BotAuthorOptionalRedKeep(other, true, "sha"),
	} {
		if ok {
			t.Errorf("%s: kept", name)
		}
	}
}
