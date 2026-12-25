package claims

import (
	"path/filepath"
	"testing"
	"time"
)

// claimPRBlockedAndLapse records an agent claim whose pull request the hive
// refused because open pull request #1093 edits the same files, then lets the
// claim lapse.
func claimPRBlockedAndLapse(t *testing.T, l *Ledger, now *time.Time, holder string) {
	t.Helper()
	if res, err := l.Claim(Request{Repo: "o/r", Issue: 5, Holder: holder, HolderID: holder, Kind: KindAgent}); err != nil || res.Outcome != OutcomeClaimed {
		t.Fatalf("claim by %s: outcome=%s err=%v", holder, res.Outcome, err)
	}
	l.NotePRBlocked("o/r", 5, holder, 1093)
	*now = now.Add(DefaultAgentTTL + time.Minute)
}

// TestStallSkipsClaimsWhosePRWasBlocked pins
// Danathar/atomic-image-builder#1088 (2026-12-25): scanner-2 and scanner-4
// each finished the fix and pushed a branch, the hive refused both pull
// requests because another open one edited the same files, and the escalation
// counted the two claims as "nothing moved".
func TestStallSkipsClaimsWhosePRWasBlocked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	now := time.Date(2026, 12, 25, 2, 52, 0, 0, time.UTC)
	l, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	l.SetNow(func() time.Time { return now })
	claimPRBlockedAndLapse(t, l, &now, "scanner-2")
	claimPRBlockedAndLapse(t, l, &now, "scanner-4")
	if _, ok := l.Stall("o/r", 5, 2); ok {
		t.Fatal("Stall = true after two claims whose pull requests were refused for an open one, want false")
	}

	// The mark survives a restart.
	reloaded, err := New(path, DefaultPolicy(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	reloaded.SetNow(func() time.Time { return now })
	if _, ok := reloaded.Stall("o/r", 5, 2); ok {
		t.Fatal("Stall = true after a restart, want the blocked mark kept")
	}

	// Claims that ended with nothing to show still count.
	first := now
	claimAndLapse(t, reloaded, &now, "scanner-2")
	if _, ok := reloaded.Stall("o/r", 5, 2); ok {
		t.Fatal("Stall = true after one ordinary claim, want false")
	}
	claimAndLapse(t, reloaded, &now, "scanner-4")
	s, ok := reloaded.Stall("o/r", 5, 2)
	if !ok || len(s.Attempts) != 2 || !s.Since().Equal(first) {
		t.Fatalf("Stall=%+v ok=%v, want the two ordinary claims since %v", s, ok, first)
	}
}
