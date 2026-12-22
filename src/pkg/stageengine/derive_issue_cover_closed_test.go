package stageengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"log/slog"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25910: stage/040-covered-by-pr means "an OPEN PR covers
// this issue", but the bucket alone staged 040 whether or not a cover was
// still open, so an issue whose covering PRs had all merged sat at 040 — the
// board read "PR in progress", the chip said several PRs had merged, and
// nothing recomputed it. The derivation now recomputes 040 from a currently
// open covering PR and restages what is left.
func TestDeriveIssueCoveredByPRRecomputesFromOpenPRs(t *testing.T) {
	pr155 := &Ref{Owner: "hivecommons", Repo: "quorum-companion", Number: 155, Kind: stagelabels.PRItem}
	cases := []struct {
		name   string
		mut    func(f *Facts)
		stage  stagelabels.Stage
		reason string
	}{
		{
			name: "every covering PR merged leaves 040",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketCoveredByPR
				f.Issue.Claim = &ClaimFact{PRRepo: "hivecommons/quorum-companion", PRNumber: 155, Merged: true, Partial: true}
				f.Labels = []string{stagelabels.PartiallyAddressedLabel}
			},
			stage:  stagelabels.Actionable,
			reason: reasonIssueCoverClosed,
		},
		{
			name: "merged cover on a proposal restages to 045",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketCoveredByPR
				f.Issue.Claim = &ClaimFact{PRNumber: 155, Merged: true, Partial: true}
				f.Issue.DiscussionLabel = "proposal"
				f.Labels = []string{stagelabels.PartiallyAddressedLabel}
			},
			stage:  stagelabels.IssueNeedsDecision,
			reason: reasonIssueCoverClosedPerson + "proposal",
		},
		{
			name: "an umbrella keeps the unclaimed stage, never 045",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketCoveredByPR
				f.Issue.Claim = &ClaimFact{PRNumber: 155, Merged: true}
				f.Issue.UmbrellaLabel = "epic"
				f.Issue.DiscussionLabel = "proposal"
			},
			stage:  stagelabels.OpenForDiscussion,
			reason: reasonIssueOpenForDiscussion + "proposal",
		},
		{
			name: "hive/keep-open stays at 040",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketCoveredByPR
				f.Issue.Claim = &ClaimFact{PRNumber: 155, Merged: true}
				f.Issue.KeepOpen = true
			},
			stage:  stagelabels.CoveredByPR,
			reason: reasonIssueKeptOpen,
		},
		{
			name: "one open and one merged covering PR stays at 040",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketCoveredByPR
				f.Issue.CoveringPR = pr155
				f.Issue.Claim = &ClaimFact{PRRepo: "hivecommons/quorum-companion", PRNumber: 155, Merged: true}
			},
			stage:  stagelabels.CoveredByPR,
			reason: reasonIssueOpenPR,
		},
		{
			name: "a bucket with no cover evidence keeps 040",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketCoveredByPR
			},
			stage:  stagelabels.CoveredByPR,
			reason: reasonIssueOpenPR,
		},
		{
			name: "a covered remainder still rests at 040",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketCoveredByPR
				f.Issue.Claim = &ClaimFact{PRNumber: 155, Merged: true}
				f.Issue.RemainderCovered = true
			},
			stage:  stagelabels.CoveredByPR,
			reason: reasonIssueRemainderCovered,
		},
		{
			name: "a standing meta issue is never dragged into a stage",
			mut: func(f *Facts) {
				f.Issue.Bucket = BucketDependencyDashboard
				f.Issue.KeepOpen = false
			},
			stage:  stagelabels.Excluded,
			reason: reasonIssueStandingMeta + string(BucketDependencyDashboard),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := DeriveIssue(derivedIssueFacts(tc.mut))
			if d.Abstain || d.Stage != tc.stage {
				t.Fatalf("stage = %v (abstain=%v reason=%q), want %v", d.Stage, d.Abstain, d.Reason, tc.stage)
			}
			if d.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", d.Reason, tc.reason)
			}
			// Nothing is closed by the pass: a merged cover is a restage,
			// never a terminal decision (closing is a separate judgement).
			if d.Terminal {
				t.Fatalf("the 040 recompute is never terminal: %+v", d)
			}
		})
	}
}

// The recompute through the reconciler the sweep uses: the real deriver moves
// the issue off 040 when its cover merges, and leaves it there while a cover
// is open or the operator keeps it open.
func TestReconcileCoverClosedRestagesNeverCloses(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC) }
	w := newFakeWriter()
	store := stagelabels.NewStore("", nil)
	r := New(Options{
		Mode:   ModeEnforce,
		Store:  store,
		Writer: w,
		Issue:  DeriverFunc(stagelabels.IssueItem, DeriveIssue),
		Now:    now,
		Logger: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)),
	})
	ctx := context.Background()
	issue := Ref{Owner: "hivecommons", Repo: "quorum-companion", Number: 153, Kind: stagelabels.IssueItem}
	pr := Ref{Owner: "hivecommons", Repo: "quorum-companion", Number: 155, Kind: stagelabels.PRItem}

	if _, err := r.Reconcile(ctx, Facts{Ref: issue, Open: true, Issue: &IssueFacts{
		Bucket: BucketCoveredByPR, CoveringPR: &pr, CoveringPRStage: stagelabels.ReviewPending,
	}}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.Get(issue.Key()); rec.Stage != stagelabels.CoveredByPR {
		t.Fatalf("after the open cover: stage = %v, want 040", rec.Stage)
	}

	// The cover merged: the sweep re-derives with the merged claim and the
	// issue goes back to the actionable lane (hive/partially-addressed).
	tr, err := r.Reconcile(ctx, Facts{Ref: issue, Open: true, Labels: []string{stagelabels.PartiallyAddressedLabel}, Issue: &IssueFacts{
		Bucket: BucketCoveredByPR,
		Claim:  &ClaimFact{PRRepo: "hivecommons/quorum-companion", PRNumber: 155, Merged: true, Partial: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if tr.To != stagelabels.Actionable {
		t.Fatalf("after the merge: transition = %+v, want 010", tr)
	}
	rec, _ := store.Get(issue.Key())
	if rec.Stage != stagelabels.Actionable || rec.Reason != reasonIssueCoverClosed {
		t.Fatalf("after the merge: stage = %v reason = %q, want 010 and the recompute reason", rec.Stage, rec.Reason)
	}
	// The writer was asked to swap 040 for 010, never to close anything:
	// the recompute is a restage alone.
	for _, l := range w.stageLabels(issue) {
		if l != stagelabels.Actionable.Label() {
			t.Fatalf("stage labels after the recompute = %v, want only %s", w.stageLabels(issue), stagelabels.Actionable.Label())
		}
	}
}

// A renamed/absent keep-open fact never survives the recompute: the label is
// read once, by the enumeration, and an issue without it restages.
func TestDeriveIssueCoverClosedWithoutKeepOpenRestages(t *testing.T) {
	d := DeriveIssue(derivedIssueFacts(func(f *Facts) {
		f.Issue.Bucket = BucketCoveredByPR
		f.Issue.Claim = &ClaimFact{PRNumber: 155, Merged: true}
	}))
	if d.Stage != stagelabels.Actionable || d.Terminal {
		t.Fatalf("stage = %v terminal=%v, want 010 and not terminal", d.Stage, d.Terminal)
	}
}
