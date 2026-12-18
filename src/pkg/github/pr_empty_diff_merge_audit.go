package github

// RecordEmptyDiffMergeSkip records why an automerge lane left a PR unmerged.
func (c *Client) RecordEmptyDiffMergeSkip(repo string, number int, head string) {
	if c == nil {
		return
	}
	c.recordWriteAudit("automerge_skipped", InvocationMeta{Agent: AttributionAgentGovernor},
		WriteTarget{Repo: repo, Number: number}, "reason", "empty-diff", "head", head)
}
