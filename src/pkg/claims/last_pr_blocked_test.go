package claims

import (
	"testing"
	"time"
)

// TestLastPRBlockedIsTheNewestClaimWhosePullRequestWaited pins the accessor
// the simple workflow's restarted turn count reads (hivecommons/hive#27029):
// it answers when the newest claim NotePRBlocked marked began, so the count
// of turns starts over at a finished change whose pull request has to wait
// for an open one.
func TestLastPRBlockedIsTheNewestClaimWhosePullRequestWaited(t *testing.T) {
	var nilLedger *Ledger
	if got := nilLedger.LastPRBlocked("o/r", 5); !got.IsZero() {
		t.Fatalf("nil ledger: LastPRBlocked = %v, want the zero time", got)
	}

	l, now := newTestLedger(t, Hooks{})
	if got := l.LastPRBlocked("o/r", 5); !got.IsZero() {
		t.Fatalf("no claims: LastPRBlocked = %v, want the zero time", got)
	}

	// recordClaim records one agent claim on o/r#5 that ends at once;
	// blockingPR > 0 also marks the claim's pull request as refused for that
	// open pull request. It returns when the claim began.
	recordClaim := func(holder string, blockingPR int) time.Time {
		t.Helper()
		at := *now
		if res, err := l.Claim(Request{Repo: "o/r", Issue: 5, Holder: holder, HolderID: holder, Kind: KindAgent}); err != nil || res.Outcome != OutcomeClaimed {
			t.Fatalf("claim by %s: outcome=%s err=%v", holder, res.Outcome, err)
		}
		if blockingPR > 0 && !l.NotePRBlocked("o/r", 5, holder, blockingPR) {
			t.Fatalf("the claim by %s was not marked as waiting for #%d", holder, blockingPR)
		}
		if _, released, err := l.Release("o/r", 5, holder, KindAgent, "run ended"); err != nil || !released {
			t.Fatalf("release by %s: released=%v err=%v", holder, released, err)
		}
		*now = now.Add(time.Hour)
		return at
	}

	// The oldest claim is the only one whose pull request waited, and two
	// plain claims follow it, so the answer is not simply the newest claim.
	blocked := recordClaim("scanner-1", 1093)
	plain := recordClaim("scanner-2", 0)
	plainer := recordClaim("scanner-3", 0)
	if !plain.After(blocked) || !plainer.After(plain) {
		t.Fatal("the claims did not record rising times")
	}
	if got := l.LastPRBlocked("o/r", 5); !got.Equal(blocked) {
		t.Fatalf("LastPRBlocked = %v, want %v, the claim whose pull request waited", got, blocked)
	}
	if got := l.LastPRBlocked(" o/r ", 5); !got.Equal(blocked) {
		t.Fatalf("LastPRBlocked on %q = %v, want %v: the repository is trimmed as elsewhere", " o/r ", got, blocked)
	}
	if got := l.LastPRBlocked("o/r", 6); !got.IsZero() {
		t.Fatalf("an issue without claims: LastPRBlocked = %v, want the zero time", got)
	}

	// An issue whose claims never waited answers the zero time.
	if res, err := l.Claim(Request{Repo: "o/r", Issue: 6, Holder: "scanner-4", HolderID: "scanner-4", Kind: KindAgent}); err != nil || res.Outcome != OutcomeClaimed {
		t.Fatalf("claim on #6: outcome=%s err=%v", res.Outcome, err)
	}
	if got := l.LastPRBlocked("o/r", 6); !got.IsZero() {
		t.Fatalf("claims that never waited: LastPRBlocked = %v, want the zero time", got)
	}

	// A later claim that also waited moves the answer to its own start.
	later := recordClaim("scanner-5", 1094)
	if got := l.LastPRBlocked("o/r", 5); !got.Equal(later) {
		t.Fatalf("LastPRBlocked = %v, want %v after a later claim waited", got, later)
	}
}
