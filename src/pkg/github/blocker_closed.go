package github

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The hive lifts `blocked` when what the issue waited on closes. A worker's
// "blocked" report on that issue is kept by the dashboard, which cannot see why
// the label came off, so each lift records when the blocker closed
// (hivecommons/hive#26805). The closing time, not the time of the lift, says
// whether a report is older than the answer to it: an old marker that names a
// long-closed blocker lifts the label off a new report too.

// noteBlockerClosedAt records when repo#number's block was answered.
func (c *Client) noteBlockerClosedAt(repo string, number int, at time.Time) {
	owner, name := c.splitRepo(repo)
	stagelabels.Shared().NoteBlockerClosed(stagelabels.Key(owner+"/"+name, number), at)
}

// noteBlockersClosed is noteBlockerClosedAt for blockers whose closing time the
// caller did not read. GitHub's issue endpoint answers for pull requests too. A
// failed read records nothing: the report then stands and the owner is asked.
func (c *Client) noteBlockersClosed(ctx context.Context, repo string, number int, refs ...blockedOnRef) {
	for _, ref := range refs {
		owner, name := c.splitRepo(ref.repo)
		if at, closed, err := c.IssueClosedAt(ctx, owner, name, ref.number); err == nil && closed {
			c.noteBlockerClosedAt(repo, number, at)
		}
	}
}
