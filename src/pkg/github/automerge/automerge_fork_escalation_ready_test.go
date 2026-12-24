package automerge

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/utah#2206 and projectbluefin/server#763: a fork PR once
// parked on fork-rehome-refused later became approved and green. The stage
// pass kept moving it to 085 for the old refusal, and the re-derive in the
// same pass moved it back to 090, on one unchanged head. Nothing is left for
// the author to fix, so the refusal no longer applies: the PR stays at 090.
func TestForkRehomeRefusedReadyHeadStaysReady(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, adoptPolicy())
	defer done()
	key := stalledForkAt085(t, h)
	h.e.checkSummary = greenChecks
	h.e.contributorLaneVerdict = func(string, int, string) ContributorLaneVerdict { return authorReplyApprovedVerdict }

	for pass := 1; pass <= 3; pass++ {
		h.clock.advance(humanChecksTTL + time.Minute)
		h.observeAsked(forkPR(7, "aaa", forkRefusedParkedLabels(defaultSentinelLabel)...), contributorLaneReasonSentinelBlocked, authorReplyApprovedVerdict)
		rec, _ := h.e.stageStoreOrShared().Get(key)
		for _, hop := range rec.History {
			if hop.Stage == stagelabels.NeedsDecision {
				t.Fatalf("pass %d: an approved, green head was moved to %s for %q", pass, hop.Stage, hop.Reason)
			}
		}
		if rec.Stage != stagelabels.ReadyForHumanMerge {
			t.Fatalf("pass %d: stage %s %q, want %s", pass, rec.Stage, rec.Reason, stagelabels.ReadyForHumanMerge)
		}
	}
	if len(h.adopt.pulls) != 0 || h.adopt.refAttempts != 0 {
		t.Fatalf("the fork head was copied: pulls=%v refAttempts=%d", h.adopt.pulls, h.adopt.refAttempts)
	}
}

// While the refusal does apply, the re-derive must agree with the pass on
// every stage before the merge gate, not only on 072: an approved head whose
// checks run again reads 060, and the pass keeps it at 085. An owned stage
// past the gate (the lane is soaking the head) is the lane's to state.
func TestPRDeriverForkEscalationAgreesWithPass(t *testing.T) {
	reason := stagelabels.LaneReasonAdoptionStalledPrefix + adoptStallForkRehomeRefused
	approved := stageDetail{Role: stagelabels.RoleContributor, VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}}
	for _, tc := range []struct {
		name, lane string
		parked     bool
	}{
		{"checks running again", "check-pending", true},
		{"lane is soaking the head", contributorLaneReasonSoaking, false},
	} {
		f := factsFrom([]stageObservation{{Owner: "acme", Repo: "widgets", Number: 9, Author: "relay", HeadSHA: "sha", Lane: stageLaneContributor, Reason: tc.lane, Detail: approved}})
		f.PR.Pass = &stageengine.PRPassFacts{AuthorKind: authorkind.Clanker, ForkEscalationReason: reason}
		got := stageengine.PRDeriver().Derive(f)
		if parked := got.Stage == stagelabels.NeedsDecision && got.Reason == reason; parked != tc.parked {
			t.Errorf("%s: parked at 085 = %v, want %v", tc.name, parked, tc.parked)
		}
	}
}
