package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A fork PR the hive declined to re-home (fork-rehome-refused) used to be a
// terminal structural stall: the head waited at stage/085 for a person,
// because the hive could not finish the work on the fork's own branch and
// never copied fork code into the base repository on its own. Once the
// author is gone that wait never ends, so the hive now takes the work over
// through the supersede path every adoption uses - but only while every
// guard that made the refusal necessary still holds. These tests assert
// the outcomes, not the calls: a copy and 074 where the head is eligible,
// the human park and its exact reason where it is not, nothing new on the
// cycle after a successful takeover, and supersede-failed after a failed
// one.

const forkRefusedStallReason = stagelabels.LaneReasonAdoptionStalledPrefix + adoptStallForkRehomeRefused

// A supersede never silently drops a standing change request: the copy's
// body names the reviewer and the head their request binds to, so a green
// copy is not read as their approval.
func TestAdoptionPRBodyCarriesOpenChangeRequest(t *testing.T) {
	obs := stageObservation{Number: 7, HeadSHA: "aaa", Author: "mallory", HeadRepo: "acme/widget", BaseRef: "v5", Title: "fix the widget"}
	obs.Detail.HumanChangeRequester, obs.Detail.HumanChangeRequestHead = "carol", "aaa"
	body := AdoptionPRBody(obs, stagelabels.Record{}, false, "")
	for _, want := range []string{"Open change request carried over from #7", "@carol requested changes on `", "re-reviews it here"} {
		if !strings.Contains(body, want) {
			t.Fatalf("superseding body missing %q:\n%s", want, body)
		}
	}
}

// stalledForkAt085 seeds the live shape: a fork PR nudged at 072 and parked
// at 085 on the fork-re-home refusal. The refusal and the escalation are
// recorded directly because they are the starting state under test; the
// engine is what must now move it (or not).
func stalledForkAt085(t *testing.T, h *adoptHarness) string {
	t.Helper()
	h.adopt.allowMaintainerEdits(7, true)
	key := stageKey("acme", "widget", 7)
	h.observe(forkPR(7, "aaa"), "check-failing:unit")
	store := h.e.stageStoreOrShared()
	store.MarkForkRehomeRefused(key, "aaa")
	store.MarkAdoptionEscalated(key, "aaa", forkRefusedStallReason)
	h.api.reset()
	return key
}

func forkRefusedParkedLabels(extra ...string) []string {
	return append([]string{stagelabels.NeedsDecision.Label(), "role/contributor", "author/clanker"}, extra...)
}

// An editable fork whose diff leaves workflow files alone, no sentinel
// alert and no hold is supersede-eligible: the hive opens its own branch
// carrying the author's head and its own PR, and the original leaves 085
// for the hive's adopted stage.
func TestForkRehomeRefusedEligibleHeadIsSuperseded(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)

	h.clock.advance(5 * time.Minute)
	res := h.observe(forkPR(7, "aaa", forkRefusedParkedLabels()...), "check-failing:unit")

	if got := h.adopt.refs["refs/heads/hive/adopt-7"]; got != "aaa" {
		t.Fatalf("copy branch sha=%q, want the author's head (refs=%v)", got, h.adopt.refs)
	}
	if len(h.adopt.pulls) != 1 {
		t.Fatalf("pulls=%v comments=%v", h.adopt.pulls, h.api.comments)
	}
	body, _ := h.adopt.pulls[0]["body"].(string)
	for _, want := range []string{"Supersedes #7", "taken over because the branch could not be finished on the contributor's fork"} {
		if !strings.Contains(body, want) {
			t.Fatalf("superseding body missing %q:\n%s", want, body)
		}
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.AdoptedByHive {
		t.Fatalf("stage %s, want %s (the refusal must leave 085)", rec.Stage, stagelabels.AdoptedByHive)
	}
	if rec.AdoptedBy != 90 || rec.AdoptReason != AdoptReasonForkRefusedRehome || rec.AdoptMode != stagelabels.AdoptModeSupersede {
		t.Fatalf("record after the takeover: %+v", rec)
	}
	if rec.ForkRehomeRefused("aaa") || rec.AdoptionEscalated("aaa") {
		t.Fatalf("the refusal and its park must be lifted: %+v", rec)
	}
	if notes := stalledComments(h.api); len(notes) != 0 {
		t.Fatalf("a superseded head must not also be handed to a person: %v", notes)
	}
	if res.Comments != 1 {
		t.Fatalf("comments=%d, want the one adoption note", res.Comments)
	}
}

// The same eligible head one cycle later opens nothing: the record's
// adoption is live, so the next pass reads a hive-owned PR and stops.
func TestForkRehomeRefusedSecondCycleOpensNothing(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels()...), "check-failing:unit")
	if len(h.adopt.pulls) != 1 {
		t.Fatalf("first cycle did not take the head over: pulls=%v", h.adopt.pulls)
	}
	attempts := h.adopt.refAttempts
	h.api.reset()

	// The next pass sees the original at 074 wearing the hive's adoption.
	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", adoptedLabels...), "check-failing:unit")

	if len(h.adopt.pulls) != 1 || h.adopt.refAttempts != attempts {
		t.Fatalf("second cycle opened a branch or PR again: pulls=%v refAttempts=%d (was %d)", h.adopt.pulls, h.adopt.refAttempts, attempts)
	}
	if n := len(h.api.comments); n != 0 {
		t.Fatalf("second cycle wrote comments: %v", h.api.comments)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.AdoptedBy != 90 || rec.Stage != stagelabels.AdoptedByHive {
		t.Fatalf("record after the second cycle: %+v", rec)
	}
}

// A head that edits .github/workflows/ is not superseded: the App cannot
// publish that upstream, so the human park stays and keeps the exact
// reason.
func TestForkRehomeRefusedWorkflowPathStaysHuman(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)
	h.adopt.prFiles = []map[string]any{{"filename": ".github/workflows/ci.yml", "status": "modified", "additions": 1, "deletions": 1}}

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels()...), "check-failing:unit")

	if len(h.adopt.pulls) != 0 || h.adopt.refAttempts != 0 {
		t.Fatalf("a workflow-path fork head was copied: pulls=%v refAttempts=%d", h.adopt.pulls, h.adopt.refAttempts)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision || rec.Reason != forkRefusedStallReason {
		t.Fatalf("stage %s reason %q, want %s / %q", rec.Stage, rec.Reason, stagelabels.NeedsDecision, forkRefusedStallReason)
	}
	if !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("a refused workflow-path head must keep its refusal: %+v", rec)
	}
	if notes := stalledComments(h.api); len(notes) != 1 {
		t.Fatalf("want the one human note: %v", h.api.comments)
	}
}

// A live sentinel alert keeps the head a person's, even on an editable
// fork whose diff reads clean.
func TestForkRehomeRefusedSentinelStaysHuman(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels("sentinel-alert")...), "check-failing:unit")

	if len(h.adopt.pulls) != 0 || h.adopt.refAttempts != 0 {
		t.Fatalf("a sentinel-flagged fork head was copied: pulls=%v refAttempts=%d", h.adopt.pulls, h.adopt.refAttempts)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision || !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("a sentinel alert must keep the human park: %+v", rec)
	}
	if notes := stalledComments(h.api); len(notes) != 1 || !strings.Contains(notes[0], "reason="+forkRefusedStallReason) {
		t.Fatalf("want the one human note naming the exact reason: %v", h.api.comments)
	}
}

// A takeover that cannot push its branch records supersede-failed with its
// reason and does not try again: the one attempt per head is what keeps
// the hive from looping on a broken branch.
func TestForkRehomeRefusedFailedSupersedeRecordsAndStops(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)
	h.adopt.failRefs = true

	h.clock.advance(5 * time.Minute)
	if _, err := h.observeErr(forkPR(7, "aaa", forkRefusedParkedLabels()...), "check-failing:unit"); err == nil {
		t.Fatal("the refused branch push was not reported")
	}

	wantFailed := stagelabels.LaneReasonAdoptionStalledPrefix + "supersede-failed:" + AdoptReasonForkRefusedRehome
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.AdoptedBy != 0 || rec.AdoptMode != stagelabels.AdoptModeSupersede || rec.AdoptReason != AdoptReasonForkRefusedRehome {
		t.Fatalf("record after the failed takeover: %+v", rec)
	}
	if rec.ForkRehomeRefused("aaa") {
		t.Fatalf("the refusal must be lifted when the hive tries the takeover: %+v", rec)
	}
	if rec.AdoptEscalatedReason != wantFailed || rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("stage %s reason %q, want %s / %q", rec.Stage, rec.AdoptEscalatedReason, stagelabels.NeedsDecision, wantFailed)
	}
	if len(h.adopt.pulls) != 0 {
		t.Fatalf("a failed takeover opened a PR: %v", h.adopt.pulls)
	}

	// The next pass parks the head on the failed takeover and retries
	// nothing: one attempt per head.
	h.adopt.failRefs = false
	attempts := h.adopt.refAttempts
	h.api.reset()
	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels()...), "check-failing:unit")

	if h.adopt.refAttempts != attempts || len(h.adopt.pulls) != 0 {
		t.Fatalf("the failed takeover looped: refAttempts=%d (was %d) pulls=%v", h.adopt.refAttempts, attempts, h.adopt.pulls)
	}
	rec, _ = h.e.stageStoreOrShared().Get(key)
	if rec.AdoptEscalatedReason != wantFailed || rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("record after the retry pass: %+v", rec)
	}
	if notes := stalledComments(h.api); len(notes) != 1 || !strings.Contains(notes[0], "supersede-failed:"+AdoptReasonForkRefusedRehome) {
		t.Fatalf("want one note naming supersede-failed: %v", h.api.comments)
	}
}

// A head that deletes tests passes the eligibility (a test deletion is a
// merge fence, not a publication one), so the copy MUST carry the fence:
// the marker stops the hive's own lane merging it unattended. Every other
// supersede path records the fence before the copy; so does this one.
func TestForkRehomeRefusedTestDeletingHeadCarriesFence(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)
	h.adopt.prFiles = []map[string]any{{"filename": "src/widget.test.js", "status": "removed", "additions": 0, "deletions": 40}}

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels()...), "check-failing:unit")

	if len(h.adopt.pulls) != 1 {
		t.Fatalf("the test-deleting head was not taken over: pulls=%v", h.adopt.pulls)
	}
	body, _ := h.adopt.pulls[0]["body"].(string)
	for _, want := range []string{CarriedFenceMarkerPrefix, "reason=" + contributorLaneReasonTestsRemoved, "from=#7"} {
		if !strings.Contains(body, want) {
			t.Fatalf("superseding body does not carry the fence (%q missing):\n%s", want, body)
		}
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.AdoptDiffFence != contributorLaneReasonTestsRemoved {
		t.Fatalf("record fence = %q, want %q", rec.AdoptDiffFence, contributorLaneReasonTestsRemoved)
	}
	// The carried-fence gate is what makes the copy a person's merge.
	gate := &gh.PullRequest{Number: gh.Ptr(90), Body: gh.Ptr(body), Head: &gh.PullRequestBranch{SHA: gh.Ptr("aaa")}}
	if got := h.e.carriedFenceGate(context.Background(), "acme/widget", "acme", "widget", gate); got != contributorLaneReasonTestsRemoved {
		t.Fatalf("carried-fence gate = %q, want %q (the copy would merge unattended)", got, contributorLaneReasonTestsRemoved)
	}
}

// A deliberate pause is not overridden: a configured hold label or the
// per-hive `hive-pause/<id>` pause keeps the automatic takeover off the
// head, exactly as it keeps every other hive lane off it.
func TestForkRehomeRefusedPausedHeadStaysHuman(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	client, ok := h.e.transport.(*hgithub.Client)
	if !ok {
		t.Fatalf("harness transport is %T, want the GitHub client", h.e.transport)
	}
	client.SetHoldLabels([]string{"hive-pause/acme-hive"})
	key := stalledForkAt085(t, h)

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels("hive-pause/acme-hive")...), "check-failing:unit")

	if len(h.adopt.pulls) != 0 || h.adopt.refAttempts != 0 {
		t.Fatalf("a paused fork head was taken over: pulls=%v refAttempts=%d", h.adopt.pulls, h.adopt.refAttempts)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision || !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("a pause must keep the human park: %+v", rec)
	}
}
