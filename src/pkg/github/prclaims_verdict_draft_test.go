package github

import (
	"context"
	"testing"
	"time"
)

// A no_work_needed verdict that cites an open DRAFT pull request must not turn
// the draft into a cover for the issue: a draft never merges as it is, so the
// issue stays workable and the unfinished-draft hand-out can pick it up.

func TestVerifySettlingRef_OpenDraftPRNeverCovers(t *testing.T) {
	draft := settlePR(808, "open", false, time.Time{}, "carol")
	draft["draft"] = true
	ts := settleMux(t, map[string]any{"/repos/hivecommons/hive/pulls/808": draft})
	c := NewClientForTest(ts.URL, "hivecommons", []string{"hive"}, verifyTestLogger())
	res, err := c.VerifySettlingRef(context.Background(), "hivecommons/hive", 794, SettlingRef{Repo: "hivecommons/hive", Number: 808}, time.Now())
	if err != nil || !res.Settled {
		t.Fatalf("expected a recorded claim, got %+v err=%v", res, err)
	}
	if !res.Claim.NeverMerges {
		t.Fatalf("NeverMerges = false for an open draft, want true: %+v", res.Claim)
	}
}

func TestReconcileScan_VerdictClaimFollowsItsDraftPR(t *testing.T) {
	now := time.Date(2026, 12, 23, 21, 0, 0, 0, time.UTC)
	l := settledLedger(t, &now)
	// Stored before the verdict lane knew about drafts: NeverMerges is false.
	verdict := openPRVerdictClaim(now)
	if err := l.Record(verdict); err != nil {
		t.Fatal(err)
	}
	scanned := func(draft bool) IssueClaim {
		return IssueClaim{
			Repo: verdictOpenRepo, Issue: 543, PRNumber: 544, PRRepo: "tools",
			PRState: PRStateOpen, PRAuthor: "someone-else",
			Closing: true, ExternalAuthor: true, NeverMerges: draft,
			ObservedAt: now, FirstObservedAt: now,
		}
	}
	pass := func(draft bool) IssueClaim {
		t.Helper()
		now = now.Add(10 * time.Minute)
		l.ReconcileScan(ClaimScan{
			Claims: []IssueClaim{scanned(draft)}, StartedAt: now.Add(-time.Minute),
			OpenPRs: completeListing(verdictOpenRepo, 544),
		}, true, openSet(verdict))
		got, ok := l.Lookup(verdictOpenRepo, 543)
		if !ok || got.PRNumber != 544 {
			t.Fatalf("claim = %+v (found %v), want the claim of #544", got, ok)
		}
		return got
	}

	if got := pass(true); !got.NeverMerges {
		t.Fatalf("the verdict claim hides that #544 is a draft, so the issue stays covered: %+v", got)
	}
	if got := pass(false); got.NeverMerges {
		t.Fatalf("#544 is ready for review now, want an ordinary cover: %+v", got)
	}
}
