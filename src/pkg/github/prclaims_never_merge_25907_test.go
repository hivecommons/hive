package github

import (
	"path/filepath"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25907: a PR that can never merge — a draft, or one
// carrying a never-merge marker (a do-not-merge label) — is not a cover.
// The quorum#197 shape: a draft labelled do-not-merge/work-in-progress
// whose body says it is "a draft PR that is never merged, exactly as the
// maintainer's decision directs", referencing the issue without closing
// it. However strongly such a PR references an issue, parking the issue at
// 040 under it strands the row forever: it can never deliver the work, and
// no scanner is ever offered it.

// TestClaimsFromPR_NeverMergesRecorded pins the scan-time fact: a draft or
// do-not-merge-labelled PR records NeverMerges on every claim it makes, so
// every consumer of the ledger reads the same verdict.
func TestClaimsFromPR_NeverMergesRecorded(t *testing.T) {
	now := time.Now()
	identity := HiveIdentity{AIAuthor: "hive-bot"}
	build := func(mutate func(p *gh.PullRequest)) *gh.PullRequest {
		p := &gh.PullRequest{
			Number:  gh.Ptr(197),
			Title:   gh.Ptr("chore: measure the smart-turn Q2 placement costs (spike C)"),
			Body:    gh.Ptr("Refs #21411 (partial) — on a draft PR that is never merged, exactly as the maintainer's decision directs."),
			State:   gh.Ptr("open"),
			HTMLURL: gh.Ptr("https://github.com/hivecommons/quorum/pull/197"),
			User:    &gh.User{Login: gh.Ptr("hive-bot")},
			Head:    &gh.PullRequestBranch{Ref: gh.Ptr("spike/costs"), SHA: gh.Ptr("ee10a12")},
		}
		if mutate != nil {
			mutate(p)
		}
		return p
	}
	for _, tc := range []struct {
		name   string
		mutate func(p *gh.PullRequest)
		never  bool
	}{
		{"draft PR", func(p *gh.PullRequest) { p.Draft = gh.Ptr(true) }, true},
		{"do-not-merge label", func(p *gh.PullRequest) { p.Labels = []*gh.Label{{Name: gh.Ptr("do-not-merge")}} }, true},
		{"do-not-merge prefix spelling", func(p *gh.PullRequest) { p.Labels = []*gh.Label{{Name: gh.Ptr("do-not-merge/work-in-progress")}} }, true},
		{"label spelling is trimmed", func(p *gh.PullRequest) { p.Labels = []*gh.Label{{Name: gh.Ptr(" Do-Not-Merge/Hold ")}} }, true},
		{"ready PR with no marker", nil, false},
		{"unrelated label is not a marker", func(p *gh.PullRequest) { p.Labels = []*gh.Label{{Name: gh.Ptr("size/XXL")}} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := claimsFromPR(build(tc.mutate), "hivecommons/quorum", identity, now)
			if len(claims) != 1 {
				t.Fatalf("claims = %+v, want exactly one", claims)
			}
			if claims[0].NeverMerges != tc.never {
				t.Fatalf("NeverMerges = %v, want %v (claim %+v)", claims[0].NeverMerges, tc.never, claims[0])
			}
		})
	}
}

// TestNeverMergeClaimKeepsIssueWorkable pins the agent-side verdict: a
// strong hive-authored claim that would suppress an issue into the
// claimed_by_pr bucket does not when its PR can never merge — the issue
// stays in the actionable set with the claim as context, and the stage it
// derives is 010, not 040.
func TestNeverMergeClaimKeepsIssueWorkable(t *testing.T) {
	strong := func(neverMerges bool) IssueClaim {
		return IssueClaim{
			Repo: "acme/widgets", Issue: 17, PRRepo: "acme/widgets", PRNumber: 46,
			Closing: true, NeverMerges: neverMerges, ObservedAt: time.Now(),
		}
	}
	run := func(claim IssueClaim) (kept bool, stage stagelabels.Stage, reason string) {
		t.Helper()
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "ledger.json"), testLogger())
		ledger.Reconcile([]IssueClaim{claim}, true)
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{Repo: "acme/widgets", Number: 17, Author: "hive[bot]", AuthorTrusted: true}})
		FilterClaimedIssues(result, ledger, nil, testLogger())
		if len(result.Issues.Items) != 1 {
			return false, stagelabels.None, ""
		}
		in := IssueStageInputs(result)[0]
		s, _, r := IssueStageFor(in, func(string, int) stagelabels.Stage { return stagelabels.Fixing })
		return true, s, r
	}

	t.Run("never-merge claim stays actionable at 010", func(t *testing.T) {
		kept, stage, reason := run(strong(true))
		if !kept {
			t.Fatal("issue was suppressed under a never-merge PR; want it kept actionable")
		}
		if stage != stagelabels.Actionable {
			t.Fatalf("stage = %s, want 010 under a never-merge PR", stage)
		}
		if want := "never-merge PR #46 references it (a draft or a never-merge marker); the issue is still workable"; reason != want {
			t.Fatalf("reason = %q, want %q", reason, want)
		}
	})
	t.Run("ordinary strong claim still suppresses", func(t *testing.T) {
		kept, _, _ := run(strong(false))
		if kept {
			t.Fatal("issue was kept under an ordinary open hive PR; want it suppressed as before")
		}
	})
}
