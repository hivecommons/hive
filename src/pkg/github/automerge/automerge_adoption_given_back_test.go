package automerge

import (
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
