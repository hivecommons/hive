package automerge

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25037: during #25018's short access list the hive adopted
// an owner's PR in place. Once the owner is known again the adoption is given
// back: the stage returns, the abandon report is revoked, the PR is told.
func TestAutomaticInPlaceAdoptionOfPersonIsGivenBack(t *testing.T) {
	var owner atomic.Bool
	p := adoptPolicy()
	p.AdoptInPlace = true
	p.OwnerAuthor = func(login string) bool { return owner.Load() && login == "mallory" }
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	h.clock.advance(2 * time.Hour)
	h.observe(adoptPR(7, "aaa", labels...), "check-failing:unit")
	key := stageKey("acme", "widget", 7)
	if rec, _ := h.e.stageStoreOrShared().Get(key); !rec.AdoptedInPlace() {
		t.Fatalf("setup: not adopted in place: %+v", rec)
	}
	if len(h.sink.abandons) != 1 {
		t.Fatalf("setup: abandons = %v", h.sink.abandons)
	}

	owner.Store(true)
	h.clock.advance(time.Minute)
	h.api.reset()
	res := h.observe(adoptPR(7, "aaa", "stage/074-adopted-by-hive", "role/contributor", "author/clanker"), "check-failing:unit")
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.AdoptedHead != "" || rec.AdoptedInPlace() || rec.Stage == stagelabels.AdoptedByHive {
		t.Fatalf("adoption kept: %+v", rec)
	}
	if len(h.sink.revoked) != 1 || h.sink.revoked[0].PR != 7 || h.sink.revoked[0].Author != "mallory" {
		t.Fatalf("revoked = %+v", h.sink.revoked)
	}
	if res.Comments < 1 {
		t.Fatalf("no given-back note: %+v", res)
	}
	if notes := givenBackNotes(h.api); len(notes) != 1 || !strings.Contains(notes[0], "head=aaa") || !strings.Contains(notes[0], "@mallory") {
		t.Fatalf("given-back notes = %q", notes)
	}
}

func givenBackNotes(api *stageAPI) []string {
	var out []string
	for _, c := range api.comments {
		if strings.HasPrefix(c, AdoptionGivenBackMarker) {
			out = append(out, c)
		}
	}
	return out
}

// adoptedPersonHarness returns a harness whose PR 7 was adopted in place while
// the owner lookup was short, then flips the lookup back so the next pass
// reads the PR as a person's.
func adoptedPersonHarness(t *testing.T) (*adoptHarness, func(), string) {
	t.Helper()
	var owner atomic.Bool
	p := adoptPolicy()
	p.AdoptInPlace = true
	p.OwnerAuthor = func(login string) bool { return owner.Load() && login == "mallory" }
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	h.clock.advance(2 * time.Hour)
	h.observe(adoptPR(7, "aaa", labels...), "check-failing:unit")
	key := stageKey("acme", "widget", 7)
	if rec, _ := h.e.stageStoreOrShared().Get(key); !rec.AdoptedInPlace() {
		t.Fatalf("setup: not adopted in place: %+v", rec)
	}
	owner.Store(true)
	h.clock.advance(time.Minute)
	h.api.reset()
	return h, done, key
}

// A failed note must not lose the hand-back: the adoption stays recorded so
// the next pass retries, and only then is the PR given back.
func TestGivenBackNoteFailureKeepsAdoptionForRetry(t *testing.T) {
	h, done, key := adoptedPersonHarness(t)
	defer done()
	live := []string{"stage/074-adopted-by-hive", "role/contributor", "author/clanker"}

	h.adopt.failComments = true
	if _, err := h.observeErr(adoptPR(7, "aaa", live...), "check-failing:unit"); err == nil {
		t.Log("sweep swallowed the note failure; the adoption must still be intact")
	}
	if rec, _ := h.e.stageStoreOrShared().Get(key); !rec.AdoptedInPlace() {
		t.Fatalf("adoption cleared although the note failed: %+v", rec)
	}
	if len(h.sink.revoked) != 0 {
		t.Fatalf("abandon revoked although the note failed: %+v", h.sink.revoked)
	}

	h.adopt.failComments = false
	h.observe(adoptPR(7, "aaa", live...), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptedInPlace() {
		t.Fatalf("adoption kept after the retry: %+v", rec)
	}
	if len(h.sink.revoked) != 1 || len(givenBackNotes(h.api)) != 1 {
		t.Fatalf("revoked = %+v, notes = %q", h.sink.revoked, givenBackNotes(h.api))
	}
}

// The same head given back a second time (the owner lookup flapped again)
// does not post a second note.
func TestGivenBackNoteIsNotRepeatedAtTheSameHead(t *testing.T) {
	h, done, key := adoptedPersonHarness(t)
	defer done()
	h.adopt.issueComments = map[int][]map[string]any{7: {{"body": AdoptionGivenBackComment(stageObservation{HeadSHA: "aaa", Author: "mallory"})}}}

	h.observe(adoptPR(7, "aaa", "stage/074-adopted-by-hive", "role/contributor", "author/clanker"), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptedInPlace() {
		t.Fatalf("adoption kept: %+v", rec)
	}
	if len(h.sink.revoked) != 1 {
		t.Fatalf("revoked = %+v", h.sink.revoked)
	}
	if notes := givenBackNotes(h.api); len(notes) != 0 {
		t.Fatalf("repeat note posted: %q", notes)
	}
}

// An operator's Adopt now over an owner's PR is a decision and stays.
func TestOperatorInPlaceAdoptionOfPersonIsNotGivenBack(t *testing.T) {
	prev := stagelabels.Record{AdoptedHead: "aaa", AdoptMode: stagelabels.AdoptModeInPlace, AdoptReason: AdoptReasonOperator}
	obs := stageObservation{HeadSHA: "aaa", Author: "mallory"}
	p := adoptPolicy()
	p.OwnerAuthor = func(string) bool { return true }
	if mistakenInPlaceAdoption(prev, obs, p) {
		t.Fatal("operator-requested adoption given back")
	}
	prev.AdoptReason = AdoptReasonGrace
	if !mistakenInPlaceAdoption(prev, obs, p) {
		t.Fatal("automatic adoption of a person's PR not given back")
	}
	obs.HeadSHA = "bbb"
	if mistakenInPlaceAdoption(prev, obs, p) {
		t.Fatal("moved head given back")
	}
}
