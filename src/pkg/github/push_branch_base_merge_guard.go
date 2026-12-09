package github

import (
	"context"
	"fmt"
	"strings"
)

// pushBranchBaseMergeRefusal is the push relay's queue-aware guard
// (queue_aware_base_sync=enforce): a head whose only new commit is a clean
// two-parent merge of the queue-gated base is refused, because the merge
// queue re-tests on the current base and the push would only restart the
// PR's CI. A merge that resolved conflicts, or any non-merge commit, is
// pushed as before. Returns "" to allow the push; any git failure allows it
// (the guard never blocks on what it cannot read).
func (c *Client) pushBranchBaseMergeRefusal(ctx context.Context, dir string, env []string, repo, base, sha string) string {
	if !c.QueueAwareBaseSyncEnforced() {
		return ""
	}
	git := func(args ...string) (string, bool) {
		out, err := pushBranchExec(ctx, dir, env, "git", args...)
		return strings.TrimSpace(out), err == nil
	}
	// The commits the push would publish: those no remote-tracking ref has.
	news, ok := git("rev-list", "--parents", sha, "--not", "--remotes")
	if !ok {
		return ""
	}
	lines := strings.Split(news, "\n")
	if len(lines) != 1 {
		return ""
	}
	fields := strings.Fields(lines[0])
	if len(fields) != 3 {
		return "" // not a lone two-parent merge
	}
	p1, p2 := fields[1], fields[2]
	// The second parent must be on the base.
	refs, ok := git("for-each-ref", "--contains", p2, "--format=%(refname)", "refs/remotes")
	if !ok {
		return ""
	}
	onBase := false
	for _, ref := range strings.Fields(refs) {
		if strings.HasSuffix(ref, "/"+base) {
			onBase = true
			break
		}
	}
	if !onBase {
		return ""
	}
	// Clean: the merge's tree is exactly what git merges automatically.
	merged, ok := git("merge-tree", "--write-tree", p1, p2)
	if !ok {
		return "" // conflicts (non-zero exit) or git too old: push
	}
	tree, ok := git("rev-parse", "--verify", sha+"^{tree}")
	if !ok || strings.Fields(merged + " ")[0] != tree {
		return "" // the merge resolved conflicts or carries extra changes
	}
	d := c.ShouldSkipBaseSync(ctx, BaseSyncCandidate{Repo: repo, Base: base, MergeState: "behind"})
	if !d.Skip {
		return ""
	}
	return fmt.Sprintf("refusing to push a clean merge of %s into the branch: %s; leave the branch behind and let the merge queue test it on the current base", base, d.Reason)
}
