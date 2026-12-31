package escalation

import (
	"path/filepath"
	"testing"
)

// TestRedHeadRefTrackedAndCleared pins the head-branch half of the red-head
// ledger: ObserveRed records it alongside CurRedSHA (so a caller that knows
// only the PR — the merge watcher's re-engagement hook — can refuse a
// forward-merge sync branch, hivecommons/hive#29094), a new red head replaces
// it, a green pass clears it, and an untracked PR reads empty.
func TestRedHeadRefTrackedAndCleared(t *testing.T) {
	s := Load(filepath.Join(t.TempDir(), "l.json"))
	red := func(head, headRef string) Observation {
		return Observation{Repo: "o/r", Number: 1, HeadSHA: head, HeadRef: headRef, Red: true, FailingChecks: []string{"build"}}
	}

	if got := s.RedHeadRef("o/r", 1); got != "" {
		t.Fatalf("untracked PR RedHeadRef = %q, want empty", got)
	}
	s.ObserveRed([]Observation{red("a", "scanner/sync-v5-to-v6-9919")})
	if got := s.RedHeadRef("o/r", 1); got != "scanner/sync-v5-to-v6-9919" {
		t.Fatalf("RedHeadRef = %q, want the observed head branch", got)
	}
	s.ObserveRed([]Observation{red("b", "scanner/fix-29095")})
	if got := s.RedHeadRef("o/r", 1); got != "scanner/fix-29095" {
		t.Fatalf("RedHeadRef after a new red head = %q, want the replacement branch", got)
	}
	s.ObserveRed([]Observation{{Repo: "o/r", Number: 1, HeadSHA: "c"}})
	if got := s.RedHeadRef("o/r", 1); got != "" {
		t.Fatalf("RedHeadRef after a green pass = %q, want empty", got)
	}
}
