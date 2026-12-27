package stagelabels

import (
	"path/filepath"
	"testing"
	"time"
)

// TestStallFallbackLedger: the per-reason, per-head ledger the stall-budget
// fallback reads is written only on an existing record, keys the reason by
// its class, restarts at a new head and survives a reload.
func TestStallFallbackLedger(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s := NewStore(filepath.Join(t.TempDir(), "stage.json"), func() time.Time { return now })
	key := Key("hivecommons/crux", 210)

	// No record, no ledger entry: the fallback never creates a record.
	s.NoteStallFallback(key, "author-permission-missing", "abc123", "adopt", "", 3, now)
	if _, ok := s.Get(key); ok {
		t.Fatal("NoteStallFallback must not create a record")
	}

	s.ObserveHead(key, "abc123", NeedsDecision, "author-permission-missing")
	rec, ok := s.Get(key)
	if !ok {
		t.Fatal("record missing after ObserveHead")
	}
	if len(rec.History) != 1 || rec.History[len(rec.History)-1].Head != "abc123" {
		t.Fatalf("history = %+v, want the hop to carry head abc123", rec.History)
	}
	if _, ok := rec.StallFallbackFor("author-permission-missing", "abc123"); ok {
		t.Fatal("a fresh record has no ledger entry")
	}

	// The reason is stored by its class, so a parenthesised detail matches.
	s.NoteStallFallback(key, "author-permission-missing(detail)", "abc123", "adopt", "", 3, now)
	rec, _ = s.Get(key)
	if rec.StallReason != "author-permission-missing" || rec.StallCycles != 3 || rec.StallAt != now {
		t.Fatalf("ledger = %+v, want reason class, 3 cycles and the time", rec)
	}
	if action, ok := rec.StallFallbackFor("author-permission-missing", "abc123"); !ok || action != "adopt" {
		t.Fatalf("StallFallbackFor = (%q, %v), want adopt", action, ok)
	}
	// A new head restarts the budget; a different reason does not match.
	if _, ok := rec.StallFallbackFor("author-permission-missing", "def456"); ok {
		t.Fatal("a different head must not reuse the ledger")
	}
	if _, ok := rec.StallFallbackFor("check-failing:unit", "abc123"); ok {
		t.Fatal("a different reason must not reuse the ledger")
	}
	// An issue (no head) matches by reason alone.
	if _, ok := rec.StallFallbackFor("author-permission-missing", ""); !ok {
		t.Fatal("an empty head should match the ledger by reason")
	}

	// A blank action never replaces the recorded fallback.
	s.NoteStallFallback(key, "author-permission-missing", "abc123", "  ", "", 9, now)
	if rec, _ := s.Get(key); rec.StallAction != "adopt" {
		t.Fatalf("StallAction = %q, want the earlier adopt", rec.StallAction)
	}

	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	reloaded := NewStore(s.path, func() time.Time { return now })
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	rec, ok = reloaded.Get(key)
	if !ok {
		t.Fatal("record missing after reload")
	}
	if action, ok := rec.StallFallbackFor("author-permission-missing", "abc123"); !ok || action != "adopt" {
		t.Fatalf("after reload StallFallbackFor = (%q, %v), want adopt", action, ok)
	}
}

// TestStallFallbackLedgerKeepsAlternatingReasonsOnSameHead: the ledger must
// remember a completed fallback per reason class on the current head, so two
// reasons alternating on one commit cannot each re-run a terminal handoff
// (hivecommons/hive#25930).
func TestStallFallbackLedgerKeepsAlternatingReasonsOnSameHead(t *testing.T) {
	now := time.Date(2026, 12, 21, 17, 26, 2, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "stage.json")
	s := NewStore(path, func() time.Time { return now })
	key := Key("projectbluefin/server", 763)
	const head = "d1681d90bc2db6ba91d9265fb01e9039bbf888d8"
	const forkReason = "adoption-stalled:fork-rehome-refused"
	const labelReason = "label:needs-human"
	s.ObserveHead(key, head, NeedsDecision, forkReason)
	s.NoteStallFallback(key, forkReason, head, StallActionNeedsHuman, "", 3, now)
	now = now.Add(3*time.Minute + 34*time.Second)
	s.NoteStallFallback(key, labelReason, head, StallActionNeedsHuman, "", 3, now)

	assertRemembered := func(s *Store) {
		t.Helper()
		rec, ok := s.Get(key)
		if !ok {
			t.Fatal("stall fallback record missing")
		}
		for _, reason := range []string{forkReason, labelReason} {
			if action, ok := rec.StallFallbackFor(reason, head); !ok || action != StallActionNeedsHuman {
				t.Fatalf("StallFallbackFor(%q) = (%q, %t), want (\"needs-human\", true)", reason, action, ok)
			}
			if _, ok := rec.StallFallbackFor(reason, "new-head"); ok {
				t.Fatalf("new head inherited fallback for %q", reason)
			}
		}
	}
	assertRemembered(s)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	reloaded := NewStore(path, func() time.Time { return now })
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	assertRemembered(reloaded)
}
