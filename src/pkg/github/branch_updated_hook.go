package github

import (
	"strings"
	"time"
)

// BranchUpdatedHook observes a successful update-branch the hive performed
// on a PR: repo is owner/repo, fromHead the head the update was made
// against ("" when the caller did not pin one). The clanker rework stats
// use it so the hive's own base merge is never counted as the author's
// rework (hivecommons/hive#20604).
type BranchUpdatedHook func(repo string, number int, fromHead string, at time.Time)

// SetBranchUpdatedHook installs the observer; nil removes it.
func (c *Client) SetBranchUpdatedHook(fn BranchUpdatedHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.branchUpdatedHook.Store(nil)
		return
	}
	c.branchUpdatedHook.Store(&fn)
}

func (c *Client) emitBranchUpdated(repo string, number int, fromHead string) {
	if c == nil {
		return
	}
	hook := c.branchUpdatedHook.Load()
	if hook == nil || *hook == nil {
		return
	}
	(*hook)(repo, number, strings.TrimSpace(fromHead), time.Now().UTC())
}
