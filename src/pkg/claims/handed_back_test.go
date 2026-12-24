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
