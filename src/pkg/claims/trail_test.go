package claims

import (
	"testing"
	"time"
)

// The actor trail is appended to the existing claim ledger record: the claim
// gate's Claim write records who claimed, and the pipeline's filed events
// extend the same per-issue record rather than a parallel store.
func TestTrailAppendsAndDeduplicates(t *testing.T) {
	l, _ := newTestLedger(t, Hooks{})
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	l.RecordTrail("o/r", 101, TrailEntry{Stage: TrailStageFiled, Role: TrailRoleDecomposer, Actor: "scanner", RootRepo: "o/r", Root: 100, At: at})
	l.RecordTrail("o/r", 101, TrailEntry{Stage: TrailStageFiled, Role: TrailRoleDecomposer, Actor: "scanner", RootRepo: "o/r", Root: 100, At: at.Add(time.Minute)})

	got := l.Trail("o/r", 101)
	if len(got) != 1 {
		t.Fatalf("trail = %+v, want the duplicate filed entry collapsed", got)
	}
	if got[0].Actor != "scanner" || got[0].Root != 100 {
		t.Fatalf("filed entry = %+v, want scanner on root 100", got[0])
	}
}

// A claim written through the ordinary gate records the claiming actor, so
// the trail is populated by the record the gate already persists.
func TestTrailRecordsClaimActor(t *testing.T) {
	l, _ := newTestLedger(t, Hooks{})
	if _, err := l.Claim(Request{Repo: "o/r", Issue: 100, Holder: "architect", Kind: KindAgent}); err != nil {
		t.Fatal(err)
	}
	got := l.Trail("o/r", 100)
	if len(got) != 1 || got[0].Stage != TrailStageClaimed || got[0].Actor != "architect" {
		t.Fatalf("trail = %+v, want one claimed entry by architect", got)
	}
	// A renewal is the same hold, not a new actor event.
	if _, err := l.Claim(Request{Repo: "o/r", Issue: 100, Holder: "architect", Kind: KindAgent}); err != nil {
		t.Fatal(err)
	}
	if got := l.Trail("o/r", 100); len(got) != 1 {
		t.Fatalf("renewal appended %d entries, want 1", len(got))
	}
}

func TestTrailClaimedAndConsolidatedSurvivePersist(t *testing.T) {
	path := t.TempDir() + "/claims.json"
	l, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	l.RecordTrail("o/r", 100, TrailEntry{Stage: TrailStageFiled, Role: TrailRoleDecomposer, Actor: "scanner", RootRepo: "o/r", Root: 100})
	l.RecordTrail("o/r", 100, TrailEntry{Stage: TrailStageConsolidated, Role: TrailRoleConsolidator, Actor: "bundle", PRRepo: "o/r", PR: 200, Children: []int{101, 102}})
	// Force a save through a claim transition.
	if _, err := l.Claim(Request{Repo: "o/r", Issue: 100, Holder: "architect", Kind: KindAgent}); err != nil {
		t.Fatal(err)
	}

	reloaded, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.Trail("o/r", 100)
	if len(got) != 3 {
		t.Fatalf("reloaded trail = %+v, want 3 entries", got)
	}
	if got[1].Stage != TrailStageConsolidated || got[1].PR != 200 || len(got[1].Children) != 2 {
		t.Fatalf("reloaded consolidate entry = %+v", got[1])
	}
}
