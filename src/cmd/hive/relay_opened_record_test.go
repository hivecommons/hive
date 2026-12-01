package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A relay-opened PR seen once inside the audit window stays the hive's after
// it ages out, also across a restart (#20638). Without the durable record a
// PAT hive's old PR counted as a person's and the guard refused lane writes.
func TestReviewThreadOwners_OldRelayOpenedPRKeptPastAuditWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-opened-prs.jsonl")
	now := time.Now()
	window := map[string]string{"o/r#7": "scanner"}
	owners := &reviewThreadOwners{
		org:    func() string { return "o" },
		load:   func(string, time.Time) map[string]string { return window },
		now:    func() time.Time { return now },
		record: newRelayOpenedRecord(path),
	}
	if agent, ok := owners.owner("o/r", 7); !ok || agent != "scanner" {
		t.Fatalf("PR inside the window: owner=%q ok=%v", agent, ok)
	}
	// The PR ages out of the audit window.
	window = map[string]string{}
	now = now.Add(auditPRAttributionWindow + reviewThreadOwnersTTL)
	if agent, ok := owners.owner("o/r", 7); !ok || agent != "scanner" {
		t.Fatalf("PR past the audit window not recognised: owner=%q ok=%v", agent, ok)
	}
	// A restart reads the record back from disk.
	restarted := relayOpenedFromOwners(&reviewThreadOwners{
		org:    func() string { return "o" },
		load:   func(string, time.Time) map[string]string { return nil },
		now:    time.Now,
		record: newRelayOpenedRecord(path),
	})
	if !restarted("O/R", 7) {
		t.Fatal("relay-opened PR not recognised after a restart")
	}
	if restarted("o/r", 8) || restarted("o/other", 7) {
		t.Fatal("a PR the relay never opened counted as the hive's")
	}
}

func TestRelayOpenedRecord_AppendsOnceAndSkipsMalformed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "relay-opened-prs.jsonl")
	r := newRelayOpenedRecord(path)
	r.remember(map[string]string{"o/r#1": "scanner", "o/r#2": "", "": "x"})
	r.remember(map[string]string{"O/R#1": "scanner"})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 1 {
		t.Fatalf("record has %d lines, want 1:\n%s", n, data)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("not json\n{\"pr\":\"o/r#3\",\"agent\":\"\"}\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	fresh := newRelayOpenedRecord(path)
	if agent, ok := fresh.owner("o/r#1"); !ok || agent != "scanner" {
		t.Fatalf("o/r#1: owner=%q ok=%v", agent, ok)
	}
	for _, pr := range []string{"o/r#2", "o/r#3"} {
		if _, ok := fresh.owner(pr); ok {
			t.Fatalf("%s must not count as relay-opened", pr)
		}
	}
}

// An unwritable record still answers in memory and writes again later.
func TestRelayOpenedRecord_WriteFailureKeptInMemoryAndRetried(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRelayOpenedRecord(filepath.Join(blocker, "relay-opened-prs.jsonl"))
	r.remember(map[string]string{"o/r#1": "scanner"})
	if _, ok := r.owner("o/r#1"); !ok {
		t.Fatal("unsaved PR not answered in memory")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	r.remember(map[string]string{"o/r#1": "scanner"})
	if _, ok := newRelayOpenedRecord(r.path).owner("o/r#1"); !ok {
		t.Fatal("unsaved PR not written on the next remember")
	}
}

// A nil record (no durable store wired) answers nothing and never panics.
func TestRelayOpenedRecord_NilIsEmpty(t *testing.T) {
	var r *relayOpenedRecord
	r.remember(map[string]string{"o/r#1": "scanner"})
	if _, ok := r.owner("o/r#1"); ok {
		t.Fatal("nil record answered")
	}
}

// PRs already past the audit window when the record is first created are
// seeded from the whole audit trail, once; an existing record is not
// re-seeded (#20638 review).
func TestReviewThreadOwners_BackfillsOldPRsWhenRecordIsNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-opened-prs.jsonl")
	var fullScans int
	load := func(_ string, since time.Time) map[string]string {
		if since.IsZero() {
			fullScans++
			return map[string]string{"o/r#3": "scanner"}
		}
		return map[string]string{}
	}
	owners := &reviewThreadOwners{
		org:    func() string { return "o" },
		load:   load,
		now:    time.Now,
		record: newRelayOpenedRecord(path),
	}
	if agent, ok := owners.owner("o/r", 3); !ok || agent != "scanner" {
		t.Fatalf("pre-rollout PR not backfilled: owner=%q ok=%v", agent, ok)
	}
	owners.owner("o/r", 4)
	if fullScans != 1 {
		t.Fatalf("full audit scans = %d, want 1", fullScans)
	}
	restarted := &reviewThreadOwners{
		org:    func() string { return "o" },
		load:   load,
		now:    time.Now,
		record: newRelayOpenedRecord(path),
	}
	if _, ok := restarted.owner("o/r", 3); !ok {
		t.Fatal("backfilled PR lost across a restart")
	}
	if fullScans != 1 {
		t.Fatalf("existing record re-seeded: full audit scans = %d, want 1", fullScans)
	}
}
