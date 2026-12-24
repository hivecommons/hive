package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25960: a PR returned to its author whose pushed head the
// stage engine already evaluated and returned on that same head stayed
// `pushed`, read as owed by the hive reviewer whenever the CI reading was
// "unknown", and was held by its lane for as long as nobody pushed again.

// reaskedFixture is hivecommons/hive#25813 as the tracker served it: pushed
// 98445fc, four checks finished red on it with none pending, CI state
// "unknown" (required set not seen), no reviewer verdict on the head.
func reaskedFixture() StageTrackerItem {
	const head = "98445fc53c363895d3bdf68182d4a32f6f79ae0b"
	return StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25813, Head: head,
		Author: "zoe", AuthorKind: authorKindClanker, Stage: stagelabels.ReturnedToContributor.Number(), Reason: "check-failure",
		Rework:         &StageTrackerRework{State: reworkStatePushed, Actor: "zoe", Evidence: reworkEvidenceCommit, Head: head, Reasked: true},
		CIActivity:     &StageTrackerActivity{Head: head, State: "unknown", ChecksFailed: 4, ChecksFailing: []string{"coverage", "test"}, ChecksPassed: 90, ChecksTotal: 94},
		ReviewActivity: &StageTrackerActivity{Head: head, State: "unassigned"}}
}

func TestStageTrackerReworkForMarksAReaskedPush(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 46, 0, 0, time.UTC)
	asked := now.Add(-8 * time.Hour)
	none := func(string, string, int) (StageTrackerFixWork, bool) { return StageTrackerFixWork{}, false }
	pr := func(head string) StageTrackerItem {
		return StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25813, Head: head}
	}
	// The engine evaluated the pushed head bbb and re-entered 072 on it.
	reasked := stagelabels.Record{Stage: stagelabels.ReturnedToContributor, Reason: "check-failure",
		EnteredAt: now.Add(-6 * time.Hour), NudgeHead: "bbb", FirstNudgeAt: now.Add(-6 * time.Hour), LastNudgeAt: now.Add(-6 * time.Hour), NudgeCount: 1,
		ReworkAskedAt: asked, ReworkPushedHead: "bbb", ReworkPushedAt: now.Add(-6*time.Hour - 7*time.Minute)}
	got := stageTrackerReworkFor(pr("bbb"), "zoe", stagelabels.ReturnedToContributor, reasked, true, none, now)
	if got == nil || got.State != reworkStatePushed || !got.Reasked {
		t.Fatalf("a re-ask on the pushed head: got %+v, want state pushed with reasked", got)
	}
	if got.awaitsHive() {
		t.Fatalf("a re-asked push awaits nobody on the hive's side: %+v", got)
	}
	// The head moved off the nudged one and the engine has not re-staged
	// the row yet: the push is still the hive's to answer.
	fresh := stagelabels.Record{Stage: stagelabels.ReturnedToContributor, Reason: "check-failure",
		EnteredAt: asked, NudgeHead: "aaa", FirstNudgeAt: asked, LastNudgeAt: asked, NudgeCount: 1}
	got = stageTrackerReworkFor(pr("bbb"), "zoe", stagelabels.ReturnedToContributor, fresh, true, none, now)
	if got == nil || got.State != reworkStatePushed || got.Reasked {
		t.Fatalf("a push the engine has not evaluated: got %+v, want state pushed without reasked", got)
	}
	if !got.awaitsHive() {
		t.Fatalf("an unevaluated push awaits the hive: %+v", got)
	}
	// Only a pushed state can await the hive.
	for _, r := range []*StageTrackerRework{nil, {State: reworkStateRequested}, {State: reworkStateInProgress}} {
		if r.awaitsHive() {
			t.Fatalf("%+v must not read as a push awaiting the hive", r)
		}
	}
}

func TestStageTrackerReworkOwedByAuthorOnceReasked(t *testing.T) {
	it := reaskedFixture()
	stageTrackerApplyReworkOwedBy(&it)
	if it.Rework.OwedBy != reworkOwedByAuthor {
		t.Fatalf("re-asked push with CI unknown: owed_by = %q, want %q", it.Rework.OwedBy, reworkOwedByAuthor)
	}
	raw, _ := json.Marshal(it.Rework)
	if !strings.Contains(string(raw), `"reasked":true`) || !strings.Contains(string(raw), `"owed_by":"author"`) {
		t.Fatalf("payload must carry reasked and owed_by author: %s", raw)
	}
	// The same row before the engine evaluated the push: the re-review is
	// the hive reviewer's, exactly as before.
	pending := reaskedFixture()
	pending.Rework.Reasked = false
	stageTrackerApplyReworkOwedBy(&pending)
	if pending.Rework.OwedBy != reworkOwedByHiveReviewer {
		t.Fatalf("unevaluated push with CI unknown: owed_by = %q, want %q", pending.Rework.OwedBy, reworkOwedByHiveReviewer)
	}
	raw, _ = json.Marshal(pending.Rework)
	if strings.Contains(string(raw), "reasked") {
		t.Fatalf("an unevaluated push must not carry reasked: %s", raw)
	}
	// A conflict the hive is rebasing stays the hive's move even after a
	// re-ask; with nobody rebasing it is the author's.
	rebasing := reaskedFixture()
	rebasing.Reason, rebasing.Rebase = "conflicting", &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true}
	stageTrackerApplyReworkOwedBy(&rebasing)
	if rebasing.Rework.OwedBy != reworkOwedByHiveReviewer {
		t.Fatalf("re-asked conflict the hive rebases: owed_by = %q, want %q", rebasing.Rework.OwedBy, reworkOwedByHiveReviewer)
	}
	rebasing.Rebase = nil
	stageTrackerApplyReworkOwedBy(&rebasing)
	if rebasing.Rework.OwedBy != reworkOwedByAuthor {
		t.Fatalf("re-asked conflict nobody rebases: owed_by = %q, want %q", rebasing.Rework.OwedBy, reworkOwedByAuthor)
	}
}

func TestReaskedPushDoesNotHoldItsLane(t *testing.T) {
	reasked := reaskedFixture()
	if stageTrackerReworkHeld(reasked) {
		t.Fatal("a pushed head the engine already returned must not hold the rework")
	}
	if why := stageTrackerAdoptOfferHeld(reasked); why != "" {
		t.Fatalf("a re-asked push must leave the takeover offerable, got %q", why)
	}
	if why := stageTrackerAuthorOwnedLaneHold(reasked); why != "" {
		t.Fatalf("a re-asked push must be offered on the shared lane, got %q", why)
	}

	// Still the hive's to answer: held, on every surface.
	pending := reaskedFixture()
	pending.Rework.Reasked = false
	if !stageTrackerReworkHeld(pending) {
		t.Fatal("a pushed head awaiting the hive's answer must hold the rework")
	}
	if why := stageTrackerAdoptOfferHeld(pending); why != stageTrackerAdoptHeldLane {
		t.Fatalf("an unevaluated push must hold the takeover as its lane's, got %q", why)
	}
	if why := stageTrackerAuthorOwnedLaneHold(pending); why != stageTrackerAdoptHeldLane {
		t.Fatalf("an unevaluated push must be withheld from the shared lane, got %q", why)
	}

	// A re-asked head whose checks run again is in CI, not take-over-able.
	rerun := reaskedFixture()
	rerun.CIActivity = &StageTrackerActivity{Head: rerun.Head, State: "running", ChecksPending: []string{"test"}}
	if why := stageTrackerAuthorOwnedLaneHold(rerun); why != stageTrackerAdoptHeldCI {
		t.Fatalf("a re-asked head with checks running must be held as in CI, got %q", why)
	}
	unsettled := reaskedFixture()
	unsettled.ciUnsettled = true
	if why := stageTrackerAdoptOfferHeld(unsettled); why != stageTrackerAdoptHeldCI {
		t.Fatalf("a re-asked head with an unsettled run must be held as in CI, got %q", why)
	}

	// The hive is rebasing the re-asked head: a second writer would race it.
	rebasing := reaskedFixture()
	rebasing.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2}
	if stageTrackerReworkHeld(rebasing) {
		t.Fatal("a rebase attempt no worker has must not hold the rework")
	}
	rebasing.Rebase.Delivered = true
	if !stageTrackerReworkHeld(rebasing) {
		t.Fatal("a re-asked head the hive is rebasing must stay held")
	}
	if why := stageTrackerAuthorOwnedLaneHold(rebasing); why != stageTrackerAdoptHeldLane {
		t.Fatalf("a re-asked head the hive is rebasing must be withheld, got %q", why)
	}

	// The fix-queue legs are untouched: queued and claimed still hold.
	queued := reaskedFixture()
	queued.Rework = &StageTrackerRework{State: reworkStateRequested, Evidence: reworkEvidenceQueued}
	claimed := reaskedFixture()
	claimed.Rework = &StageTrackerRework{State: reworkStateInProgress, Evidence: reworkEvidenceClaim}
	if !stageTrackerReworkHeld(queued) || !stageTrackerReworkHeld(claimed) {
		t.Fatal("a queued or claimed rework must still hold its lane")
	}
}

// The shared lane reads rows from the memoised tracker payload, so the
// decision must survive the JSON round trip.
func TestReaskedPushSurvivesTheTrackerPayload(t *testing.T) {
	it := reaskedFixture()
	stageTrackerApplyReworkOwedBy(&it)
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	var back StageTrackerItem
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Rework == nil || !back.Rework.Reasked || back.Rework.OwedBy != reworkOwedByAuthor {
		t.Fatalf("round-tripped rework = %+v, want reasked and owed by the author", back.Rework)
	}
	if why := stageTrackerAuthorOwnedLaneHold(back); why != "" {
		t.Fatalf("the lane must offer the round-tripped row, got %q", why)
	}
}
