package github

import (
	"context"
	"strings"
	"testing"
)

// A merge of the base pushed with git is no base-sync, whoever pushed it, but
// the PR's own files are read so the planner can keep the base's files out of
// the review: an agent's merge (hivecommons/hivecommons.github.io#429,
// hivecommons/hive#25781) and a person's account, which is what a contributor
// relay's merge carries (hivecommons/buzzsaw#453, hivecommons/hive#28244).
func TestReviewDeltaDiffGitMergeReadsPROwnFiles(t *testing.T) {
	for _, pusher := range []string{rdApp, "octocat"} {
		t.Run(pusher, func(t *testing.T) {
			compares := rdSingleMerge()
			m := rdHiveMerge(rdMerge, rdPrev, rdBase)
			m.Author, m.Committer = pusher, pusher
			compares[rdPrev+"..."+rdMerge] = rdCompareJSON(rdPrev, []rdCommit{m}, "elements/valkey/valkey.bst", "docs/skills/index.md")
			compares["main..."+rdPrev] = rdCompareJSON(rdBase0, nil, "elements/cups/libcupsfilters.bst", "elements/cups/dropped.bst")
			c, _ := rdServer(t, compares)
			d := c.ReviewDeltaDiff(context.Background(), "acme/app", "main", rdPrev, rdMerge)
			if !d.Known || d.BaseSync || d.PRFiles != nil || d.BaseFiles != nil {
				t.Fatalf("diff = %+v, want known, not a base-sync", d)
			}
			if !d.MergeOwnFilesKnown || strings.Join(d.MergeOwnFiles, ",") != "elements/cups/libcupsfilters.bst" {
				t.Fatalf("MergeOwnFilesKnown=%v MergeOwnFiles=%v, want the PR's own files from main...head", d.MergeOwnFilesKnown, d.MergeOwnFiles)
			}
			if strings.Join(d.MergeDroppedFiles, ",") != "elements/cups/dropped.bst" {
				t.Fatalf("MergeDroppedFiles = %v, want the file only main...previous holds", d.MergeDroppedFiles)
			}

			// Without the previous head's files a dropped one cannot be told
			// from the base's, so nothing is scoped.
			delete(compares, "main..."+rdPrev)
			if d := c.ReviewDeltaDiff(context.Background(), "acme/app", "main", rdPrev, rdMerge); d.MergeOwnFilesKnown || d.MergeOwnFiles != nil {
				t.Fatalf("previous side unreadable: diff = %+v, want own files unknown", d)
			}
		})
	}
}
