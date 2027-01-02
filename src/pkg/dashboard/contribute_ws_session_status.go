package dashboard

import "time"

// This file holds ContributorConnection's relay session-status state — the
// headlessWriteTask / headlessWriteUnix / headlessWriteAt fields declared on
// the struct in contribute_ws.go. A relay puts the #29473 session-status
// piggyback on every task_progress heartbeat: task_state (the runner's coarse
// state) and last_write_unix (the newest write to the CLI's own session
// transcript, the truest actively-working proof — a heads-down session can
// stream nothing to stdout while its transcript keeps growing). The handlers
// record it through rememberTaskProgressLocked beside #29480's pane-snapshot
// signal (contribute_ws_tmux_output.go), and sessionActivityAt reads both, so
// the quiet-claim rules and the monitor row treat a working session whose
// transcript keeps advancing exactly like one whose captured output changes.
// It lives here so contribute_ws.go, already at its go-file-size-ratchet
// baseline, does not grow with it (hivecommons/hive#29473).

// sessionStateWorking is the task_state a relay reports while its session
// runs the task. Only a working state paired with an advancing transcript
// write counts as in-flight activity: the heartbeat alone is presence, which
// is the distinction the no-evidence rule exists to make.
const sessionStateWorking = "working"

// rememberTaskProgressLocked records one task_progress heartbeat's
// relay-reported state: the pane snapshot (rememberTmuxOutputLocked, #29480)
// and the session-status piggyback (rememberSessionStatusLocked, #29473).
// The caller holds c.mu.
func (c *ContributorConnection) rememberTaskProgressLocked(taskID string, output []string, state string, lastWriteUnix int64, at time.Time) {
	c.rememberTmuxOutputLocked(taskID, output, at)
	c.rememberSessionStatusLocked(taskID, state, lastWriteUnix, at)
}

// rememberSessionStatusLocked records the session-status piggyback of one
// heartbeat. The relay's own clock is not trusted: a last_write_unix that
// ADVANCES past the last value seen for this task stamps headlessWriteAt with
// the hub's clock, so a relay whose clock runs ahead can neither fake
// freshness nor be penalized for skew — only the fact that the transcript
// grew, reported while the session said it was working, moves the timestamp.
// The first value seen for a task only seeds the baseline: the mtime it
// reports can predate the claim — a transcript untouched since before the
// relay picked the item up, or since its connection was rebuilt — so it must
// not read as activity; only a value that advances past a seeded baseline
// stamps, one heartbeat later at the earliest. A state other than working
// records nothing: only a session that reports working AND keeps writing its
// transcript is in-flight activity. The caller holds c.mu.
func (c *ContributorConnection) rememberSessionStatusLocked(taskID, state string, lastWriteUnix int64, at time.Time) {
	if taskID == "" || state != sessionStateWorking || lastWriteUnix <= 0 {
		return
	}
	if c.headlessWriteTask != taskID {
		c.headlessWriteTask = taskID
		c.headlessWriteUnix = 0
		c.headlessWriteAt = time.Time{}
	}
	if lastWriteUnix <= c.headlessWriteUnix {
		return
	}
	seeded := c.headlessWriteUnix > 0
	c.headlessWriteUnix = lastWriteUnix
	if seeded {
		c.headlessWriteAt = at
	}
}
