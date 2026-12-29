package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A PR held by an issue it closes owes a decision on that issue: every lane
// routes the linked-issue reasons to 085 as a human hand-off. The
// fail-closed read error is not a decision and claims no stage.
func TestClassifyStageLinkedIssueReasons(t *testing.T) {
	for _, tc := range []struct {
		reason    string
		lane      string
		wantStage stagelabels.Stage
		wantHuman bool
	}{
		{reason: prstage.LinkedIssueReason(prstage.LinkedIssueReasonHoldPrefix, 551, "hold"), lane: stageLaneSelf, wantStage: stagelabels.NeedsDecision, wantHuman: true},
		{reason: prstage.LinkedIssueReason(prstage.LinkedIssueReasonHoldPrefix, 551, "hive-pause/hive-a"), lane: stageLaneTrusted, wantStage: stagelabels.NeedsDecision, wantHuman: true},
		{reason: prstage.LinkedIssueReason(prstage.LinkedIssueReasonNeedsDecisionPrefix, 551, "stage/045-needs-decision"), lane: stageLaneContributor, wantStage: stagelabels.NeedsDecision, wantHuman: true},
		{reason: prstage.LinkedIssueReason(prstage.LinkedIssueReasonNeedsDecisionPrefix, 551, "needs-human"), lane: "queued", wantStage: stagelabels.NeedsDecision, wantHuman: true},
		{reason: prstage.LinkedIssueReasonCheck, lane: stageLaneSelf, wantStage: stagelabels.None},
		{reason: "linked-issue:hold:551", lane: stageLaneSelf, wantStage: stagelabels.None},
	} {
		t.Run(tc.lane+"/"+tc.reason, func(t *testing.T) {
			v := ClassifyStage(stageObservation{Lane: tc.lane, Reason: tc.reason, HeadSHA: "abc1234"})
			if v.Stage != tc.wantStage || v.Human != tc.wantHuman {
				t.Fatalf("ClassifyStage(%q) = stage %v human %v, want %v / %v", tc.reason, v.Stage, v.Human, tc.wantStage, tc.wantHuman)
			}
			if tc.wantStage == stagelabels.NeedsDecision && v.Rank != stageRankOwned {
				t.Fatalf("rank = %d, want owned", v.Rank)
			}
		})
	}
}

// Without decisions.one_rule.mode: enforce these reasons derive 085, also
// those the one rule does not itself ask a person about.
func TestClassifyStageKeepsTheParkTheMergeRelayReads(t *testing.T) {
	reasons := []string{
		prstage.LinkedIssueReason(prstage.LinkedIssueReasonNeedsDecisionPrefix, 551, "stage/045-needs-decision"),
		prstage.LinkedIssueReason(prstage.LinkedIssueReasonHoldPrefix, 551, "hold"),
		prstage.AutoMergeReasonNativeQueueRejectedRepeatedly,
		prstage.AutoMergeReasonSensitivePathDecision,
		prstage.AutoMergeReasonSentinelDecision,
	}
	for _, lane := range []string{stageLaneSelf, stageLaneTrusted} {
		for _, reason := range reasons {
			// Reviewed and approved: nothing but the reason stands in the way.
			o := stageObservation{Lane: lane, Reason: reason, HeadSHA: "abc1234"}
			o.Detail.VerdictKnown, o.Detail.Verdict.Approved = true, true
			if v := ClassifyStage(o); v.Stage != stagelabels.NeedsDecision || !v.Human || v.Rank != stageRankOwned {
				t.Errorf("%s/%s: stage %v human %v rank %d, want an owned 085 on a person", lane, reason, v.Stage, v.Human, v.Rank)
			}
		}
	}
}

// Under enforce the two parks the one rule asks nobody about are lifted
// (hivecommons/hive#27747); the PR's own reasons for a person still park it.
func TestClassifyStageLiftsTheParksTheOneRuleDoesNotAsk(t *testing.T) {
	linked := prstage.LinkedIssueReason(prstage.LinkedIssueReasonNeedsDecisionPrefix, 551, "needs-human")
	rejected := prstage.AutoMergeReasonNativeQueueRejectedRepeatedly
	for _, tc := range []struct {
		name     string
		reason   string
		approved bool
		verdict  string
		labels   []string
		want     stagelabels.Stage
	}{
		{name: "linked issue, unreviewed", reason: linked, want: stagelabels.ReviewPending},
		{name: "linked issue, approved", reason: linked, approved: true, want: stagelabels.Reviewed},
		{name: "linked issue, changes requested", reason: linked, verdict: "changes_requested", want: stagelabels.Fixing},
		{name: "linked issue, reviewer asks a person", reason: linked, verdict: "requires_human", want: stagelabels.NeedsDecision},
		{name: "linked issue, held PR", reason: linked, labels: []string{"hold"}, want: stagelabels.NeedsDecision},
		{name: "linked issue hold", reason: prstage.LinkedIssueReason(prstage.LinkedIssueReasonHoldPrefix, 551, "hold"), want: stagelabels.NeedsDecision},
		{name: "repeated queue rejection", reason: rejected, approved: true, want: stagelabels.Fixing},
		{name: "sensitive path", reason: prstage.AutoMergeReasonSensitivePathDecision, want: stagelabels.NeedsDecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := stageObservation{Lane: stageLaneSelf, Reason: tc.reason, HeadSHA: "abc1234", Labels: tc.labels, OneRuleEnforced: true}
			if tc.approved {
				o.Detail.VerdictKnown, o.Detail.Verdict.Approved = true, true
			}
			if tc.verdict != "" {
				o.Detail.VerdictKnown, o.Detail.Verdict.Verdict = true, tc.verdict
			}
			v := ClassifyStage(o)
			if v.Stage != tc.want || v.Rank != stageRankOwned {
				t.Fatalf("stage %v rank %d, want owned %v", v.Stage, v.Rank, tc.want)
			}
			if (v.Stage == stagelabels.ReviewPending || v.Stage == stagelabels.Reviewed) && v.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q so the row names the issue", v.Reason, tc.reason)
			}
			derived := DerivePR(FactsFromPRObservations([]stageObservation{o}))
			if derived.Stage != v.Stage {
				t.Fatalf("DerivePR stage = %v, want %v", derived.Stage, v.Stage)
			}
		})
	}
}

// needs-rebase on the PR still sends it to the author first, as for every
// other decision reason.
func TestClassifyStageLinkedIssueYieldsToRebase(t *testing.T) {
	v := ClassifyStage(stageObservation{Lane: stageLaneSelf, Reason: prstage.LinkedIssueReason(prstage.LinkedIssueReasonHoldPrefix, 551, "hold"), Labels: []string{"needs-rebase"}, HeadSHA: "abc1234"})
	if v.Stage != stagelabels.Fixing {
		t.Fatalf("stage = %v, want %v", v.Stage, stagelabels.Fixing)
	}
}

// A closing keyword that would close the wrong thing on merge is the
// author's to reword (hivecommons/hive#15025): 070 for a hive PR, 072 for a
// relay contributor's and 071 for a person's, never 085, 090 or 095.
func TestClassifyStageClosingLinkReasons(t *testing.T) {
	for _, reason := range []string{prstage.ClosingContradictionReason(1023), prstage.ClosingKeywordTargetsPRReason(1036)} {
		for _, tc := range []struct {
			lane string
			kind authorkind.Kind
			want stagelabels.Stage
		}{
			{lane: stageLaneSelf, kind: authorkind.Hive, want: stagelabels.Fixing},
			{lane: stageLaneContributor, kind: authorkind.Clanker, want: stagelabels.ReturnedToContributor},
			{lane: stageLaneTrusted, kind: authorkind.Human, want: stagelabels.NeedsAuthor},
			{lane: "queued", kind: authorkind.Human, want: stagelabels.NeedsAuthor},
		} {
			t.Run(tc.lane+"/"+reason, func(t *testing.T) {
				v := ClassifyStage(stageObservation{Lane: tc.lane, AuthorKind: tc.kind, Reason: reason, HeadSHA: "abc1234"})
				if v.Stage != tc.want || v.Human || v.Rank != stageRankOwned {
					t.Fatalf("ClassifyStage(%q) = stage %v human %v rank %d, want %v, not human, owned", reason, v.Stage, v.Human, v.Rank, tc.want)
				}
			})
		}
	}
	// A malformed suffix is not a closing-link reason.
	if v := ClassifyStage(stageObservation{Lane: stageLaneSelf, Reason: "closing-contradiction:1023", HeadSHA: "abc1234"}); v.Stage == stagelabels.Fixing {
		t.Fatalf("malformed closing-contradiction reason classified as %v", v.Stage)
	}
}
