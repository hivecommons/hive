package dashboard

import (
	"slices"
	"time"
)

// This file holds ContributorConnection's relay pane-snapshot state — the
// tmuxOutput / tmuxOutputTask / tmuxOutputAt fields declared on the struct in
// contribute_ws.go. The task_progress and task_complete handlers record a
// snapshot through rememberTmuxOutputLocked, the quiet-claim rules read
// tmuxOutputAt for in-flight session activity (claims_work_seen.go), and the
// task-run rows hand out the recorded pane through paneTailFor. It lives here
// so contribute_ws.go, already over its size ratchet, does not grow with it.

// rememberTmuxOutputLocked records one relay output snapshot and the instant the
// snapshot changed for this task. The caller holds c.mu. Empty snapshots keep
// the diagnostic state current but do not pretend that output grew.
func (c *ContributorConnection) rememberTmuxOutputLocked(taskID string, output []string, at time.Time) {
	changed := len(output) > 0 && (c.tmuxOutputTask != taskID || !slices.Equal(c.tmuxOutput, output))
	c.tmuxOutput = output
	c.tmuxOutputTask = taskID
	if changed {
		c.tmuxOutputAt = at
	}
}

// paneTailFor returns a bounded, redacted copy of the relay's last pane
// snapshot if the relay reported it for taskID, and nil when the snapshot
// belongs to another task (or there is none) — see tmuxOutputTask. The
// caller holds c.mu.
func (c *ContributorConnection) paneTailFor(taskID string) []string {
	if taskID == "" || c.tmuxOutputTask != taskID {
		return nil
	}
	return boundPaneTail(c.tmuxOutput)
}
