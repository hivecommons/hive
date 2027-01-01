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

// sessionActivityAt reports when the connection's captured output last
// changed while its task lease was renewing: the in-flight signal behind the
// row's working state and the claim's session-activity keep-alive. It is
// zero unless the snapshot belongs to taskID and changed after the claim was
// taken, the lease renewed inside wsTaskTimeout, and the claim is younger
// than taskSessionActivityLimit — the pane snapshot and the heartbeat are
// both the contributor-operated relay's own report, so past that bound the
// signal no longer vouches for the claim. The caller holds c.mu.
func (c *ContributorConnection) sessionActivityAt(taskID string, claimedAt, now time.Time) time.Time {
	if c.tmuxOutputTask != taskID {
		return time.Time{}
	}
	if !claimedAt.IsZero() && now.Sub(claimedAt) >= taskSessionActivityLimit {
		return time.Time{}
	}
	if !c.tmuxOutputAt.After(claimedAt) ||
		c.lastLeaseRenew.IsZero() || now.Sub(c.lastLeaseRenew) > wsTaskTimeout {
		return time.Time{}
	}
	return c.tmuxOutputAt
}
