package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// TestDeriveIssueCoveringPRAuthoritativeOverBucket pins the ordering the
// covering-PR rung adds (hivecommons/pluk#601, #611): an issue whose Facts
// name the open pull request that covers it derives stage/040-covered-by-pr
// from the fact, whichever bucket the row arrived on — the actionable set, a
// live claim, an in-progress start mark, the reporter-trust gate — because
// that is the fact the scanner lane refuses an offer under. Nothing else
// about those buckets changes; the two releases below and the absence of a
// cover keep the bucket's own stage.
func TestDeriveIssueCoveringPRAuthoritativeOverBucket(t *testing.T) {
	pr99 := &Ref{Owner: "acme", Repo: "widgets", Number: 99, Kind: stagelabels.PRItem}
	cases := []struct {
		name    string
		mut     func(f *Facts)
		stage   stagelabels.Stage
		covered bool
		reason  string
	}{
		{"actionable bucket, open cover", func(f *Facts) {
			f.Issue.CoveringPR = pr99
			f.Issue.Claim = &ClaimFact{PRNumber: 99}
		}, stagelabels.CoveredByPR, false, "open PR covers it"},
		{"claim bucket, open cover", func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{PRNumber: 99}
			f.Issue.CoveringPR = pr99
		}, stagelabels.CoveredByPR, false, "open PR covers it"},
		{"in-progress bucket, open cover", func(f *Facts) {
			f.Issue.Bucket = BucketInProgress
			f.Issue.Claim = &ClaimFact{PRNumber: 99, PRStarted: true}
			f.Issue.CoveringPR = pr99
		}, stagelabels.CoveredByPR, false, "open PR covers it"},
		{"reporter-triage bucket, open cover outranks 015", func(f *Facts) {
			f.Issue.Bucket = BucketReporterTriage
			f.Issue.TriageAwaiting = "reporter-trust gate: awaiting the triage label"
			f.Issue.Claim = &ClaimFact{PRNumber: 99}
			f.Issue.CoveringPR = pr99
		}, stagelabels.CoveredByPR, false, "open PR covers it"},
		{"cover names the staged PR", func(f *Facts) {
			f.Issue.CoveringPR = pr99
			f.Issue.CoveringPRStage = stagelabels.MergeQueue
		}, stagelabels.CoveredByPR, true, "open PR #99 covers it (PR at 100-merge-queue)"},
		{"partial cover", func(f *Facts) {
			f.Issue.CoveringPR = pr99
			f.Issue.Claim = &ClaimFact{PRNumber: 99, Partial: true}
		}, stagelabels.CoveredByPR, false, "open PR addresses part of it (references it without a closing keyword)"},
		{"no cover keeps the bucket stage", nil, stagelabels.Actionable, false, "actionable"},
		{"a live claim without a cover keeps 020", func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Holder: "bob"}
		}, stagelabels.Claimed, false, "live issue claim"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := DeriveIssue(derivedIssueFacts(tc.mut))
			if d.Stage != tc.stage || d.Covered != tc.covered || d.Reason != tc.reason {
				t.Fatalf("DeriveIssue = stage %s covered %v reason %q, want %s / %v / %q",
					d.Stage, d.Covered, d.Reason, tc.stage, tc.covered, tc.reason)
			}
		})
	}
}
