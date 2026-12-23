package github

import (
	"context"
	"strings"
	"testing"
)

// hivecommons/hivecommons.github.io#429: the hive's agent merged main into
// its own branch with git (committer is the App, not web-flow). That is no
// base-sync, but the PR's own files are read so the planner can keep the
// base's files out of the review (hivecommons/hive#25781).
func TestReviewDeltaDiffAgentMergeReadsPROwnFiles(t *testing.T) {
	compares := rdSingleMerge()
	m := rdHiveMerge(rdMerge, rdPrev, rdBase)
	m.Committer = rdApp
	compares[rdPrev+"..."+rdMerge] = rdCompareJSON(rdPrev, []rdCommit{m}, "elements/valkey/valkey.bst", "docs/skills/index.md")
	c, calls := rdServer(t, compares)
	d := c.ReviewDeltaDiff(context.Background(), "acme/app", "main", rdPrev, rdMerge)
	if !d.Known || d.BaseSync || d.PRFiles != nil || d.BaseFiles != nil {
		t.Fatalf("diff = %+v, want known, not a base-sync", d)
	}
	if !d.MergeOwnFilesKnown || strings.Join(d.MergeOwnFiles, ",") != "elements/cups/libcupsfilters.bst" {
		t.Fatalf("MergeOwnFilesKnown=%v MergeOwnFiles=%v, want the PR's own files from main...head", d.MergeOwnFilesKnown, d.MergeOwnFiles)
	}
	if len(*calls) != 2 {
		t.Fatalf("compares = %v, want 2 (delta, PR side)", *calls)
	}
	// A person's merge keeps today's behaviour: no PR-side read.
	human := rdSingleMerge()
	hm := rdHiveMerge(rdMerge, rdPrev, rdBase)
	hm.Author = "octocat"
	hm.Committer = "octocat"
	human[rdPrev+"..."+rdMerge] = rdCompareJSON(rdPrev, []rdCommit{hm}, "elements/valkey/valkey.bst")
	c, calls = rdServer(t, human)
	if d := c.ReviewDeltaDiff(context.Background(), "acme/app", "main", rdPrev, rdMerge); d.MergeOwnFilesKnown || len(*calls) != 1 {
		t.Fatalf("person's merge: MergeOwnFilesKnown=%v compares=%v, want false and 1", d.MergeOwnFilesKnown, *calls)
	}
}
