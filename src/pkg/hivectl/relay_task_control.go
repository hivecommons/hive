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

// Per-task control (#24846 H13).
//
// `hivectl relay task pause|resume|hand-back <name> <task-id>` writes
// relay-task-control.json beside relay-control.json: a file of its own, so it
// never replaces a relay-wide drain, pause or hand-back. The relay applies it
// to the one task named, which is its primary task or a parallel fix session,
// and reports the outcome as task_control in its status.

// RelayTaskControlSchemaV1 names the per-task control file's shape.
const RelayTaskControlSchemaV1 = "hive.relay.task_control/v1"

const relayTaskControlFileName = "relay-task-control.json"

// Per-task actions.
const (
	RelayTaskPause    = "pause"
	RelayTaskResume   = "resume"
	RelayTaskHandBack = "hand_back"
)

// relayTaskControlWait bounds how long the verb waits for the relay to take
// the request; the relay polls its control files every 2 seconds.
var relayTaskControlWait = 15 * time.Second

var (
	// ErrRelayTaskNotFound reports a task id the relay is not running.
	ErrRelayTaskNotFound = errors.New("the relay is not running that task")
	// ErrRelayTaskUnsupported reports a hub that does not advertise the protocol the action needs.
	ErrRelayTaskUnsupported = errors.New("the task's hive does not support that action")
	// ErrRelayTaskPauseHeld reports a task paused by the relay-wide pause.
	ErrRelayTaskPauseHeld = errors.New("the task is held by the relay-wide pause; lift it with 'hivectl relay resume'")
)

type relayTaskControlFile struct {
	Schema      string `json:"schema"`
	ID          string `json:"id"`
	PID         int    `json:"pid"`
	StartedAt   string `json:"started_at"`
	RequestedAt string `json:"requested_at"`
	TaskID      string `json:"task_id"`
	Action      string `json:"action"`
}

// ControlRelayTask asks the live relay to pause, resume or hand back one task
// and waits until it reports the outcome. It reports whether the task changed.
func ControlRelayTask(ctx context.Context, instance *ProfileStore, taskID, action string) (bool, error) {
	if taskID == "" {
		return false, errors.New("a task id is required")
	}
	live, err := RunningContributor(ctx, instance)
	if err != nil {
		return false, err
	}
	if live == nil {
		return false, ErrRelayNotRunning
	}
	data, err := os.ReadFile(filepath.Join(instance.dir, "relay-status.json"))
	if err != nil {
		return false, fmt.Errorf("relay has not written its status yet; try again shortly: %w", err)
	}
	var snap relayStatusSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return false, fmt.Errorf("read relay status: %w", err)
	}
	if snap.PID != live.PID || (live.StartedAt != "" && snap.StartedAt != live.StartedAt) {
		return false, errors.New("relay has not written its status for this run yet; try again shortly")
	}
	now := relayControlNow().UTC().Format(time.RFC3339Nano)
	req := relayTaskControlFile{
		Schema: RelayTaskControlSchemaV1, ID: now, PID: snap.PID, StartedAt: snap.StartedAt,
		RequestedAt: now, TaskID: taskID, Action: action,
	}
	if err := writeRelayTaskControl(filepath.Join(instance.dir, relayTaskControlFileName), req); err != nil {
		return false, err
	}
	var outcome string
	err = waitRelaySnapshot(ctx, instance, relayTaskControlWait, func(s relayStatusSnapshot) (bool, error) {
		if s.TaskControl == nil || s.TaskControl.ID != req.ID {
			return false, nil
		}
		outcome = s.TaskControl.State
		return true, nil
	})
	if errors.Is(err, errRelayWaitTimeout) {
		return true, fmt.Errorf("the relay has not applied the request within %s (a relay older than this hivectl ignores it); "+
			"the request stands and is applied when the relay next reads it", relayTaskControlWait)
	}
	if err != nil {
		return false, err
	}
	switch outcome {
	case "task_not_found":
		return false, fmt.Errorf("%w: %s", ErrRelayTaskNotFound, taskID)
	case "unsupported":
		return false, ErrRelayTaskUnsupported
	case "relay_pause_holds":
		return false, ErrRelayTaskPauseHeld
	case "agent_not_found":
		return false, errors.New("the relay could not find the task's agent process")
	}
	return true, nil
}

// writeRelayTaskControl replaces the per-task control file atomically, owner-only.
func writeRelayTaskControl(path string, req relayTaskControlFile) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), relayTaskControlFileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("write relay task control file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write relay task control file: %w", err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write relay task control file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write relay task control file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write relay task control file: %w", err)
	}
	return nil
}
