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
// so contribute_ws.go, already over its size ratchet, does not grow with it
// (hivecommons/hive#29473).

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

// sessionActivityAt reports when the connection's session was last seen
// actively working while its task lease was renewing: the in-flight signal
// behind the row's working state and the claim's session-activity
// keep-alive. It is the later of #29480's pane-snapshot change and #29473's
// session-status piggyback (a working task_state whose transcript write
// advanced, contribute_ws_session_status.go), and is zero unless that instant
// belongs to taskID and postdates the claim was taken, the lease renewed
// inside wsTaskTimeout, and the claim is younger than
// taskSessionActivityLimit — both halves of the signal are the
// contributor-operated relay's own report, so past that bound it no longer
// vouches for the claim. The caller holds c.mu.
func (c *ContributorConnection) sessionActivityAt(taskID string, claimedAt, now time.Time) time.Time {
	var at time.Time
	if c.tmuxOutputTask == taskID {
		at = c.tmuxOutputAt
	}
	if c.headlessWriteTask == taskID && c.headlessWriteAt.After(at) {
		at = c.headlessWriteAt
	}
	if at.IsZero() {
		return time.Time{}
	}
	if !claimedAt.IsZero() && now.Sub(claimedAt) >= taskSessionActivityLimit {
		return time.Time{}
	}
	if !at.After(claimedAt) ||
		c.lastLeaseRenew.IsZero() || now.Sub(c.lastLeaseRenew) > wsTaskTimeout {
		return time.Time{}
	}
	return at
}
