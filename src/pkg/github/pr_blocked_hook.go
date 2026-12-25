package github

// PRBlockedHook is told when the watcher refused an agent's pull request
// because open pull request blockingPR, from another hive agent, edits an
// overlapping set of files. The agent's branch is finished and on the remote;
// issues are the issues it was for.
type PRBlockedHook func(agent, repo string, blockingPR int, issues []int)

// SetPRBlockedHook installs (or with nil, removes) the hook. Safe to call
// before or after the watcher starts.
func (c *Client) SetPRBlockedHook(fn PRBlockedHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.prBlockedHook.Store(nil)
		return
	}
	c.prBlockedHook.Store(&fn)
}
