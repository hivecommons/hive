package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25980: quorum-companion#160, #148 and #185 each took an
// owner direction and then sat at 040 "every listed item is covered by an
// open or merged PR" with no open PR and nobody on them, because the
// covered-remainder rest outranked the direction. A standing direction now
// makes an unclaimed issue work, naming the direction in its reason; without
// one a tracker rests exactly as before, and every rule that holds an issue
// out on purpose still outranks the direction.
func TestDeriveIssueStandingDirectionMakesUnclaimedIssueWork(t *testing.T) {
	cases := []struct {
		name   string
		mut    func(f *Facts)
		stage  stagelabels.Stage
		reason string
	}{
		{"covered tracker with a later direction is actionable", func(f *Facts) {
			f.Issue.RemainderCovered = true
			f.Issue.StandingDirection = true
		}, stagelabels.Actionable, reasonIssueOwnerDirection},
		{"the same tracker without a direction stays rested", func(f *Facts) {
			f.Issue.RemainderCovered = true
		}, stagelabels.CoveredByPR, reasonIssueRemainderCovered},
		{"untriaged covered tracker with a direction is 015, still scanner work", func(f *Facts) {
			f.Issue.Bucket = BucketReporterTriage
			f.Issue.TriageAwaiting = "reporter-trust gate: awaiting the triage label"
			f.Issue.RemainderCovered = true
			f.Issue.StandingDirection = true
		}, stagelabels.TriageNeeded, "triage needed: reporter-trust gate: awaiting the triage label"},
		{"a proposal tracker with a direction is work, not a discussion", func(f *Facts) {
			f.Issue.DiscussionLabel = "proposal"
			f.Issue.RemainderCovered = true
			f.Issue.StandingDirection = true
		}, stagelabels.Actionable, reasonIssueOwnerDirection},
		{"merged PR awaiting confirmation plus a later direction is actionable", func(f *Facts) {
			f.Issue.LikelyDone = true
			f.Issue.StandingDirection = true
		}, stagelabels.Actionable, reasonIssueOwnerDirection},
		{"merged PR awaiting confirmation without a direction leaves the pipeline", func(f *Facts) {
			f.Issue.LikelyDone = true
		}, stagelabels.None, reasonIssueLikelyDone},
		{"a plain issue with a direction keeps its ordinary reason", func(f *Facts) {
			f.Issue.StandingDirection = true
		}, stagelabels.Actionable, reasonIssueActionable},
		{"an open PR covering it outranks the direction", func(f *Facts) {
			f.Issue.RemainderCovered = true
			f.Issue.StandingDirection = true
			f.Issue.CoveringPR = &Ref{Owner: "hivecommons", Repo: "quorum-companion", Number: 190, Kind: stagelabels.PRItem}
		}, stagelabels.CoveredByPR, reasonIssueOpenPR},
		{"a hold outranks the direction", func(f *Facts) {
			f.Issue.RemainderCovered = true
			f.Issue.StandingDirection = true
			f.Issue.HoldLabel = "hold"
		}, stagelabels.Excluded, "held: hold"},
		{"a live claim stages its claim", func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Kind: "agent", Holder: "scanner"}
			f.Issue.RemainderCovered = true
			f.Issue.StandingDirection = true
		}, stagelabels.Claimed, "live agent claim (no PR yet)"},
		{"likely-done on a claimed issue still leaves the pipeline", func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Kind: "agent", Holder: "scanner"}
			f.Issue.LikelyDone = true
			f.Issue.StandingDirection = true
		}, stagelabels.None, reasonIssueLikelyDone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := DeriveIssue(derivedIssueFacts(tc.mut))
			if d.Abstain || d.Stage != tc.stage {
				t.Fatalf("stage = %v (abstain=%v), want %v; reason %q", d.Stage, d.Abstain, tc.stage, d.Reason)
			}
			if d.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", d.Reason, tc.reason)
			}
			if d.Covered {
				t.Fatalf("no staged PR covers the issue in these cases: %+v", d)
			}
			if got, want := ReasonIsOwnerDirection(d.Reason), tc.reason == reasonIssueOwnerDirection; got != want {
				t.Fatalf("ReasonIsOwnerDirection(%q) = %v, want %v", d.Reason, got, want)
			}
		})
	}
}
