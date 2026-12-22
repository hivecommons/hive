package stageengine

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#22571: an issue whose workable remainder is empty - a
// release or port tracker every listed item of which is delivered by an
// open or merged pull request - rests at 040-covered-by-pr instead of
// falling back to 010-actionable. Before, such a tracker flapped between
// 040 (an open PR referencing it) and 010 (the merged Refs claim released
// back to the actionable set), agents claimed it and reported nothing to
// do, and one was advertised as a good first issue.
func TestDeriveIssueRemainderCoveredRestsCovered(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(f *Facts)
		stage stagelabels.Stage
	}{
		{"actionable rests at 040", func(f *Facts) {
			f.Issue.RemainderCovered = true
		}, stagelabels.CoveredByPR},
		{"reporter triage rests at 040, not 015", func(f *Facts) {
			f.Issue.Bucket = BucketReporterTriage
			f.Issue.TriageAwaiting = "reporter-trust gate: awaiting the triage label"
			f.Issue.RemainderCovered = true
		}, stagelabels.CoveredByPR},
		{"a live claim still stages", func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Kind: "human", Holder: "bob"}
			f.Issue.RemainderCovered = true
		}, stagelabels.Claimed},
		{"without the fact the issue is actionable", nil, stagelabels.Actionable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := DeriveIssue(derivedIssueFacts(tc.mut))
			if d.Abstain || d.Stage != tc.stage {
				t.Fatalf("stage = %v (abstain=%v), want %v", d.Stage, d.Abstain, tc.stage)
			}
			if tc.stage != stagelabels.CoveredByPR {
				return
			}
			if d.Reason != reasonIssueRemainderCovered {
				t.Fatalf("reason = %q, want %q", d.Reason, reasonIssueRemainderCovered)
			}
			// No single PR owns the issue's health: the covering PRs are
			// many and unnamed, so the record is not booked as covered and
			// a tracker that sits can still go stalled to prompt a close.
			if d.Covered {
				t.Fatalf("a remainder-covered rest names no single covering PR: %+v", d)
			}
		})
	}
}

// hivecommons/hive#25981: an owner direction outranks the covered rest. A
// maintainer's `/hive decision` applied `approved-direction` to a covered
// tracker - a decision that work remains on the issue itself - and the
// covered-remainder rest still parked it at 040, so every stage-010 offering
// (the contributor queue that requires exactly that direction) never offered
// it. With the direction on, the issue derives its ordinary unclaimed stage;
// the fact stays set, so the good-first-issue sweep keeps its covered skip.
func TestDeriveIssueRemainderCoveredYieldsToOwnerDirection(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(f *Facts)
		stage stagelabels.Stage
	}{
		{"an owner direction restores the actionable stage", func(f *Facts) {
			f.Issue.RemainderCovered = true
			f.Issue.ApprovedDirectionLabel = "approved-direction"
		}, stagelabels.Actionable},
		{"an owner direction restores the reporter-triage stage, not 040", func(f *Facts) {
			f.Issue.Bucket = BucketReporterTriage
			f.Issue.TriageAwaiting = "reporter-trust gate: awaiting the triage label"
			f.Issue.RemainderCovered = true
			f.Issue.ApprovedDirectionLabel = "approved-direction"
		}, stagelabels.TriageNeeded},
		{"the rest holds without the direction", func(f *Facts) {
			f.Issue.RemainderCovered = true
		}, stagelabels.CoveredByPR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := DeriveIssue(derivedIssueFacts(tc.mut))
			if d.Abstain || d.Stage != tc.stage {
				t.Fatalf("stage = %v (abstain=%v), want %v", d.Stage, d.Abstain, tc.stage)
			}
		})
	}
}

// The flap itself: the same issue, first covered by an open PR, then back
// as an actionable row (the merged Refs claim released by the duplicate-PR
// guard) with its remainder covered. The second derivation must keep 040 -
// no fall to 010, so no stage flap and no good-first-issue window. The
// reconciler runs the real issue deriver, as the sweep's does.
func TestReconcileRemainderCoveredDoesNotFallBackToActionable(t *testing.T) {
	w := newFakeWriter()
	store := stagelabels.NewStore("", nil)
	r := New(Options{
		Mode:   ModeEnforce,
		Store:  store,
		Writer: w,
		Issue:  DeriverFunc(stagelabels.IssueItem, DeriveIssue),
		Now:    func() time.Time { return time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC) },
		Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	})
	issue := Ref{Owner: "acme", Repo: "widgets", Number: 64, Kind: stagelabels.IssueItem}
	pr := Ref{Owner: "acme", Repo: "widgets", Number: 67, Kind: stagelabels.PRItem}
	if _, err := r.Reconcile(context.Background(), Facts{Ref: issue, Open: true, Issue: &IssueFacts{
		Bucket: BucketCoveredByPR, CoveringPR: &pr, CoveringPRStage: stagelabels.ReviewPending,
	}}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.Get(issue.Key()); rec.Stage != stagelabels.CoveredByPR {
		t.Fatalf("after the cover: stage = %v, want 040", rec.Stage)
	}
	if _, err := r.Reconcile(context.Background(), Facts{Ref: issue, Open: true, Issue: &IssueFacts{
		Bucket: BucketActionable, RemainderCovered: true,
	}}); err != nil {
		t.Fatal(err)
	}
	rec, _ := store.Get(issue.Key())
	if rec.Stage != stagelabels.CoveredByPR || rec.Reason != reasonIssueRemainderCovered {
		t.Fatalf("after the release: stage = %v reason = %q, want 040 and the remainder reason", rec.Stage, rec.Reason)
	}
}

// The second shape of hivecommons/hive#22571, as the blocked-remainder
// sweep delivers it (that sweep applies `blocked` with blocked-on markers;
// see task_list_sweep_remainder_blocked.go): a partially addressed issue
// whose remainder waits on open work derives out of the pipeline, never
// 010, so no agent is re-offered it. Pinned here so the empty-remainder
// rest and the blocked remainder stay one rule: an issue with no workable
// remainder is never actionable; its explicit state is 005-excluded.
func TestDeriveIssueRemainderBlockedStaysOutOfPipeline(t *testing.T) {
	d := DeriveIssue(derivedIssueFacts(func(f *Facts) {
		f.Labels = []string{stagelabels.PartiallyAddressedLabel}
		f.Issue.BlockedReason = "blocked on issue acme/widgets#224"
	}))
	if d.Abstain || d.Stage != stagelabels.Excluded || d.Terminal {
		t.Fatalf("blocked remainder: %+v, want the excluded stage and not terminal", d)
	}
	if d.Reason != "blocked on issue acme/widgets#224" {
		t.Fatalf("reason = %q, want the blocked-on reason", d.Reason)
	}
}
