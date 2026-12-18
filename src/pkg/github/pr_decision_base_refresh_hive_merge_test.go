package github

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// A hive agent merges the base into its own branch with `git merge` and
// pushes it unsigned under the App's noreply address, so GitHub attributes
// the merge to the App without verifying it. CheckHiveBaseMerge accepts
// that merge (and one attributed to another of the hive's logins) when it
// has two parents and its other parent is the base merge-base, even when it
// resolved conflicts and changed the PR's diff; CheckBaseRefresh, which
// carries approvals and decisions, still refuses it, and the two answers
// never share a memo.
func TestCheckHiveBaseMergeAcceptsTheHivesOwnUnsignedMerge(t *testing.T) {
	const oldHead, newHead, baseTip, app, aiAuthor = "aaaa", "bbbb", "b45e", "kubestellar-hive[bot]", "hive-clanker"
	isHive := func(login string) bool { return strings.EqualFold(login, aiAuthor) }
	unsigned := func(author, committer string) func(*gh.RepositoryCommit) {
		return func(c *gh.RepositoryCommit) {
			c.Author, c.Committer = &gh.User{Login: gh.Ptr(author)}, &gh.User{Login: gh.Ptr(committer)}
			c.Commit.Verification.Verified = gh.Ptr(false)
		}
	}
	same := refreshFile("a.go", "blob1", "@@ -1 +1 @@ x")
	for _, tc := range []struct {
		name     string
		mutate   func(*gh.RepositoryCommit)
		newFile  *gh.CommitFile
		parents  []string
		hive     bool
		verified bool
	}{
		{name: "verified update-branch merge by the App", mutate: func(*gh.RepositoryCommit) {}, newFile: same, hive: true, verified: true},
		{name: "an agent's unsigned merge as the App", mutate: unsigned(app, app), newFile: same, hive: true},
		// project.ai_author is a real GitHub account whose email the agent
		// commits with, so GitHub links the merge to that account.
		{name: "an agent's unsigned merge linked to an account-backed ai_author", mutate: unsigned(aiAuthor, aiAuthor), newFile: same, hive: true},
		// With github.app_authored_prs off the agent's email may link to no
		// account: GitHub returns no author login and nothing is carried.
		{name: "an agent's merge GitHub links to no account", mutate: func(c *gh.RepositoryCommit) {
			c.Author, c.Committer = nil, nil
			c.Commit.Verification.Verified = gh.Ptr(false)
		}, newFile: same},
		{name: "an agent's conflict-resolving merge that changed the diff", mutate: unsigned(app, app), newFile: refreshFile("a.go", "blob9", "@@ -1 +1 @@ y"), hive: true},
		{name: "the App's verified merge that changed the diff", mutate: func(*gh.RepositoryCommit) {}, newFile: refreshFile("a.go", "blob9", "@@ -1 +1 @@ y"), hive: true},
		{name: "an agent's merge of another branch", mutate: unsigned(app, app), newFile: same, parents: []string{oldHead, "feature9"}},
		{name: "an agent's single-parent commit", mutate: unsigned(app, app), newFile: same, parents: []string{oldHead}},
		{name: "a person's unsigned merge", mutate: unsigned("mendezr", "mendezr"), newFile: same},
		{name: "a person's merge the App committed", mutate: unsigned("mendezr", app), newFile: same},
		{name: "another bot's merge", mutate: unsigned("renovate[bot]", "renovate[bot]"), newFile: same},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parents := tc.parents
			if parents == nil {
				parents = []string{oldHead, baseTip}
			}
			commit := refreshCommit(newHead, app, parents...)
			tc.mutate(commit)
			api := &fakeBaseRefreshRepos{
				commits:  map[string]*gh.RepositoryCommit{newHead: commit},
				compares: map[string]*gh.CommitsComparison{"v5..." + oldHead: refreshCompare("0ld", same), "v5..." + newHead: refreshCompare(baseTip, tc.newFile)},
			}
			checker := &BaseRefreshChecker{}
			ok, definite := checker.CheckHiveBaseMerge(context.Background(), api, "acme", "widget", 7, "v5", oldHead, newHead, app, isHive)
			if ok != tc.hive || !definite {
				t.Fatalf("CheckHiveBaseMerge = %v (definite %v), want %v", ok, definite, tc.hive)
			}
			if got, seen := checker.KnownHiveBaseMerge("acme", "widget", 7, oldHead, newHead); !seen || got != tc.hive {
				t.Fatalf("KnownHiveBaseMerge = %v (seen %v), want the answer memoised", got, seen)
			}
			if _, seen := checker.Known("acme", "widget", 7, oldHead, newHead); seen {
				t.Fatal("CheckHiveBaseMerge wrote the verified base-refresh memo")
			}
			if got, _ := checker.CheckBaseRefresh(context.Background(), api, "acme", "widget", 7, "v5", oldHead, newHead, app); got != tc.verified {
				t.Fatalf("CheckBaseRefresh = %v, want %v: only a GitHub-verified App merge carries an approval", got, tc.verified)
			}
		})
	}
}

// Attribution is all a hive base merge needs, so an empty App login (a hive
// with no App) or no identity at all accepts nothing new.
func TestCheckHiveBaseMergeNeedsAnIdentity(t *testing.T) {
	const oldHead, newHead, baseTip = "aaaa", "bbbb", "b45e"
	same := refreshFile("a.go", "blob1", "@@ -1 +1 @@ x")
	commit := refreshCommit(newHead, "someone", oldHead, baseTip)
	commit.Committer = &gh.User{Login: gh.Ptr("someone")}
	commit.Commit.Verification.Verified = gh.Ptr(false)
	api := &fakeBaseRefreshRepos{
		commits:  map[string]*gh.RepositoryCommit{newHead: commit},
		compares: map[string]*gh.CommitsComparison{"v5..." + oldHead: refreshCompare("0ld", same), "v5..." + newHead: refreshCompare(baseTip, same)},
	}
	if ok, _ := (&BaseRefreshChecker{}).CheckHiveBaseMerge(context.Background(), api, "acme", "widget", 7, "v5", oldHead, newHead, "", func(string) bool { return true }); ok {
		t.Fatal("no App login: accepted")
	}
	ai := refreshCommit(newHead, "hive-clanker", oldHead, baseTip)
	ai.Committer = &gh.User{Login: gh.Ptr("hive-clanker")}
	ai.Commit.Verification.Verified = gh.Ptr(false)
	api.commits[newHead] = ai
	if ok, _ := (&BaseRefreshChecker{}).CheckHiveBaseMerge(context.Background(), api, "acme", "widget", 7, "v5", oldHead, newHead, "kubestellar-hive[bot]", nil); ok {
		t.Fatal("an ai_author merge with no hive identity predicate: accepted")
	}
}
