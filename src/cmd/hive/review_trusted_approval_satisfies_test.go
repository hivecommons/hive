package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// review.trusted_approval_satisfies (hivecommons/hive#24888): with
// review.require_approval on, the merge-eligibility classifier used to ask
// for a swarm aggregate approve on the head and nothing else, so a PR a
// trusted maintainer had approved still read "awaiting review approval"
// while the swarm was short of inference. With the setting on, that
// person's APPROVED review on the current head stands in for the missing
// verdict; every other gate still applies.
func TestClassifyMergeEligibility_TrustedApprovalSatisfiesMissingVerdict(t *testing.T) {
	const head = "abc1234def"
	approvedAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	trusted := func(login string) bool {
		return strings.EqualFold(login, "maintainer") || strings.EqualFold(login, "alice")
	}
	pr := func(state github.ReviewDecision, by, commit string) github.PullRequest {
		return github.PullRequest{
			Number: 1, Author: "alice", HeadSHA: head,
			Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success",
			Protection: &github.ProtectionFacts{
				ReviewDecision:               github.ReviewDecisionApproved,
				LatestHumanReviewState:       state,
				LatestHumanReviewBy:          by,
				LatestHumanReviewSubmittedAt: approvedAt,
				LatestHumanReviewCommit:      commit,
			},
		}
	}
	aggregate := func(v review.Verdict) review.Artifact {
		return review.Artifact{Items: []review.Aggregate{{
			Repo: "org/repo", Number: 1, HeadSHA: head, Verdict: v,
			RecordedAt: approvedAt.Add(time.Hour),
		}}}
	}
	for _, tc := range []struct {
		name       string
		pr         github.PullRequest
		artifact   review.Artifact
		satisfies  bool
		wantBucket mergeBucket
		wantReason string // substring
	}{
		{
			name:       "setting off keeps waiting for the swarm",
			pr:         pr(github.ReviewDecisionApproved, "maintainer", head),
			wantBucket: mergeBucketSkip,
			wantReason: "awaiting review approval",
		},
		{
			name:       "no verdict yet, trusted approval on head",
			pr:         pr(github.ReviewDecisionApproved, "maintainer", head),
			satisfies:  true,
			wantBucket: mergeBucketEligible,
		},
		{
			name:       "incomplete aggregate, trusted approval on head",
			pr:         pr(github.ReviewDecisionApproved, "maintainer", head),
			artifact:   aggregate(review.VerdictIncomplete),
			satisfies:  true,
			wantBucket: mergeBucketEligible,
		},
		{
			name:       "approval on an earlier head does not count",
			pr:         pr(github.ReviewDecisionApproved, "maintainer", "0ld0ld0ld0"),
			satisfies:  true,
			wantBucket: mergeBucketSkip,
			wantReason: "awaiting review approval",
		},
		{
			name:       "approver who is not a trusted merger does not count",
			pr:         pr(github.ReviewDecisionApproved, "passerby", head),
			satisfies:  true,
			wantBucket: mergeBucketSkip,
			wantReason: "awaiting review approval",
		},
		{
			name:       "the author's own approval never counts",
			pr:         pr(github.ReviewDecisionApproved, "alice", head),
			satisfies:  true,
			wantBucket: mergeBucketSkip,
			wantReason: "awaiting review approval",
		},
		{
			name:       "a later human change request is not an approval",
			pr:         pr(github.ReviewDecisionChangesRequested, "maintainer", head),
			satisfies:  true,
			wantBucket: mergeBucketSkip,
			wantReason: "awaiting review approval",
		},
		{
			name:       "swarm changes_requested recorded after the approval still blocks",
			pr:         pr(github.ReviewDecisionApproved, "maintainer", head),
			artifact:   aggregate(review.VerdictChangesRequested),
			satisfies:  true,
			wantBucket: mergeBucketSkip,
			wantReason: reviewChangesRequestedReason,
		},
		{
			name:       "swarm reject on the head still blocks",
			pr:         pr(github.ReviewDecisionApproved, "maintainer", head),
			artifact:   aggregate(review.VerdictReject),
			satisfies:  true,
			wantBucket: mergeBucketSkip,
			wantReason: "awaiting review approval",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := mergeGates{requireReviewApproval: true, reviewLoaded: true, reviewArtifact: tc.artifact}
			if tc.satisfies {
				g.trustedApprovalMerger = trusted
			}
			bucket, verdict := mergeVerdictOf(t, tc.pr, false, g)
			if bucket != tc.wantBucket {
				t.Fatalf("bucket = %v, want %v (reason %q)", bucket, tc.wantBucket, verdict.Reason)
			}
			if tc.wantReason != "" && !strings.Contains(verdict.Reason, tc.wantReason) {
				t.Fatalf("reason = %q, want it to contain %q", verdict.Reason, tc.wantReason)
			}
		})
	}
}

// The setting is read from hive.yaml and is off by default; the gate's
// authorizer is only built when it is on.
func TestTrustedApprovalSatisfiesMergerFollowsSetting(t *testing.T) {
	cfg := &config.Config{}
	if trustedApprovalSatisfiesMerger(cfg) != nil {
		t.Fatal("review.trusted_approval_satisfies is off by default: no authorizer must be built")
	}
	if trustedApprovalSatisfiesMerger(nil) != nil {
		t.Fatal("a nil config must build no authorizer")
	}
	cfg.Review.TrustedApprovalSatisfies = true
	if trustedApprovalSatisfiesMerger(cfg) == nil {
		t.Fatal("with review.trusted_approval_satisfies on, the authorizer must be built")
	}
}

// Once a head carries a satisfying human approval the review planner stops
// asking the swarm about it (issue point 4): the helper the planner uses
// agrees with the classifier.
func TestTrustedApprovalStandsInForPlanner(t *testing.T) {
	const head = "abc1234def"
	trusted := func(login string) bool { return login == "maintainer" }
	pr := github.PullRequest{
		Number: 1, Author: "alice", HeadSHA: head,
		Protection: &github.ProtectionFacts{
			LatestHumanReviewState:  github.ReviewDecisionApproved,
			LatestHumanReviewBy:     "maintainer",
			LatestHumanReviewCommit: head,
		},
	}
	if _, ok := trustedApprovalStandsIn(review.Artifact{}, "org/repo", pr, nil); ok {
		t.Fatal("with the setting off (nil authorizer) nothing stands in")
	}
	login, ok := trustedApprovalStandsIn(review.Artifact{}, "org/repo", pr, trusted)
	if !ok || login != "maintainer" {
		t.Fatalf("got (%q, %v), want (maintainer, true)", login, ok)
	}
	blocked := review.Artifact{Items: []review.Aggregate{{Repo: "org/repo", Number: 1, HeadSHA: head, Verdict: review.VerdictRequiresHuman, RequiresHuman: true}}}
	if _, ok := trustedApprovalStandsIn(blocked, "org/repo", pr, trusted); ok {
		t.Fatal("a requires_human verdict is answered by the existing release, not by this setting")
	}
	pr.Protection = nil
	if _, ok := trustedApprovalStandsIn(review.Artifact{}, "org/repo", pr, trusted); ok {
		t.Fatal("no review facts: nothing stands in")
	}
}
