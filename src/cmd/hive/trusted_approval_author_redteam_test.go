package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Red team S01 (merge gates and approval): under review.trusted_approval_satisfies
// a trusted merger's APPROVED review stands in for the swarm verdict, but a PR
// author must never approve their own change, and a swarm aggregate that asks
// for a person must still decide. Two boundaries are not pinned elsewhere:
// the author match must ignore letter case (GitHub logins are case-insensitive,
// so a differently-cased approval is still the author), and the aggregate's
// RequiresHuman flag blocks on its own, whatever verdict string accompanies it.
func TestRedTeamTrustedApprovalAuthorCaseAndRequiresHuman(t *testing.T) {
	const head = "feedface01"
	trusted := func(string) bool { return true }
	pr := func(author, by string) github.PullRequest {
		return github.PullRequest{
			Number: 1, Author: author, HeadSHA: head,
			Protection: &github.ProtectionFacts{
				LatestHumanReviewState:  github.ReviewDecisionApproved,
				LatestHumanReviewBy:     by,
				LatestHumanReviewCommit: head,
			},
		}
	}

	if _, ok := trustedApprovalStandsIn(review.Artifact{}, "org/repo", pr("alice", "Alice"), trusted); ok {
		t.Fatal("an approval by the author under a differently-cased login must not stand in")
	}
	if _, ok := trustedApprovalStandsIn(review.Artifact{}, "org/repo", pr("alice", " alice "), trusted); ok {
		t.Fatal("an approval by the author with stray whitespace must not stand in")
	}
	if _, ok := trustedApprovalStandsIn(review.Artifact{}, "org/repo", pr("alice", "maintainer"), trusted); !ok {
		t.Fatal("control: a trusted approval by someone other than the author must stand in")
	}

	flagged := review.Artifact{Items: []review.Aggregate{{
		Repo: "org/repo", Number: 1, HeadSHA: head, Verdict: review.VerdictIncomplete, RequiresHuman: true,
	}}}
	if _, ok := trustedApprovalStandsIn(flagged, "org/repo", pr("alice", "maintainer"), trusted); ok {
		t.Fatal("an aggregate flagged RequiresHuman must not be satisfied by the stand-in, even when its verdict is incomplete")
	}
}
