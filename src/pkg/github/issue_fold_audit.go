package github

import (
	"strconv"
	"strings"
)

// recordIssueFold makes one fold of an agent finding into an open twin
// auditable (hivecommons/hive#24287): before it, the
// <!-- hive-finding-folded --> comment on the twin was the only durable
// trace, so how many findings were folded, into which issue and why could be
// answered only by reading comments. It writes one agent_issue_folded row
// targeting the twin and bumps the counter /api/status reports as
// requestWatcher.consolidated. The comment marker itself is unchanged.
func (c *Client) recordIssueFold(meta InvocationMeta, repo, title string, res CreateIssueResult) {
	c.issueFolds.Add(1)
	c.recordWriteAudit(AuditActionAgentIssueFolded, meta, WriteTarget{Repo: repo, Number: res.Number},
		"folded_title", strconv.Quote(strings.TrimSpace(title)),
		"reason", res.FoldReason)
}

// IssueFoldCount is how many agent findings the issue-request watcher has
// folded into an open twin since this process started; one per
// agent_issue_folded audit row.
func (c *Client) IssueFoldCount() int64 {
	if c == nil {
		return 0
	}
	return c.issueFolds.Load()
}
