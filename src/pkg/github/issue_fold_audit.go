package github

import (
	"strconv"
	"strings"
	"sync/atomic"
)

// issueFolds counts agent findings folded into an open twin since process
// start, across every Client (IssueFoldCount, #24287). It is process-wide,
// not a Client field, because the request relay supervisor runs the
// issue-request watcher on a client it rebuilds (#9621) while /api/status
// reads a different one; a per-client counter left
// requestWatcher.consolidated at 0 through real folds (#25157).
var issueFolds atomic.Int64

// recordIssueFold makes one fold of an agent finding into an open twin
// auditable (hivecommons/hive#24287): before it, the
// <!-- hive-finding-folded --> comment on the twin was the only durable
// trace, so how many findings were folded, into which issue and why could be
// answered only by reading comments. It writes one agent_issue_folded row
// targeting the twin and bumps the counter /api/status reports as
// requestWatcher.consolidated. The comment marker itself is unchanged.
func (c *Client) recordIssueFold(meta InvocationMeta, repo, title string, res CreateIssueResult) {
	issueFolds.Add(1)
	c.recordWriteAudit(AuditActionAgentIssueFolded, meta, WriteTarget{Repo: repo, Number: res.Number},
		"folded_title", strconv.Quote(strings.TrimSpace(title)),
		"reason", res.FoldReason)
}

// IssueFoldCount is how many agent findings the issue-request watcher has
// folded into an open twin since this process started, whichever Client ran
// the watcher; one per agent_issue_folded audit row. The durable count that
// survives restarts is /api/status consolidator.issues_folded.
func IssueFoldCount() int64 {
	return issueFolds.Load()
}
