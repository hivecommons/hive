package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// Rows read "PR in progress · checking" for hours while the pull request
// conflicted with its base or a required check had failed
// (hivecommons/hive#28997). Nothing was checking them: a branch that cannot
// merge runs no checks, and a failed sign-off status has no run on the CI
// track. The row says what blocks it, and a row that reads checking past a
// limit reads stuck.

// A conflicting pull request whose checks nobody runs reads its conflict, not
// checking, in every mode of the one rule.
func TestAConflictingPRIsNotChecking(t *testing.T) {
	it := rowPR(reviewStateNotStarted, func(it *StageTrackerItem) {
		it.Stage, it.CIActivity, it.BaseRef = 0, nil, "v6"
		it.baseConflict, it.ConflictsWithBase = true, true
	})
	eachRuleMode(t, "conflicting, checks unread", it, func(s StageTrackerSimple) string {
		if s.Checking || s.Outcome != nil && s.Outcome.Checking {
			return "want no checking on a pull request that conflicts with its base"
		}
		if s.Stage != simpleStagePR || s.Word != simpleFactConflicts || !strings.Contains(s.Owed, "conflicts with v6") {
			return "want PR in progress · conflicts, owing the rebase"
		}
		return ""
	})
}

// A check the listing saw fail on the head makes the row red and names the
// check, though the CI track has no run for it.
func TestAListingRedCheckIsNotChecking(t *testing.T) {
	it := rowPR(reviewStateNotStarted, func(it *StageTrackerItem) {
		it.Stage, it.CIActivity = 0, nil
		it.ciRed, it.failingChecks = true, []string{"DCO"}
	})
	eachRuleMode(t, "sign-off check failed", it, func(s StageTrackerSimple) string {
		if s.Checking || s.Outcome != nil && s.Outcome.Checking {
			return "want no checking on a pull request whose check failed"
		}
		if s.Stage != simpleStagePR || !strings.Contains(s.Owed, "DCO") {
			return "want PR in progress naming the failed check"
		}
		return ""
	})
}

// A merge policy's own verdict is red for a reason no push answers: alone it
// does not make the listing red.
func TestAPolicyVerdictAloneIsNotListingRed(t *testing.T) {
	it := StageTrackerItem{Kind: "pr", ciRed: true, failingChecks: []string{"native-queue-policy"}}
	if stageTrackerListingRed(it) {
		t.Fatal("a merge policy's verdict alone made the row red")
	}
	it.failingChecks = append(it.failingChecks, "DCO")
	if !stageTrackerListingRed(it) {
		t.Fatal("a failed DCO check did not make the row red")
	}
}

// A stale reading of a check still running does not hide a settled conflict
// or a red check: the row says the blocker. A stale open state is what the
// conflict was read with, so that row still reads checking.
func TestStaleReadingDoesNotHideSettledBlocker(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	running := func(it *StageTrackerItem) { it.CIActivity = freshnessActivity("running", now.Add(-3*time.Hour)) }
	cases := []struct {
		name     string
		edit     func(*StageTrackerItem)
		listedAt time.Time
		fact     string
		checking bool
	}{
		{name: "conflict", edit: func(it *StageTrackerItem) { running(it); it.baseConflict = true }, listedAt: now, fact: simpleFactConflicts},
		{name: "red sign-off", edit: func(it *StageTrackerItem) {
			running(it)
			it.ciRed, it.failingChecks = true, []string{"DCO"}
		}, listedAt: now, fact: simpleFactRed},
		{name: "nothing settled", edit: running, listedAt: now, fact: simpleFactChecking, checking: true},
		{name: "conflict read with a stale listing", edit: func(it *StageTrackerItem) { it.baseConflict = true }, listedAt: now.Add(-2 * time.Hour), fact: simpleFactChecking, checking: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageCI, Fact: "2/3", NeedsDecision: true}, tc.edit)
			resp := &StageTrackerResponse{Items: []StageTrackerItem{row}, freshness: freshnessAt(now, tc.listedAt)}
			stageTrackerApplyFreshness(resp)
			s := resp.Items[0].Simple
			if s.Checking != tc.checking || s.Fact != tc.fact || s.NeedsDecision {
				t.Fatalf("row = %+v, want fact %q checking=%v and no decision", *s, tc.fact, tc.checking)
			}
			if !tc.checking && s.Stage != simpleStagePR {
				t.Fatalf("stage = %q, want %q", s.Stage, simpleStagePR)
			}
		})
	}
}

// A row that reads checking past stageTrackerCheckingStuckAfter reads stuck,
// says which reading the hive could not renew, and offers nothing; one within
// the limit still reads checking. A restored board is left to its notice.
func TestCheckingPastItsLimitReadsStuck(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	build := func(age time.Duration, restored bool) *StageTrackerSimple {
		row := freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageCI, Fact: "2/3"}, func(it *StageTrackerItem) {
			it.CIActivity = freshnessActivity("running", now.Add(-age))
		})
		resp := &StageTrackerResponse{Items: []StageTrackerItem{row}, freshness: freshnessAt(now, now)}
		if restored {
			resp.freshness.restoredAt = now.Add(-time.Minute)
		}
		stageTrackerApplyFreshness(resp)
		stageTrackerSayStuckChecking(resp)
		return resp.Items[0].Simple
	}
	if s := build(30*time.Minute, false); !s.Checking || s.Outcome != nil {
		t.Fatalf("within the limit: %+v, want checking", *s)
	}
	s := build(stageTrackerCheckingStuckAfter+time.Hour, false)
	if s.Checking || s.Fact != simpleFactStuckHive || s.Outcome == nil || s.Outcome.State != string(askpolicy.StateStuck) {
		t.Fatalf("past the limit: %+v (outcome %+v), want stuck", *s, s.Outcome)
	}
	if !strings.Contains(s.Why, "checks") || s.NeedsDecision || !s.NoDelegate {
		t.Fatalf("past the limit: why %q, want the checks named and nothing offered", s.Why)
	}
	if s := build(stageTrackerCheckingStuckAfter+time.Hour, true); s.Fact == simpleFactStuckHive {
		t.Fatalf("a restored row read stuck: %+v", *s)
	}
}
