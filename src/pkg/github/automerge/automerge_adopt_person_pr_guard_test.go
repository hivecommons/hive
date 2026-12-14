package automerge

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// realPersonPRGuardRefusesInPlace is the production rule, captured before
// init() replaces it (package variables are initialized before any init).
var realPersonPRGuardRefusesInPlace = personPRGuardRefusesInPlace

// The fixtures of this package's older in-place adoption tests are fork PRs
// a contributor's relay opened without merge-method/merge, which the
// person's-PR guard rule (hivecommons/hive#23636) now keeps from being
// adopted in place; they run with a rule that never refuses, and the
// rule's own tests below restore it.
func init() {
	personPRGuardRefusesInPlace = func(stageObservation, StageLabelPolicy, string) bool { return false }
}

func realPersonPRGuardRule(t *testing.T) {
	t.Helper()
	prev := personPRGuardRefusesInPlace
	personPRGuardRefusesInPlace = realPersonPRGuardRefusesInPlace
	t.Cleanup(func() { personPRGuardRefusesInPlace = prev })
}

// A fork PR with "allow edits by maintainers" on, red CI and no
// merge-method/merge is a person's PR to the push guard, which refuses
// every fixer push to its branch (hivecommons/hive#23570). The hive must
// not adopt it in place behind a promise to fix CI there: it stays with
// its author on the fork path, which hands it to a maintainer.
func TestAdoptionForkPersonPRGuardedNotAdoptedInPlace(t *testing.T) {
	realPersonPRGuardRule(t)
	p := adoptPolicy()
	p.AdoptInPlace = true
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(forkPR(7, "aaa"), "check-failing:unit")
	h.clock.advance(30 * time.Minute)
	h.observe(forkPR(7, "aaa", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:unit")
	if c := adoptionComments(h.api); len(c) != 0 {
		t.Fatalf("guarded fork PR adopted: %v", c)
	}
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if rec.Adopted("aaa") || rec.AdoptMode == stagelabels.AdoptModeInPlace || !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("guarded fork PR record: %+v", rec)
	}
	if len(h.adopt.pulls) != 0 || len(h.adopt.refs) != 0 {
		t.Fatalf("guarded fork PR re-homed: pulls=%v refs=%v", h.adopt.pulls, h.adopt.refs)
	}
}

// merge-method/merge exempts the PR from the guard, so the fixer can push
// and the in-place adoption stands.
func TestAdoptionForkMergeCommitPRStaysInPlace(t *testing.T) {
	realPersonPRGuardRule(t)
	p := adoptPolicy()
	p.AdoptInPlace = true
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(forkPR(7, "aaa", stagelabels.MergeCommitLabel), "check-failing:unit")
	h.clock.advance(30 * time.Minute)
	h.observe(forkPR(7, "aaa", "stage/072-returned-to-contributor", "role/contributor", "author/clanker", stagelabels.MergeCommitLabel), "check-failing:unit")
	if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "mode=in-place") || len(h.adopt.pulls) != 0 {
		t.Fatalf("merge-commit fork PR not adopted in place: comments=%v pulls=%v", h.api.comments, h.adopt.pulls)
	}
}

func TestPersonPRGuardRefusesInPlace(t *testing.T) {
	p := adoptPolicy()
	p.HiveAuthor = func(login string) bool { return login == "hive-agent" }
	for _, tc := range []struct {
		name string
		obs  stageObservation
		want bool
	}{
		{"person", stageObservation{Author: "thatguywob", AuthorKind: authorkind.Clanker}, true},
		{"person with merge-method/merge", stageObservation{Author: "thatguywob", AuthorKind: authorkind.Clanker, Labels: []string{stagelabels.MergeCommitLabel}}, false},
		{"app bot", stageObservation{Author: "hive-app[bot]"}, false},
		{"hive identity", stageObservation{Author: "hive-agent"}, false},
		{"hive author kind", stageObservation{Author: "someone", AuthorKind: authorkind.Hive}, false},
	} {
		if got := realPersonPRGuardRefusesInPlace(tc.obs, p, "hive-app[bot]"); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
