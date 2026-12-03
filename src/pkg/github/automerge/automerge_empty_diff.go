package automerge

import (
	"context"

	gh "github.com/google/go-github/v72/github"
)

// emptyDiffMergeSkip leaves an empty PR to the supersession closer. A failed
// file-list read is not proof of an empty diff and must not block a merge.
func (c *Engine) emptyDiffMergeSkip(ctx context.Context, owner, repo string, pr *gh.PullRequest) (bool, string) {
	files, err := ListChangedFiles(ctx, c.gh, owner, repo, pr)
	if err == nil && len(files) == 0 {
		if audit, ok := c.transport.(interface {
			RecordEmptyDiffMergeSkip(repo string, number int, head string)
		}); ok {
			audit.RecordEmptyDiffMergeSkip(owner+"/"+repo, pr.GetNumber(), pr.GetHead().GetSHA())
		}
		return true, "empty-diff"
	}
	return false, ""
}
