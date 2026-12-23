package github

import (
	"path/filepath"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func displacedClaimLedger(t *testing.T, now time.Time) (*ClaimLedger, func(number int, body, author, state string, at time.Time) PRClaimDelivery) {
	t.Helper()
	l := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), testLogger())
	l.now = func() time.Time { return now }
	identity := HiveIdentity{AppLogin: "hive[bot]"}
	delivery := func(number int, body, author, state string, at time.Time) PRClaimDelivery {
		pr := &gh.PullRequest{
			Number: gh.Ptr(number), Title: gh.Ptr("t"), Body: gh.Ptr(body),
			User: &gh.User{Login: gh.Ptr(author)}, State: gh.Ptr("open"),
			Head: &gh.PullRequestBranch{Ref: gh.Ptr("branch")},
		}
		return PRClaimDelivery{Repo: "quorum", Number: number, Action: "opened", State: state, At: at,
			Claims: claimsFromPR(pr, "quorum", identity, at)}
	}
	return l, delivery
}

// Seen on hivecommons/quorum#216 (2026-12-22): PR #283 held the claim, PR #299
// took it over, #299 was closed as a duplicate, and the issue was left with no
// claim while #283 was still open.
func TestClaimLedgerApplyPRDelivery_ClosedHolderRestoresDisplacedOpenClaim(t *testing.T) {
	now := time.Date(2026, 12, 22, 14, 44, 17, 0, time.UTC)
	l, delivery := displacedClaimLedger(t, now)

	l.ApplyPRDelivery(delivery(283, "Fixes #216", "hive[bot]", PRStateOpen, now))
	later := now.Add(51 * time.Minute)
	l.ApplyPRDelivery(delivery(299, "Fixes #216\nFixes #239", "hive[bot]", PRStateOpen, later))
	closedAt := later.Add(4 * time.Minute)
	l.ApplyPRDelivery(delivery(299, "Fixes #216\nFixes #239", "hive[bot]", PRStateClosed, closedAt))

	c, ok := l.Lookup("quorum", 216)
	if !ok || c.PRNumber != 283 {
		t.Fatalf("claim on #216 after PR #299 closed = PR #%d (found=%v), want PR #283, which is still open", c.PRNumber, ok)
	}
	if _, ok := l.Lookup("quorum", 239); ok {
		t.Fatal("#239 must be released: PR #299 was its only claim")
	}

	// The earlier PR closing afterwards releases the issue: nothing is left to promote.
	l.ApplyPRDelivery(delivery(283, "Fixes #216", "hive[bot]", PRStateClosed, closedAt.Add(time.Minute)))
	if c, ok := l.Lookup("quorum", 216); ok {
		t.Fatalf("claim on #216 after both PRs closed = PR #%d, want none", c.PRNumber)
	}
}

// A person's open PR ranks below the hive's and never takes the slot. When
// the hive's PR closes, the person's PR still covers the issue.
func TestClaimLedgerApplyPRDelivery_ClosedHolderPromotesLowerRankedOpenClaim(t *testing.T) {
	now := time.Date(2026, 12, 22, 14, 44, 17, 0, time.UTC)
	l, delivery := displacedClaimLedger(t, now)

	l.ApplyPRDelivery(delivery(283, "Fixes #216", "hive[bot]", PRStateOpen, now))
	l.ApplyPRDelivery(delivery(300, "Fixes #216", "alice", PRStateOpen, now.Add(time.Minute)))
	if c, _ := l.Lookup("quorum", 216); c.PRNumber != 283 {
		t.Fatalf("holder of #216 = PR #%d, want the hive's PR #283", c.PRNumber)
	}
	l.ApplyPRDelivery(delivery(283, "Fixes #216", "hive[bot]", PRStateClosed, now.Add(2*time.Minute)))

	c, ok := l.Lookup("quorum", 216)
	if !ok || c.PRNumber != 300 {
		t.Fatalf("claim on #216 after hive PR #283 closed = PR #%d (found=%v), want PR #300, the person's PR that is still open", c.PRNumber, ok)
	}
}

// An authoritative scan is the truth. A waiting claim it did not list (its PR
// closed and the webhook was missed) must not come back later.
func TestClaimLedgerApplyPRDelivery_AuthoritativeScanForgetsWaitingClaims(t *testing.T) {
	now := time.Date(2026, 12, 22, 14, 44, 17, 0, time.UTC)
	l, delivery := displacedClaimLedger(t, now)

	l.ApplyPRDelivery(delivery(283, "Fixes #216", "hive[bot]", PRStateOpen, now))
	l.ApplyPRDelivery(delivery(299, "Fixes #216", "hive[bot]", PRStateOpen, now.Add(time.Minute)))
	holder, ok := l.Lookup("quorum", 216)
	if !ok || holder.PRNumber != 299 {
		t.Fatalf("holder of #216 = PR #%d (found=%v), want PR #299", holder.PRNumber, ok)
	}
	// The scan lists only PR #299 for #216: PR #283 is gone.
	l.Reconcile([]IssueClaim{holder}, true)
	l.ApplyPRDelivery(delivery(299, "Fixes #216", "hive[bot]", PRStateClosed, now.Add(2*time.Minute)))

	if c, ok := l.Lookup("quorum", 216); ok {
		t.Fatalf("claim on #216 = PR #%d, want none: the scan no longer listed PR #283", c.PRNumber)
	}
}
