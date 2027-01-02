package automerge

// hivecommons/hive#29441: the fork takeover's held guard counted the hive's
// own hold-gate labels, so a `decision-needed` the hold guard re-applied
// after a branch moved under an approval ("fresh review required")
// deadlocked the automatic rehome of a refused fork PR — nothing but a
// person could lift the label, while the takeover the engine re-evaluates
// every pass stayed refused for as long as it stood. The gate labels the
// hive's own machinery applied are its parks, not a person's holds, the
// way the hive's own parks do not stop an adoption (personParkLabel,
// #27638). A person's hold — or a gate label a person applied — still
// blocks the takeover, and so does one whose events cannot be read.

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A gate label the hive's own machinery applied does not hold the takeover:
// the head is superseded exactly as an unheld one is.
func TestForkRehomeRefusedHiveAppliedGateLabelDoesNotHoldTakeover(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)
	seedIssueEvents(h.api, 7, labelEventFor("decision-needed", "labeled", testHiveAppBotLogin, "2026-10-16T11:00:00Z"))

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels("decision-needed")...), "check-failing:unit")

	if got := h.adopt.refs["refs/heads/hive/adopt-7"]; got != "aaa" {
		t.Fatalf("copy branch sha=%q, want the author's head (refs=%v)", got, h.adopt.refs)
	}
	if len(h.adopt.pulls) != 1 {
		t.Fatalf("pulls=%v comments=%v", h.adopt.pulls, h.api.comments)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.AdoptedByHive {
		t.Fatalf("stage %s, want %s (the hive's own gate label must not park the takeover): %+v", rec.Stage, stagelabels.AdoptedByHive, rec)
	}
}

// A gate label a person applied is a person's hold: the takeover stays
// refused and the head keeps its human park and the one note.
func TestForkRehomeRefusedPersonAppliedGateLabelHoldsTakeover(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)
	seedIssueEvents(h.api, 7, labelEventFor("decision-needed", "labeled", "zoe", "2026-10-16T11:00:00Z"))

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels("decision-needed")...), "check-failing:unit")

	if len(h.adopt.pulls) != 0 || h.adopt.refAttempts != 0 {
		t.Fatalf("a person's gate label must keep the head a person's: pulls=%v refAttempts=%d", h.adopt.pulls, h.adopt.refAttempts)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision || !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("a person's gate label must keep the human park: %+v", rec)
	}
	if notes := stalledComments(h.api); len(notes) != 1 {
		t.Fatalf("want the one human note: %v", h.api.comments)
	}
}

// A hold-class label that is not one of the hive's gates holds the takeover
// whoever applied it: `hold` is a person's word.
func TestForkRehomeRefusedPlainHoldHoldsTakeover(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)
	seedIssueEvents(h.api, 7, labelEventFor("hold", "labeled", testHiveAppBotLogin, "2026-10-16T11:00:00Z"))

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels("hold")...), "check-failing:unit")

	if len(h.adopt.pulls) != 0 || h.adopt.refAttempts != 0 {
		t.Fatalf("a plain hold must keep the head a person's: pulls=%v refAttempts=%d", h.adopt.pulls, h.adopt.refAttempts)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision || !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("a plain hold must keep the human park: %+v", rec)
	}
}

// A gate label whose events cannot be read keeps holding: the takeover is
// re-read every pass, so a failed read fails closed and retries instead of
// taking a head over past a hold it could not judge.
func TestForkRehomeRefusedGateLabelUnreadableFailsClosed(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	key := stalledForkAt085(t, h)
	h.adopt.failIssueEvents = true

	h.clock.advance(5 * time.Minute)
	h.observe(forkPR(7, "aaa", forkRefusedParkedLabels("decision-needed")...), "check-failing:unit")

	if len(h.adopt.pulls) != 0 || h.adopt.refAttempts != 0 {
		t.Fatalf("an unreadable gate label must keep the head a person's: pulls=%v refAttempts=%d", h.adopt.pulls, h.adopt.refAttempts)
	}
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision || !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("an unreadable gate label must keep the human park: %+v", rec)
	}
}
