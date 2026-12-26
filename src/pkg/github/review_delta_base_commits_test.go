package github

import (
	"context"
	"testing"
)

// GitHub's compare of the reviewed head with an update-branch merge lists the
// base's own commits as well as the merge: they are new to the head too. The
// base-sync proof must follow the pull request's side of the merge and not ask
// the base's commits to be hive merges (hivecommons/hive#27234).
func TestReviewDeltaDiffBaseSyncListsTheBaseCommits(t *testing.T) {
	const oldBase = "6666666666666666666666666666666666666666"
	baseCommit := func(sha, parent, author string) rdCommit {
		return rdCommit{SHA: sha, Parents: []string{parent}, Author: author, Committer: "web-flow"}
	}
	delta := []string{"elements/valkey/valkey.bst", "docs/skills/index.md"}
	for _, tc := range []struct {
		name    string
		commits []rdCommit
		want    bool
	}{
		{"one base commit and the merge", []rdCommit{
			baseCommit(rdBase, oldBase, rdApp),
			rdHiveMerge(rdMerge, rdPrev, rdBase),
		}, true},
		{"two base commits, one by a person, and the merge", []rdCommit{
			baseCommit(rdBase0, oldBase, "octocat"),
			baseCommit(rdBase, rdBase0, rdApp),
			rdHiveMerge(rdMerge, rdPrev, rdBase),
		}, true},
		{"two hive merges, each with its base commit", []rdCommit{
			baseCommit(rdBase0, oldBase, rdApp),
			rdHiveMerge(rdMerge0, rdPrev, rdBase0),
			baseCommit(rdBase, rdBase0, rdApp),
			rdHiveMerge(rdMerge, rdMerge0, rdBase),
		}, true},
		{"a pull request commit before the merge", []rdCommit{
			baseCommit(rdBase, oldBase, rdApp),
			{SHA: rdMerge0, Parents: []string{rdPrev}, Author: rdApp, Committer: "web-flow"},
			rdHiveMerge(rdMerge, rdMerge0, rdBase),
		}, false},
		{"a person's merge", []rdCommit{
			baseCommit(rdBase, oldBase, rdApp),
			{SHA: rdMerge, Parents: []string{rdPrev, rdBase}, Author: "octocat", Committer: "web-flow"},
		}, false},
		{"a merge pushed with git", []rdCommit{
			baseCommit(rdBase, oldBase, rdApp),
			{SHA: rdMerge, Parents: []string{rdPrev, rdBase}, Author: rdApp, Committer: rdApp},
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compares := rdSingleMerge()
			compares[rdPrev+"..."+rdMerge] = rdCompareJSON(oldBase, tc.commits, delta...)
			compares[rdPrev+"..."+rdBase] = rdCompareJSON(oldBase, []rdCommit{{SHA: rdBase0}, {SHA: rdBase}}, delta...)
			c, _ := rdServer(t, compares)
			d := c.ReviewDeltaDiff(context.Background(), "acme/app", "main", rdPrev, rdMerge)
			if !d.Known || d.BaseSync != tc.want || d.BaseSyncOnly() != tc.want {
				t.Fatalf("Known=%v BaseSync=%v BaseSyncOnly=%v, want Known=true BaseSync=%v BaseSyncOnly=%v", d.Known, d.BaseSync, d.BaseSyncOnly(), tc.want, tc.want)
			}
		})
	}
}
