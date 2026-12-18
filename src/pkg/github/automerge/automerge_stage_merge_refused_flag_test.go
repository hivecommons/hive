package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// TestMergeRefusalAsksPerson: the refusals that set a red check aside on the
// human route are GitHub's classified refusals a person answers, plus the
// hive's own refusal to enqueue on a queue whose method would squash a
// mixed-authorship PR (native-merge-queue-method). Each is a decision cause
// on every lane, so it reaches the route with stagelabels.CauseDecision.
// merge-queue-required is a classified refusal too, but the hive enqueues
// that PR itself and it never takes the route. A repeated queue rejection
// waits on a merge-group check, not only on a person, and the queue's
// other waits and failures ask nobody.
func TestMergeRefusalAsksPerson(t *testing.T) {
	approve := stageDetail{Verdict: ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}, VerdictKnown: true}
	for _, reason := range mergeRefusedPersonReasons {
		if !isPermanentMergeRefusal(reason) {
			t.Fatalf("%s is not a classified merge refusal", reason)
		}
	}
	for _, reason := range append(append([]string(nil), mergeRefusedPersonReasons...), nativeQueueReasonMethod) {
		if !mergeRefusalAsksPerson(reason) {
			t.Fatalf("%s is not a refusal a person answers", reason)
		}
		for _, lane := range []string{stageLaneSelf, stageLaneTrusted, stageLaneContributor} {
			got := classifyStage(stageObservation{Lane: lane, HeadSHA: "sha", Reason: reason, Detail: approve})
			if got.Stage != stagelabels.NeedsDecision || !got.Human || got.Reason != "" {
				t.Fatalf("%s lane: %s classified %+v, want an 085 hand-off that keeps the lane's reason", lane, reason, got)
			}
		}
	}
	if !isPermanentMergeRefusal(autoMergeReasonMergeQueueRequired) || mergeRefusalAsksPerson(autoMergeReasonMergeQueueRequired) {
		t.Fatal("merge-queue-required is a classified refusal nobody is asked about")
	}
	for _, reason := range []string{"", "merge-failed", "required-check-failing:e2e", "check-failing:e2e", "label:needs-human", contributorLaneReasonNoReviewer,
		nativeQueueReasonRejectedRepeatedly, nativeQueueReasonRejected, nativeQueueReasonRead, nativeQueueReasonEnqueue, nativeQueueReason} {
		if mergeRefusalAsksPerson(reason) {
			t.Fatalf("%q is not a refused merge the lane merges past once a person acts", reason)
		}
	}
}

// TestHumanEvidenceMarksMergeRefusals: the evidence the stage pass gathers
// marks the lane's merge as refused for GitHub's three refusal reasons and
// for native-merge-queue-method, and for no other decision cause, and keeps
// the red check in the digest either way.
func TestHumanEvidenceMarksMergeRefusals(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	verdict := &ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	e, _ := humanStageEngine(t, api.url, clock, verdict, 0)
	e.checkSummary = redOptionalChecks
	evidence := func(number int, reason string) stagelabels.Evidence {
		obs := stageObservation{Lane: stageLaneSelf, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: number, HeadSHA: "sha", Reason: reason}
		return e.humanEvidence(context.Background(), e.stageTrackerOrShared(), stageKey("acme", "widget", number), obs, stagelabels.CauseDecision, clock.now())
	}
	for i, reason := range mergeRefusedPersonReasons {
		ev := evidence(80+i, reason)
		if !ev.MergeRefused {
			t.Fatalf("%s: evidence does not say GitHub refused the merge: %+v", reason, ev)
		}
		if !strings.Contains(ev.CauseReason, "GitHub refused the merge") {
			t.Fatalf("%s: cause = %q, want GitHub's refusal named", reason, ev.CauseReason)
		}
		if !ev.Checks.Known || len(ev.Checks.Red) != 1 || ev.Checks.Red[0] != "e2e" {
			t.Fatalf("%s: checks = %+v, want the red check kept in the digest", reason, ev.Checks)
		}
	}
	// The hive's own refusal to enqueue on a queue whose method would
	// squash the PR is marked the same way; its cause names the lane's
	// reason rather than GitHub.
	if ev := evidence(86, nativeQueueReasonMethod); !ev.MergeRefused || !ev.Checks.Known || len(ev.Checks.Red) != 1 || ev.Checks.Red[0] != "e2e" {
		t.Fatalf("%s: evidence = %+v, want a refused merge with the red check kept in the digest", nativeQueueReasonMethod, ev)
	}
	for i, reason := range []string{autoMergeReasonMergeQueueRequired, "label:needs-human", contributorLaneReasonNoReviewer, "required-check-failing:e2e", nativeQueueReasonRejectedRepeatedly} {
		if ev := evidence(90+i, reason); ev.MergeRefused {
			t.Fatalf("%q marked as a refused merge: %+v", reason, ev)
		}
	}
}
