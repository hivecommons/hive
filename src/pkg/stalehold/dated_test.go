package stalehold

import (
	"path/filepath"
	"testing"
	"time"
)

// The #17004 shape: an issue held until a cutover date written in its title.
const datedTitle = "RFC: cut over Crux development to hivecommons/crux on 2026-11-16"

var datedPin = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

func datedObs(title string) DatedObservation {
	return DatedObservation{Repo: testRepo, Number: testNumber, Type: "issue", Title: title, Labels: []string{"hold"}}
}

func TestPinnedDate(t *testing.T) {
	for title, want := range map[string]string{
		datedTitle:                               "2026-11-16",
		"hold until 2026-11-16, then 2026-12-01": "2026-12-01",
		"2026-01-05: freeze":                     "2026-01-05",
		"bump to v2026-11-16":                    "",
		"build 12026-11-161":                     "",
		"not a date 2026-13-45":                  "",
		"no date here":                           "",
	} {
		got, ok := PinnedDate(title)
		if want == "" {
			if ok {
				t.Errorf("PinnedDate(%q) = %v, want none", title, got)
			}
			continue
		}
		if !ok || got.Format(time.DateOnly) != want {
			t.Errorf("PinnedDate(%q) = %v %v, want %s", title, got, ok, want)
		}
	}
}

func TestDatedHoldRaisedOnceAfterTheDatePasses(t *testing.T) {
	s := LoadDated("")
	o := []DatedObservation{datedObs(datedTitle)}
	if got := s.Sweep(o, datedPin.Add(12*time.Hour)); len(got) != 0 {
		t.Fatalf("raised on the pinned day itself: %+v", got)
	}
	// Three weeks later, as on #17004: raised on the first pass.
	at := datedPin.Add(22 * 24 * time.Hour)
	got := s.Sweep(o, at)
	if len(got) != 1 {
		t.Fatalf("want one reconciliation, got %+v", got)
	}
	a := got[0]
	if a.Repo != testRepo || a.Number != testNumber || a.Type != "issue" || a.PinnedKey() != "2026-11-16" || a.Overdue != 21*24*time.Hour {
		t.Fatalf("unexpected action %+v", a)
	}
	// Undelivered: proposed again.
	if got := s.Sweep(o, at.Add(time.Minute)); len(got) != 1 {
		t.Fatalf("an undelivered reconciliation must be retried, got %+v", got)
	}
	s.MarkNotified(testRepo, testNumber, a.PinnedKey())
	if got := s.Sweep(o, at.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("raised again for the same date: %+v", got)
	}
	// Re-pinned to a later date that has also passed: raised again.
	repinned := []DatedObservation{datedObs("cut over on 2026-11-30")}
	if got := s.Sweep(repinned, at.Add(2*time.Hour)); len(got) != 1 || got[0].PinnedKey() != "2026-11-30" {
		t.Fatalf("a re-pin must re-arm, got %+v", got)
	}
}

func TestDatedHoldFutureOrUndatedIsQuietAndForgotten(t *testing.T) {
	s := LoadDated("")
	at := datedPin.Add(48 * time.Hour)
	if got := s.Sweep([]DatedObservation{datedObs(datedTitle)}, at); len(got) != 1 {
		t.Fatalf("want one reconciliation, got %+v", got)
	}
	s.MarkNotified(testRepo, testNumber, "2026-11-16")
	// Re-pinned into the future: quiet, and the entry is dropped.
	if got := s.Sweep([]DatedObservation{datedObs("cut over on 2027-01-04")}, at); len(got) != 0 {
		t.Fatalf("future pin raised: %+v", got)
	}
	if len(s.entries) != 0 {
		t.Fatalf("future pin kept an entry: %v", s.entries)
	}
	if got := s.Sweep([]DatedObservation{datedObs("no date"), {Repo: "", Number: 1, Title: datedTitle}, {Repo: testRepo, Title: datedTitle}}, at); len(got) != 0 {
		t.Fatalf("undated or invalid items raised: %+v", got)
	}
	s.MarkNotified(testRepo, 99, "2026-11-16") // unknown item: no-op
}

func TestDatedHoldLedgerPersistsAndPrunes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics", "dated-holds.json")
	s := LoadDated(path)
	at := datedPin.Add(48 * time.Hour)
	o := []DatedObservation{datedObs(datedTitle)}
	if got := s.Sweep(o, at); len(got) != 1 {
		t.Fatalf("want one reconciliation, got %+v", got)
	}
	s.MarkNotified(testRepo, testNumber, "2026-11-16")
	reloaded := LoadDated(path)
	if got := reloaded.Sweep(o, at.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("restart re-raised a delivered reconciliation: %+v", got)
	}
	reloaded.Sweep(nil, at.Add(PruneAfter+2*time.Hour))
	if len(reloaded.entries) != 0 {
		t.Fatalf("unseen entry not pruned: %v", reloaded.entries)
	}
	if got := LoadDated(filepath.Join(t.TempDir(), "missing.json")); len(got.entries) != 0 {
		t.Fatal("missing ledger must load empty")
	}
}
