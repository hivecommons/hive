package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Relay pause and hand-back (#24535).
//
// Both ride the drain channel, relay-control.json. Unlike drain they wait for
// the relay to act, reading relay-status.json:
//
//   - pause returns once the relay reports the current task's agent frozen
//     (current_task.paused_at), or that it holds no task, or why it could not
//     freeze it (pause_error: agent_not_found, or unsupported when the task's
//     hive does not advertise task_pause_v1).
//   - hand-back returns once the hub has acknowledged the release
//     (hand_back.state "released"), or the relay reports there was nothing to
//     hand back or that the hub does not take the frame, or the wait runs out.
//
// A request the relay could not honour is withdrawn before the verb fails, so
// the relay goes back to taking work and never acts on it after the operator
// was told it failed.

var (
	// relayPauseWait bounds how long pause waits for the agent to stop; the
	// relay polls its control file every 2 seconds.
	relayPauseWait = 15 * time.Second
	// relayHandBackWait bounds how long hand-back waits for the hub.
	relayHandBackWait = 15 * time.Second
	relayActionPoll   = 250 * time.Millisecond
)

// ErrRelayPauseFailed reports a relay that could not freeze its agent.
var ErrRelayPauseFailed = errors.New("relay could not freeze its agent")

// ErrRelayPauseUnsupported reports a task whose hive does not take a paused
// task (task_pause_v1: contribute.pause_max_hold_s is 0, or an older hub). A
// frozen agent would stop renewing the task's lease and the hive would reclaim
// it as a failure, so the relay refuses and the task keeps running.
var ErrRelayPauseUnsupported = errors.New("the hive does not accept a paused task (task_pause_v1); the task keeps running")

// ErrRelayHandBackUnsupported reports a relay whose hub is not connected or
// does not take task_release; the task stays with the relay.
var ErrRelayHandBackUnsupported = errors.New("the hive is not connected or does not accept a hand-back; the task is kept")

// PauseRelayInstance asks the live relay to freeze its current task's agent
// and take no new work, and waits until it has. It reports whether it wrote a
// new request: pausing a paused relay succeeds with false.
func PauseRelayInstance(ctx context.Context, instance *ProfileStore) (bool, error) {
	changed, requestedAt, err := requestRelayControl(ctx, instance, relayDirectivePause, "")
	if err != nil {
		return false, err
	}
	err = waitRelaySnapshot(ctx, instance, relayPauseWait, func(snap relayStatusSnapshot) (bool, error) {
		if snap.Control == nil || *snap.Control != relayDirectivePause {
			return false, nil
		}
		switch {
		case snap.PauseError == nil || *snap.PauseError == "":
		case *snap.PauseError == "unsupported":
			return true, ErrRelayPauseUnsupported
		default:
			return true, fmt.Errorf("%w: %s", ErrRelayPauseFailed, *snap.PauseError)
		}
		return snap.CurrentTask == nil || snap.CurrentTask.PausedAt != nil, nil
	})
	if errors.Is(err, ErrRelayPauseFailed) || errors.Is(err, ErrRelayPauseUnsupported) {
		withdrawRelayControl(instance, relayDirectivePause, requestedAt)
		return false, err
	}
	if errors.Is(err, errRelayWaitTimeout) {
		return changed, fmt.Errorf("the relay has not confirmed the pause within %s (a relay older than this hivectl cannot pause); "+
			"the request stands until 'hivectl relay resume'", relayPauseWait)
	}
	return changed, err
}

// HandBackRelayInstance asks the live relay to give its current task back to
// the hub at once and then take no new work until resume, and waits for the
// hub's acknowledgement. It reports whether it wrote a new request; handing
// back again before a resume succeeds with false. When the wait runs out the
// release may still complete; the status says where it stands.
func HandBackRelayInstance(ctx context.Context, instance *ProfileStore) (bool, error) {
	changed, requestedAt, err := requestRelayControl(ctx, instance, relayDirectiveHandBack, "")
	if err != nil {
		return false, err
	}
	err = waitRelaySnapshot(ctx, instance, relayHandBackWait, func(snap relayStatusSnapshot) (bool, error) {
		hb := snap.HandBack
		if hb == nil || hb.RequestedAt != requestedAt {
			return false, nil
		}
		switch hb.State {
		case "released", "no_task":
			return true, nil
		case "unsupported":
			return true, ErrRelayHandBackUnsupported
		}
		return false, nil
	})
	if errors.Is(err, ErrRelayHandBackUnsupported) {
		withdrawRelayControl(instance, relayDirectiveHandBack, requestedAt)
		return false, err
	}
	if errors.Is(err, errRelayWaitTimeout) {
		// The request stands and the relay has stopped the agent; only the
		// hub's answer is missing. Report the status rather than fail.
		return changed, nil
	}
	return changed, err
}

var errRelayWaitTimeout = errors.New("timed out waiting for the relay")

// withdrawRelayControl removes the control request a failed verb wrote, so
// the relay stops withholding work for it. It removes only that request
// (same directive and requested_at): one another hivectl has since replaced
// it with stands. Best effort; the verb's own error is what the caller sees.
func withdrawRelayControl(instance *ProfileStore, directive, requestedAt string) {
	path := filepath.Join(instance.dir, relayControlFileName)
	current, err := readRelayControl(path)
	if err != nil || current.Directive != directive || current.RequestedAt != requestedAt {
		return
	}
	_ = os.Remove(path)
}

// waitRelaySnapshot polls the relay's status file until done says so, the
// relay exits, or wait passes (errRelayWaitTimeout).
func waitRelaySnapshot(ctx context.Context, instance *ProfileStore, wait time.Duration, done func(relayStatusSnapshot) (bool, error)) error {
	deadline := time.Now().Add(wait)
	path := filepath.Join(instance.dir, "relay-status.json")
	for {
		if data, err := os.ReadFile(path); err == nil {
			var snap relayStatusSnapshot
			if json.Unmarshal(data, &snap) == nil {
				if ok, err := done(snap); ok || err != nil {
					return err
				}
			}
		}
		if live, err := RunningContributor(ctx, instance); err == nil && live == nil {
			return ErrRelayNotRunning
		}
		if !time.Now().Before(deadline) {
			return errRelayWaitTimeout
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(relayActionPoll):
		}
	}
}
