package github

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#21211: projectbluefin/common#1790 sat on branch
// `consumer-validation/actions-812` with a body naming
// `projectbluefin/actions#812`. The branch-name heuristic read 812 as
// common#812, and the supersession sweep then called the PR a duplicate of
// the PR that closed common#812. A branch number the PR itself places in
// another repository is not a claim on the PR's own repository.
func TestClaimsFromPR_BranchNumberNamedInOtherRepo(t *testing.T) {
	now := time.Now()
	identity := HiveIdentity{AIAuthor: "hive-bot"}
	build := func(title, body, branch string) *gh.PullRequest {
		return &gh.PullRequest{
			Number:  gh.Ptr(1790),
			Title:   gh.Ptr(title),
			Body:    gh.Ptr(body),
			State:   gh.Ptr("open"),
			HTMLURL: gh.Ptr("https://github.com/projectbluefin/common/pull/1790"),
			User:    &gh.User{Login: gh.Ptr("castrojo")},
			Head:    &gh.PullRequestBranch{Ref: gh.Ptr(branch), SHA: gh.Ptr("abc1790")},
		}
	}
	const validation = "Consumer validation PR for `projectbluefin/actions#812`. This PR is not meant to be merged."
	for _, tc := range []struct {
		name, repo, title, body, branch string
		want                            int // 0: no claim on repo
		reference                       bool
	}{
		{name: "consumer-validation branch, cross-repo ref in body", repo: "common", title: "ci: validate actions", body: validation, branch: "consumer-validation/actions-812"},
		{name: "qualified PR repo", repo: "projectbluefin/common", title: "ci: validate actions", body: validation, branch: "consumer-validation/actions-812"},
		{name: "cross-repo ref in title", repo: "common", title: "ci: validate projectbluefin/actions#812", body: "test", branch: "consumer-validation/actions-812"},
		{name: "link to another repo's PR", repo: "common", title: "ci: validate actions", body: "Validates https://github.com/projectbluefin/actions/pull/812 against this repo.", branch: "consumer-validation/actions-812"},
		{name: "link to another repo's issue", repo: "common", title: "ci: validate actions", body: "See https://github.com/projectbluefin/actions/issues/812", branch: "fix/812"},

		{name: "fix/N without cross-repo ref", repo: "common", title: "fix: retry", body: "test", branch: "fix/812", want: 812},
		{name: "issue-N without cross-repo ref", repo: "common", title: "fix: retry", body: "test", branch: "issue-812", want: 812},
		{name: "N-slug without cross-repo ref", repo: "common", title: "fix: retry", body: "test", branch: "812-add-retry", want: 812},
		{name: "cross-repo ref to a different number keeps the claim", repo: "common", title: "fix: retry", body: "Needs projectbluefin/actions#900 first.", branch: "fix/812", want: 812},
		{name: "same repo qualified ref keeps the claim", repo: "projectbluefin/common", title: "fix: retry", body: "Follows projectbluefin/common#812 discussion.", branch: "fix/812", want: 812},
		{name: "same repo qualified ref against bare repo keeps the claim", repo: "common", title: "fix: retry", body: "Follows projectbluefin/common#812 discussion.", branch: "fix/812", want: 812},
		{name: "link to own repo keeps the claim", repo: "common", title: "fix: retry", body: "https://github.com/projectbluefin/common/issues/812", branch: "fix/812", want: 812},
		{name: "same-repo Refs still grades a reference", repo: "common", title: "fix: retry", body: "Refs #812", branch: "fix/812", want: 812, reference: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := claimsFromPR(build(tc.title, tc.body, tc.branch), tc.repo, identity, now)
			var own []IssueClaim
			for _, c := range claims {
				if c.Repo == tc.repo {
					own = append(own, c)
				}
			}
			if tc.want == 0 {
				if len(own) != 0 {
					t.Fatalf("claims on %s = %+v, want none", tc.repo, own)
				}
				return
			}
			if len(own) != 1 || own[0].Issue != tc.want || own[0].Reference != tc.reference || own[0].Closing {
				t.Fatalf("claims on %s = %+v, want one non-closing claim on #%d (reference=%v)", tc.repo, own, tc.want, tc.reference)
			}
		})
	}
}
