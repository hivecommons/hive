package claims

import (
	"path/filepath"
	"testing"
	"time"
)

// The assignment a person's claim was read from is still on the issue after the
// claim is released by hand; it must not claim the issue again.
func TestHandedBackSurvivesARestartAndYieldsToANewSignal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	l, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	assigned := time.Now().Add(-time.Hour)
	l.NoteHandedBack(Claim{Repo: "acme/repo", Issue: 3, Holder: "alice", Kind: KindHuman})
	l.NoteHandedBack(Claim{Repo: "acme/repo", Issue: 4, Holder: "bob", Kind: KindContributor})
	if l, err = New(path, DefaultPolicy(), Hooks{}); err != nil {
		t.Fatal(err)
	}
	if !l.HandedBackSince("acme/repo", 3, "Alice", assigned) {
		t.Fatal("the released claim counts again")
	}
	if l.HandedBackSince("acme/repo", 3, "alice", time.Now().Add(time.Hour)) || l.HandedBackSince("acme/repo", 3, "carol", assigned) || l.HandedBackSince("acme/repo", 4, "bob", assigned) {
		t.Fatal("a newer signal, another person or a worker's claim was treated as released")
	}
}

// A release decided on what the issue showed at a given moment withdraws only
// the signals made before it: a `/claim` posted while the release was under
// way is a new claim.
func TestHandedBackAtLeavesALaterSignalStanding(t *testing.T) {
	l, err := New(filepath.Join(t.TempDir(), "claims.json"), DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	decided := time.Now().Add(-time.Minute)
	l.NoteHandedBackAt(Claim{Repo: "acme/repo", Issue: 3, Holder: "alice", Kind: KindHuman}, decided)
	if !l.HandedBackSince("acme/repo", 3, "alice", decided.Add(-time.Hour)) {
		t.Fatal("the signal the release was decided on still claims the issue")
	}
	if l.HandedBackSince("acme/repo", 3, "alice", decided.Add(10*time.Second)) {
		t.Fatal("a /claim posted after the release was decided was withdrawn with the old one")
	}
	// A moment that has not come yet is read as now.
	l.NoteHandedBackAt(Claim{Repo: "acme/repo", Issue: 5, Holder: "alice", Kind: KindHuman}, time.Now().Add(time.Hour))
	if l.HandedBackSince("acme/repo", 5, "alice", time.Now().Add(time.Minute)) {
		t.Fatal("a release dated in the future withdraws signals that are not made yet")
	}
}

// When the no-evidence rule first judged a person's claim is recorded once,
// survives a restart, and is forgotten while the rule is off.
func TestPersonRuleStartIsRecordedOnceAndSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	l, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if !l.PersonRuleStarted().IsZero() {
		t.Fatal("a new ledger already has a rule start")
	}
	first := time.Now().Add(-time.Hour).Truncate(time.Second)
	if got := l.PersonRuleStart(first); !got.Equal(first) {
		t.Fatalf("first start = %v, want %v", got, first)
	}
	if got := l.PersonRuleStart(first.Add(time.Hour)); !got.Equal(first) {
		t.Fatalf("a later pass moved the start to %v", got)
	}
	if l, err = New(path, DefaultPolicy(), Hooks{}); err != nil {
		t.Fatal(err)
	}
	if got := l.PersonRuleStarted(); !got.Equal(first) {
		t.Fatalf("after a restart the start = %v, want %v", got, first)
	}
	l.ClearPersonRuleStart()
	if l, err = New(path, DefaultPolicy(), Hooks{}); err != nil {
		t.Fatal(err)
	}
	if !l.PersonRuleStarted().IsZero() {
		t.Fatal("the start was not forgotten")
	}
}

// A claim whose time ran out is over: the `/claim` it was read from does not
// start another one. hivecommons/hive#27875 expired after four hours and was
// claimed again nine minutes later, dated by the same old comment.
func TestAnExpiredPersonsClaimIsNotReadAgain(t *testing.T) {
	start := time.Now()
	now := start
	path := filepath.Join(t.TempDir(), "claims.json")
	l, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	l.SetNow(func() time.Time { return now })
	if _, err := l.Claim(Request{Repo: "acme/repo", Issue: 3, Holder: "alice", Kind: KindHuman, ClaimedAt: start.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if l.HandedBackSince("acme/repo", 3, "alice", start.Add(-time.Minute)) {
		t.Fatal("a live claim reads as ended")
	}
	now = start.Add(DefaultHumanTTL + time.Minute)
	l.Expire()
	again, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	for name, led := range map[string]*Ledger{"this process": l, "after a restart": again} {
		if !led.HandedBackSince("acme/repo", 3, "alice", start.Add(-time.Minute)) {
			t.Errorf("%s: the old /claim still counts after its claim expired", name)
		}
		if led.HandedBackSince("acme/repo", 3, "alice", now) {
			t.Errorf("%s: a /claim made after the expiry does not count", name)
		}
	}
}

// The drafts a person's claim ended for are remembered across a restart, until a
// person holds the issue again. A worker's claim does not hide them: that worker
// is told to start from them.
func TestIdleDraftReleaseIsRememberedUntilAPersonClaimsAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	l, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	ended := Claim{Repo: "acme/repo", Issue: 3, Holder: "alice", Kind: KindHuman}
	l.NoteIdleDrafts(ended, []int{9}, time.Hour) // no end is remembered yet
	l.NoteHandedBack(ended)
	l.NoteIdleDrafts(ended, nil, time.Hour)
	l.NoteIdleDrafts(Claim{Repo: "acme/repo", Issue: 3, Holder: "bob", Kind: KindHuman}, []int{9}, time.Hour)
	if h, ok := l.IdleDraftRelease("acme/repo", 3); ok {
		t.Fatalf("a claim that ended for no draft reads %+v", h)
	}
	l.NoteIdleDrafts(ended, []int{9, 10}, time.Hour)
	if l, err = New(path, DefaultPolicy(), Hooks{}); err != nil {
		t.Fatal(err)
	}
	h, ok := l.IdleDraftRelease(" acme/repo ", 3)
	if !ok || h.Holder != "alice" || len(h.Drafts) != 2 || h.Drafts[0] != 9 || h.Idle != time.Hour {
		t.Fatalf("after a restart: %+v, %v; want alice's drafts 9 and 10 after an hour", h, ok)
	}
	if _, ok := l.IdleDraftRelease("acme/repo", 4); ok {
		t.Fatal("another issue has a release")
	}
	if _, err := l.Claim(Request{Repo: "acme/repo", Issue: 3, Holder: "carol", HolderID: "carol", Kind: KindContributor}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.IdleDraftRelease("acme/repo", 3); !ok {
		t.Fatal("a worker's claim hid the draft from that worker's prompt")
	}
	if _, err := l.Claim(Request{Repo: "acme/repo", Issue: 3, Holder: "alice", Kind: KindHuman}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.IdleDraftRelease("acme/repo", 3); ok {
		t.Fatal("alice holds the issue again and it still reads as released")
	}
	var none *Ledger
	none.NoteIdleDrafts(ended, []int{9}, time.Hour)
	if _, ok := none.IdleDraftRelease("acme/repo", 3); ok {
		t.Fatal("no ledger remembers a release")
	}
}
