package prnotice

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The last branches the coverage gate wants: the caps that only a busy
// hive reaches, the retry paths that reuse a stored payload, the digest
// retry, and the store behaviours a hand-edited file exposes.

func TestStoreCapsItsOversizedCollections(t *testing.T) {
	st := OpenStore("", testLogger())
	st.mu.Lock()
	for i := 0; i <= maxLedger; i++ {
		st.doc.Ledger[fmt.Sprintf("k%d", i)] = &LedgerEntry{}
	}
	st.trimLedgerLocked()
	ledger := len(st.doc.Ledger)
	for i := 0; i <= maxPending; i++ {
		st.doc.Pending = append(st.doc.Pending, PendingItem{
			Occurrence: fmt.Sprintf("p%d", i), Repo: "acme/hive", Number: 1,
			DueAt: time.Unix(int64(i), 0),
		})
	}
	st.mu.Unlock()

	if ledger != maxLedger {
		t.Fatalf("ledger = %d after the trim; want %d", ledger, maxLedger)
	}
	if err := st.PutPending(PendingItem{
		Occurrence: "newest", Repo: "acme/hive", Number: 2, DueAt: time.Now(),
	}); err != nil {
		t.Fatalf("PutPending: %v", err)
	}
	if got := len(st.Pendings()); got != maxPending {
		t.Fatalf("pending = %d after the cap; want %d", got, maxPending)
	}
}

func TestStoreViewsSkipNilRows(t *testing.T) {
	st := OpenStore("", testLogger())
	st.mu.Lock()
	st.doc.Users["nil-user"] = nil
	st.doc.Users["blank-user"] = &UserPrefs{}
	st.doc.Bursts["nil-window"] = nil
	st.mu.Unlock()

	if got := len(st.Users()); got != 0 {
		t.Fatalf("Users = %d; want nil and blank rows skipped", got)
	}
	if got := len(st.Bursts()); got != 0 {
		t.Fatalf("Bursts = %d; want a nil window skipped", got)
	}
	if dropped := st.Prune(time.Now()); dropped != 1 {
		t.Fatalf("Prune dropped %d; want the one nil window", dropped)
	}
}

func TestPruneDropsAWholeDigestForAStalePR(t *testing.T) {
	st := OpenStore("", testLogger())
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if err := st.AddDigest("ops", DigestItem{Occurrence: "only", Repo: "acme/hive", Number: 1}); err != nil {
		t.Fatalf("AddDigest: %v", err)
	}
	if err := st.MarkTerminal(TerminalRecord{Repo: "acme/hive", Number: 1, At: now.Add(-31 * 24 * time.Hour)}); err != nil {
		t.Fatalf("MarkTerminal: %v", err)
	}
	st.Prune(now)
	if got := st.DigestItems("ops"); len(got) != 0 {
		t.Fatalf("digest items = %+v; want the empty digest removed", got)
	}
}

func TestOpenStoreUnreadableFileLoadsEmpty(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not bind root")
	}
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	if err := os.WriteFile(path, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	st := OpenStore(path, testLogger())
	if got := len(st.Users()); got != 0 {
		t.Fatalf("users = %d; want an unreadable file to load empty", got)
	}
}

func TestUnwritableStorePathDoesNotSend(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	h := newHarness(t, testOptions{path: filepath.Join(blocker, "pr-notices.json"), settle: -1})
	// The save fails, but the in-memory prefs still drive the audience.
	_ = h.eng.Store().SetPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	if got := h.sender.count(); got != 0 {
		t.Fatalf("sends = %d with an unpersistable ledger; want 0 (no unrecorded send)", got)
	}
}

func TestDefaultBurstPeriod(t *testing.T) {
	eng, err := New(Options{Sender: SenderFunc(func(ChannelRef, string, string, int) error { return nil }), BurstThreshold: 3})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if eng.opts.BurstPeriod != DefaultBurstPeriod {
		t.Fatalf("burst period = %v; want %v", eng.opts.BurstPeriod, DefaultBurstPeriod)
	}
}

func TestAuditRowDefaultsItsTime(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.eng.auditRow(AuditRow{Action: ActionSent})
	rows := h.audit.all()
	if len(rows) != 1 || rows[0].At.IsZero() {
		t.Fatalf("rows = %+v; want one row stamped with the clock", rows)
	}
}

func TestFlushForgetsAnUnsummarisedWindow(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 5, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	if got := len(h.eng.Store().Bursts()); got != 1 {
		t.Fatalf("burst windows = %d; want 1", got)
	}
	h.clock.Advance(2 * time.Minute)
	h.flush(visits{})
	if got := len(h.eng.Store().Bursts()); got != 0 {
		t.Fatalf("burst windows after the period = %d; want 0 (no summary needed)", got)
	}
	if got := h.sender.count(); got != 1 {
		t.Fatalf("sends = %d; want just the individual notice", got)
	}
}

func TestRehandleAfterFailureRetriesTheStoredPayload(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#3"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.sender.fail = func(attempt int, _ ChannelRef) error {
		if attempt == 1 {
			return errors.New("connection refused")
		}
		return nil
	}
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	// The same occurrence arrives again: the stored payload is retried
	// instead of a second rendering.
	h.mustHandle(TransitionMerged, mergeAttrs(3))
	msgs := h.sender.sent()
	if len(msgs) != 1 {
		t.Fatalf("sends = %d; want one successful retry", len(msgs))
	}
	if !strings.Contains(msgs[0].Body, "merged by: clubanderson") || !strings.Contains(msgs[0].Body, "for: @ops") {
		t.Fatalf("the retry lost the stored payload:\n%s", msgs[0].Body)
	}
}

func TestAQueuedOccurrenceIsDeduped(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1, burstThreshold: 1, burstPeriod: time.Minute})
	h.setPrefs(userPrefs("ops", []string{"acme/hive#1", "acme/hive#2"}, map[string]EventPref{EventMerged: ntfyPref()}))
	h.mustHandle(TransitionMerged, mergeAttrs(1))
	h.mustHandle(TransitionMerged, mergeAttrs(2))
	before := h.sender.count()
	h.mustHandle(TransitionMerged, mergeAttrs(2))
	if got := h.sender.count(); got != before {
		t.Fatalf("a queued occurrence was sent again: %d -> %d", before, got)
	}
	if got := len(h.audit.withReason(ReasonDedupe)); got != 1 {
		t.Fatalf("dedupe rows = %d; want 1", got)
	}
}

func TestRetryOfADigestEntry(t *testing.T) {
	h := newHarness(t, testOptions{settle: -1})
	now := h.clock.Now()
	occ := Occurrence(string(TransitionMerged), "acme/hive", 3, "", now)
	ref := ChannelRef{Kind: ChannelEmailDigest}
	if err := h.eng.Store().PutLedger(LedgerKey(occ, ref), LedgerEntry{
		State: StateFailed, Occurrence: occ, Channel: ref.Key(), Event: EventMerged,
		Repo: "acme/hive", Number: 3, Users: []string{"ops"},
		Title: "t", Body: "b", Attempts: 1, At: now,
	}); err != nil {
		t.Fatalf("PutLedger: %v", err)
	}
	h.flush(visits{})
	items := h.eng.Store().DigestItems("ops")
	if len(items) != 1 {
		t.Fatalf("digest items = %d; want the retried entry queued", len(items))
	}
	entry, _ := h.eng.Store().Ledger(LedgerKey(occ, ref))
	if entry.State != StateSent {
		t.Fatalf("ledger state = %q; want sent", entry.State)
	}
}
