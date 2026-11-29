package writeback

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// The ledger records only a refusal the opt-in label would lift, reads it
// for the head it was made on while it is fresh, and drops it once the PR
// carries the label, the writer forgets it or a pass no longer reaches it.
func TestWithheldLedgerRecordsOnlyOptInRefusals(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	l := NewWithheldLedger(func() time.Time { return now })
	l.Note(Withheld{Repo: "Org/Repo", Number: 7, Step: WithheldStepHandoff, Head: "abc", Kind: KindNeedsDecisionComment, Reason: ReasonNeedsLabel, OptInLabels: []string{"hive-review"}, OptInLifts: true})
	w, ok := l.For("org/repo", 7, "abc", nil)
	if !ok || w.Step != WithheldStepHandoff || w.Kind != KindNeedsDecisionComment || !w.At.Equal(now) {
		t.Fatalf("For = %+v, %v; want the hand-off refusal", w, ok)
	}
	if _, ok := l.For("org/repo", 7, "def", nil); ok {
		t.Fatal("a refusal for head abc was read for head def")
	}
	if _, ok := l.For("org/repo", 7, "abc", []string{"Hive-Review"}); ok {
		t.Fatal("a PR that carries the opt-in label is still withheld")
	}

	l.Note(Withheld{Repo: "org/repo", Number: 8, Step: WithheldStepMerge, Reason: ReasonNeedsLabel})
	if _, ok := l.For("org/repo", 8, "", nil); ok {
		t.Fatal("a refusal the opt-in label does not lift was recorded")
	}
	l.Note(Withheld{Repo: "org/repo", Number: 8, Step: WithheldStepMerge, Reason: ReasonNeedsLabel, OptInLifts: true})
	l.Note(Withheld{Repo: "org/repo", Number: 8, Step: WithheldStepMerge, Reason: ReasonRepoPaused})
	if _, ok := l.For("org/repo", 8, "", nil); ok {
		t.Fatal("a later refusal the label would not lift kept the earlier entry")
	}

	l.Note(Withheld{Repo: "org/repo", Number: 9, Step: WithheldStepMerge, Reason: ReasonNeedsLabel, OptInLifts: true})
	if _, ok := l.For("org/repo", 9, "anyhead", nil); !ok {
		t.Fatal("a merge refusal noted without a head was not read")
	}
	l.Forget("ORG/repo", 9, WithheldStepMerge)
	if _, ok := l.For("org/repo", 9, "", nil); ok {
		t.Fatal("Forget left the entry")
	}

	l.Note(Withheld{Repo: "org/repo", Number: 10, Step: WithheldStepHandoff, Reason: ReasonNeedsLabel, OptInLifts: true})
	l.Retain(WithheldStepHandoff, func(repo string, number int) bool { return repo == "org/repo" && number == 7 })
	if _, ok := l.For("org/repo", 10, "", nil); ok {
		t.Fatal("Retain kept a PR the pass did not reach")
	}
	if _, ok := l.For("org/repo", 7, "abc", nil); !ok {
		t.Fatal("Retain dropped a PR the pass reached")
	}

	now = now.Add(WithheldTTL)
	if _, ok := l.For("org/repo", 7, "abc", nil); ok {
		t.Fatal("an entry WithheldTTL old is still read")
	}
}

// SuppressedError reads and matches as the fmt.Errorf form writers used.
func TestSuppressedErrorMatchesErrSuppressed(t *testing.T) {
	d := Decision{Reason: ReasonNeedsLabel, Detail: "#743 carries none of hive-review; contributor_adopt needs the label at L6 (org/repo is at L6)"}
	err := error(&SuppressedError{Kind: KindContributorAdopt, Decision: d, OptInLifts: true})
	if !errors.Is(err, ErrSuppressed) {
		t.Fatal("SuppressedError is not ErrSuppressed")
	}
	if want := fmt.Errorf("%w: %s", ErrSuppressed, d.Detail).Error(); err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
	var se *SuppressedError
	if !errors.As(fmt.Errorf("wrapped: %w", err), &se) || !se.OptInLifts || se.Decision.Reason != ReasonNeedsLabel {
		t.Fatalf("errors.As = %+v", se)
	}
}

func TestWithheldStepTextNamesThePersonsStep(t *testing.T) {
	if got, want := WithheldStepText(ReasonNeedsLabel, []string{"hive-review"}, true), "the hive may not write to this PR at this autonomy level: add the opt-in label hive-review, or merge, update or tick the bot's rebase box by hand"; got != want {
		t.Fatalf("bot PR text = %q, want %q", got, want)
	}
	if got, want := WithheldStepText(ReasonNeedsLabel, nil, false), "the hive may not write to this PR at this autonomy level: add the opt-in label "+DefaultOptInLabel+", or merge or update it by hand"; got != want {
		t.Fatalf("default text = %q, want %q", got, want)
	}
	if got, want := WithheldStepText(ReasonNeedsLabel, []string{"a", " b "}, false), "the hive may not write to this PR at this autonomy level: add one of the opt-in labels a, b, or merge or update it by hand"; got != want {
		t.Fatalf("two-label text = %q, want %q", got, want)
	}
	// The backfill guard is not the autonomy level: the text names the
	// missing label only.
	if got, want := WithheldStepText(ReasonBackfill, []string{"hive-review"}, true), "the hive may not write to this PR without its opt-in label: add the opt-in label hive-review, or merge, update or tick the bot's rebase box by hand"; got != want {
		t.Fatalf("backfill text = %q, want %q", got, want)
	}
}

func TestOptInLabelsForReadsTheGateDeps(t *testing.T) {
	g := New(Config{}, Deps{OptInLabels: func(repo string) []string {
		if repo == "org/custom" {
			return []string{"please-review"}
		}
		return nil
	}}, "")
	if got := g.OptInLabelsFor("org/custom"); len(got) != 1 || got[0] != "please-review" {
		t.Fatalf("custom repo labels = %v", got)
	}
	if got := g.OptInLabelsFor("org/other"); len(got) != 1 || got[0] != DefaultOptInLabel {
		t.Fatalf("default labels = %v", got)
	}
	var nilGate *Gate
	if got := nilGate.OptInLabelsFor("org/x"); len(got) != 1 || got[0] != DefaultOptInLabel {
		t.Fatalf("nil gate labels = %v", got)
	}
}

// OptInWouldLift is what a person's adding the opt-in label changes at the
// repo's current level: at L6 an unlabelled PR's merge-path write and
// hand-off comment are allowed with it; below a kind's minimum level, on a
// paused repo, for an allowed write and for a refusal the label does not
// touch it lifts nothing.
func TestOptInWouldLiftAtTheCurrentLevel(t *testing.T) {
	level := 6
	paused := false
	yes := true
	g := New(Config{Unsolicited: UnsolicitedConfig{Backfill: &yes}}, Deps{
		LevelFor:  func(string) int { return level },
		RepoPause: func(string) (RepoPauseInfo, bool) { return RepoPauseInfo{}, paused },
	}, "")
	pr := Item{Number: 743, IsPR: true, Author: "renovate[bot]"}
	for _, kind := range []Kind{KindContributorAdopt, KindNeedsDecisionComment} {
		d := g.Decide("org/repo", pr, kind)
		if d.Allowed || d.Reason != ReasonNeedsLabel {
			t.Fatalf("%s on an unlabelled PR at L6 = %+v, want needs-label", kind, d)
		}
		if !g.OptInWouldLift("org/repo", pr, kind, d) {
			t.Errorf("%s: the opt-in label does not lift the refusal at L6", kind)
		}
	}
	if g.OptInWouldLift("org/repo", pr, KindContributorAdopt, Decision{Allowed: true, Reason: ReasonLabelOptIn}) {
		t.Error("an allowed write was read as lifted")
	}
	if g.OptInWouldLift("org/repo", pr, KindNeedsDecisionComment, Decision{Reason: "duplicate-content"}) {
		t.Error("a refusal the label does not touch was read as lifted")
	}
	level = 1
	if d := g.Decide("org/repo", pr, KindNeedsDecisionComment); g.OptInWouldLift("org/repo", pr, KindNeedsDecisionComment, d) {
		t.Error("the opt-in label lifted a refusal below the kind's minimum level")
	}
	level, paused = 6, true
	if g.OptInWouldLift("org/repo", pr, KindContributorAdopt, Decision{Reason: ReasonNeedsLabel}) {
		t.Error("the opt-in label lifted a pause")
	}
	if len(g.Recent()) != 0 {
		t.Errorf("OptInWouldLift recorded suppressions: %+v", g.Recent())
	}
}

// OptInWouldLift is read-only: asked about an item the backfill guard holds,
// it says the label lifts the guard and records nothing (the guard's
// pre-existing set stays empty), unlike a decision.
func TestOptInWouldLiftRecordsNothing(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	g := New(Config{}, Deps{LevelFor: func(string) int { return 6 }, Now: func() time.Time { return now }}, "")
	g.ObserveRepo("org/repo")
	old := Item{Number: 9, IsPR: true, Author: "renovate[bot]", CreatedAt: now.Add(-48 * time.Hour)}
	if !g.OptInWouldLift("org/repo", old, KindNeedsDecisionComment, Decision{Reason: ReasonBackfill}) {
		t.Fatal("the opt-in label does not lift the backfill guard")
	}
	if n := g.Snapshot().Repos["org/repo"].PreExisting; n != 0 {
		t.Fatalf("OptInWouldLift recorded %d pre-existing items", n)
	}
}
