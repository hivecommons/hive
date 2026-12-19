package github

import (
	"sync"
	"time"
)

var (
	issueUnparkedHookMu sync.RWMutex
	issueUnparkedHookFn func(IssueUnparkEvent, time.Time)
)

// SetIssueUnparkedHook installs (or, with nil, removes) the process-wide
// listener notified when a person's answer lifts an issue's park, from a
// `/hive` comment or from the dashboard (hivecommons/hive#25536).
func SetIssueUnparkedHook(fn func(IssueUnparkEvent, time.Time)) {
	issueUnparkedHookMu.Lock()
	issueUnparkedHookFn = fn
	issueUnparkedHookMu.Unlock()
}

func notifyIssueUnparked(event IssueUnparkEvent) {
	issueUnparkedHookMu.RLock()
	fn := issueUnparkedHookFn
	issueUnparkedHookMu.RUnlock()
	if fn != nil {
		fn(event, time.Now())
	}
}

// auditWithUnparkedHook returns an audit callback that notifies the un-parked
// hook and then calls audit, when audit is set.
func auditWithUnparkedHook(audit func(IssueUnparkEvent)) func(IssueUnparkEvent) {
	return func(event IssueUnparkEvent) {
		notifyIssueUnparked(event)
		if audit != nil {
			audit(event)
		}
	}
}
