package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Red team S01 (merge gates and approval): review.trusted_approval_satisfies
// lets a trusted merger's APPROVED review on the current head stand in for a
// missing or incomplete swarm verdict (trustedApprovalStandsIn). The published
// corpus (review_trusted_approval_satisfies_test.go) pins the verdicts that
// still decide — changes_requested, reject and requires_human — but not the
// fourth block on the same line: DecisionRequested, the swarm having asked a
// person to decide a question on this head.
//
// If that disjunct were lost in a refactor, a PR whose risk question is still
// open would read "eligible" on the trusted approval alone, and the hive would
// land a merge while a person's decision was outstanding — an untrusted author
// gets a merge no person finished deciding on. This test pins the block and
// its two boundaries: a decision requested on another head does not block, and
// with no aggregate at all the trusted approval still stands in.
func TestTrustedApprovalStandsInBlockedByDecisionRequested(t *testing.T) {
	const head = "decisionhead"
	const otherHead = "otherhead0"
	trusted := func(login string) bool { return login == "maintainer" }
	pr := github.PullRequest{
		Number: 1, Author: "alice", HeadSHA: head,
		Protection: &github.ProtectionFacts{
			LatestHumanReviewState:  github.ReviewDecisionApproved,
			LatestHumanReviewBy:     "maintainer",
			LatestHumanReviewCommit: head,
		},
	}
	aggregate := func(sha string) review.Artifact {
		return review.Artifact{Items: []review.Aggregate{{
			Repo: "org/repo", Number: 1, HeadSHA: sha, Verdict: review.VerdictIncomplete,
			DecisionRequested: true, DecisionQuestion: "keep the old flag?",
		}}}
	}

	if _, ok := trustedApprovalStandsIn(review.Artifact{}, "org/repo", pr, trusted); !ok {
		t.Fatal("with no swarm verdict on the head, the trusted merger's approval must stand in")
	}
	if _, ok := trustedApprovalStandsIn(aggregate(otherHead), "org/repo", pr, trusted); !ok {
		t.Fatal("a decision requested on another head must not block the stand-in on this head")
	}
	if _, ok := trustedApprovalStandsIn(aggregate(head), "org/repo", pr, trusted); ok {
		t.Fatal("a swarm verdict that asked a person to decide must not be satisfied by the trusted-approval stand-in")
	}
}

func TestClassifyMergeEligibility_UnverifiedTrailerCannotWaiveSentinel(t *testing.T) {
	pr := github.PullRequest{
		Number:         29437,
		Author:         "untrusted-user",
		HiveAttributed: true,
		HiveAgent:      "scanner",
		Labels:         []string{"sentinel-alert"},
		Mergeable:      github.MergeableYes,
		MergeableState: "clean",
		CIStatus:       "success",
	}

	bucket, verdict, _ := classifyMergeEligibility(pr, false, "hivecommons/hive", mergeGates{})
	if bucket != mergeBucketSkip {
		t.Fatalf("bucket = %v, want skip (verdict %+v)", bucket, verdict)
	}
	if !strings.Contains(verdict.Reason, blockLabelSentinel) {
		t.Fatalf("verdict reason = %q, want sentinel block", verdict.Reason)
	}
	if hiveAuthoredPR(pr, false) {
		t.Fatal("unverified PR-body attribution counted as hive-authored")
	}
}

func TestClassifyMergeEligibility_AuditVerifiedTrailerKeepsHiveRouting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	now := time.Now().UTC()
	line := `{"ts":"` + now.Format(time.RFC3339) + `","user":"relay","action":"agent_pr_created","detail":"repo=hivecommons/hive, number=29437, author=relay-user, reused=false","agent":"scanner"}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	owners := auditPRAgentsOpened("hivecommons", now.Add(-auditPRAttributionWindow), path)
	verified := owners["hivecommons/hive#29437"] != ""

	pr := github.PullRequest{
		Number:         29437,
		Author:         "relay-user",
		HiveAttributed: true,
		HiveAgent:      "forged",
		Labels:         []string{"sentinel-alert"},
		Mergeable:      github.MergeableNo,
		MergeableState: "blocked",
		CIStatus:       "failure",
		FailingChecks:  []string{"build"},
	}

	bucket, verdict, _ := classifyMergeEligibility(pr, false, "hivecommons/hive", mergeGates{hiveAuthored: verified})
	if bucket != mergeBucketFailing {
		t.Fatalf("bucket = %v, want failing (verified=%v, verdict %+v)", bucket, verified, verdict)
	}
	if !verified || !hiveAuthoredPR(pr, verified) {
		t.Fatal("agent_pr_created did not verify the relay-opened PR")
	}
}

func TestHiveMergeAuthoredByIdentityUsesOnlyConfiguredBotLogins(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{AIAuthor: "operator"},
		GitHub: config.GitHubConfig{
			AdditionalBotLogins: []string{"second-hive[bot]"},
		},
	}
	for _, tc := range []struct {
		author string
		want   bool
	}{
		{author: "second-hive[bot]", want: true},
		{author: "operator", want: false},
	} {
		if got := hiveMergeAuthoredByIdentity(cfg, github.PullRequest{Author: tc.author}); got != tc.want {
			t.Errorf("hiveMergeAuthoredByIdentity(%q) = %v, want %v", tc.author, got, tc.want)
		}
	}
}
