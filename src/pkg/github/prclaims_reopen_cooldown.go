package github

import (
	"sync"
	"time"
)

var (
	issueReopenCooldownHookMu sync.RWMutex
	issueReopenCooldownHookFn IssueReopenRecorder
)

// SetIssueReopenCooldownHook installs (or, with nil, removes) the process-wide
// listener notified when ClaimLedger.MarkIssueReopened voids a merged claim so
// the contributor hub can clear its independent completion cooldown
// (hivecommons/hive#24084). Kept separate from SetIssueReopenRecorder so
// rebuilding the GitHub client never overwrites the contributor hook.
func SetIssueReopenCooldownHook(fn IssueReopenRecorder) {
	issueReopenCooldownHookMu.Lock()
	issueReopenCooldownHookFn = fn
	issueReopenCooldownHookMu.Unlock()
}

func notifyIssueReopenCooldown(c IssueClaim, at time.Time) {
	issueReopenCooldownHookMu.RLock()
	fn := issueReopenCooldownHookFn
	issueReopenCooldownHookMu.RUnlock()
	if fn != nil {
		fn(c, at)
	}
}

// ReopenedAt returns the post-merge reopen instant that voided the merged
// claim on (repo, issue), if any.
func (l *ClaimLedger) ReopenedAt(repo string, issue int) (time.Time, bool) {
	c, ok := l.LookupAny(repo, issue)
	if !ok || !c.ReopenedAfterMerge() {
		return time.Time{}, false
	}
	return c.ReopenedAt, true
}
