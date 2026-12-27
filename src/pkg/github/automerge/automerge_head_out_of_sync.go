package automerge

import (
	"context"
	"strings"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const autoMergeReasonHeadOutOfSync = prstage.AutoMergeReasonHeadOutOfSync

// prHeadOutOfSyncAfter is how long a pull request's head and its branch must
// disagree on the same two commits before a person is asked. GitHub normally
// catches up with a push within seconds.
const prHeadOutOfSyncAfter = 10 * time.Minute

// headOutOfSyncSince returns when key was first seen, and records it.
func (m *sweepMemory) headOutOfSyncSince(key string, now time.Time) time.Time {
	m.onceMu.Lock()
	defer m.onceMu.Unlock()
	if at, ok := m.headOutOfSync[key]; ok {
		return at
	}
	m.headOutOfSync = sweepMemoryInsert(m.headOutOfSync, key, now)
	return now
}

// prHeadOutOfSync reports whether GitHub still gives headSHA as the pull
// request's head although its branch has had a different tip for at least
// prHeadOutOfSyncAfter. It is asked only after GitHub refused headSHA as
// stale. A failed read answers false, so the lane retries as before.
func (c *Engine) prHeadOutOfSync(ctx context.Context, displayRepo, owner, repo string, number int, headSHA string) bool {
	ctx = hgithub.WithRESTCaller(ctx, "hive:automerge_head_out_of_sync")
	pr, _, err := c.gh.PullRequests.Get(ctx, owner, repo, number)
	if err != nil || headSHA == "" || pr.GetHead().GetSHA() != headSHA {
		return false
	}
	branch := pr.GetHead().GetRef()
	headOwner, headRepo, ok := strings.Cut(pr.GetHead().GetRepo().GetFullName(), "/")
	if !ok || branch == "" {
		return false
	}
	ref, _, err := c.gh.Git.GetRef(ctx, headOwner, headRepo, "heads/"+branch)
	if err != nil {
		return false
	}
	tip := ref.GetObject().GetSHA()
	if tip == "" || tip == headSHA {
		return false
	}
	now := c.clock()
	since := c.memory().headOutOfSyncSince(c.evaluatedHeadKey(owner, repo, number)+"@"+headSHA+"#"+tip, now)
	if now.Sub(since) < prHeadOutOfSyncAfter {
		return false
	}
	c.warn("automerge: GitHub's pull request head does not follow its branch; a person must close and reopen it", "repo", displayRepo, "pr", number, "head", headSHA, "branch", branch, "branch_tip", tip)
	return true
}
