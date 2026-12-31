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

// Relay drain, pause, hand-back and resume (#24535).
//
// A drain, pause or hand-back request is a file the relay owns in its instance directory,
// relay-control.json, beside relay-status.json. The relay polls it, so the
// same channel reaches native, container and krun relays without a new
// signal. The request names the relay run it is meant for (the pid and
// started_at the relay wrote to relay-status.json); the relay ignores a
// request for any other run, so a file left behind never drains the next one.

// RelayControlSchemaV1 names the control file's shape.
const RelayControlSchemaV1 = "hive.relay.control/v1"

const (
	relayControlFileName   = "relay-control.json"
	relayDirectiveDrain    = "drain"
	relayDirectivePause    = "pause"
	relayDirectiveHandBack = "hand_back"
)

// ErrRelayNotRunning reports a verb that needs a live relay finding none.
var ErrRelayNotRunning = errors.New("relay is not running")

// relayControlFile is what hivectl writes and the relay reads.
type relayControlFile struct {
	Schema      string `json:"schema"`
	Directive   string `json:"directive"`
	PID         int    `json:"pid"`
	StartedAt   string `json:"started_at"`
	RequestedAt string `json:"requested_at"`
	// RequestedBy names who asked for the request: RelayDrainByStartCount,
	// "launcher-auto-update" (bin/relay-image-update.sh), or empty for a
	// person's `hivectl relay drain`.
	RequestedBy string `json:"requested_by,omitempty"`
	// UpdateRestart is a display hint written only at the actual update stop.
	UpdateRestart bool `json:"update_restart,omitempty"`
}

// relayControlNow is a seam for tests.
var relayControlNow = time.Now

// RelayDrainByStartCount is the requested_by `relay start --count` records on
// the drains it causes when scaling down (#28143), so a later count can tell
// its own drains from a person's or the launcher's. The launcher's image
// update writes "launcher-auto-update"; a person's `relay drain` writes
// nothing.
const RelayDrainByStartCount = "hivectl-start-count"

// DrainRelayInstance asks the live relay in an instance directory to stop
// asking for new work; its current task runs to completion and it stays
// connected. It reports whether it wrote a new request: draining a relay that
// is already drained succeeds with false. A person's drain takes the request
// over from any asker the file names — one an earlier `relay start --count`
// recorded, or the launcher's image update (whose pending restart then waits
// for the person's `relay resume`) — so the drain is never left credited to a
// count. A relay that is not running is ErrRelayNotRunning.
func DrainRelayInstance(ctx context.Context, instance *ProfileStore) (bool, error) {
	changed, _, err := requestRelayControl(ctx, instance, relayDirectiveDrain, "")
	return changed, err
}

// DrainRelayInstanceForCount is DrainRelayInstance for `relay start --count`
// scaling down: the request it writes names the count as the asker
// (RelayDrainByStartCount), and it never takes a request in force over —
// whoever asked first, a person or the launcher, keeps it (#28143).
func DrainRelayInstanceForCount(ctx context.Context, instance *ProfileStore) (bool, error) {
	changed, _, err := requestRelayControl(ctx, instance, relayDirectiveDrain, RelayDrainByStartCount)
	return changed, err
}

// requestRelayControl writes a directive for the live relay's current run and
// returns whether it wrote one, with the request's requested_at. A directive
// already in force for this run is left alone (changed false), so every verb
// is idempotent — with one exception: a request without requested_by (a
// person) takes the same directive over from an asker the file names, because
// a person can always override the machine and never the other way round.
func requestRelayControl(ctx context.Context, instance *ProfileStore, directive, requestedBy string) (bool, string, error) {
	live, err := RunningContributor(ctx, instance)
	if err != nil {
		return false, "", err
	}
	if live == nil {
		return false, "", ErrRelayNotRunning
	}
	data, err := os.ReadFile(filepath.Join(instance.dir, "relay-status.json"))
	if err != nil {
		return false, "", fmt.Errorf("relay has not written its status yet; try again shortly: %w", err)
	}
	var snap relayStatusSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return false, "", fmt.Errorf("read relay status: %w", err)
	}
	if snap.PID != live.PID || (live.StartedAt != "" && snap.StartedAt != live.StartedAt) {
		return false, "", errors.New("relay has not written its status for this run yet; try again shortly")
	}
	path := filepath.Join(instance.dir, relayControlFileName)
	if current, err := readRelayControl(path); err == nil && current.Directive == directive &&
		current.PID == snap.PID && current.StartedAt == snap.StartedAt &&
		(current.RequestedBy == requestedBy || requestedBy != "") {
		return false, current.RequestedAt, nil
	}
	control := relayControlFile{
		Schema:      RelayControlSchemaV1,
		Directive:   directive,
		PID:         snap.PID,
		StartedAt:   snap.StartedAt,
		RequestedAt: relayControlNow().UTC().Format(time.RFC3339Nano),
		RequestedBy: requestedBy,
	}
	if err := writeRelayControl(path, control); err != nil {
		return false, "", err
	}
	return true, control.RequestedAt, nil
}

// ResumeRelayInstance withdraws a drain, pause or hand-back request. It
// reports whether there was one to withdraw; resuming a relay that has none
// succeeds with false. A paused relay thaws its agent and carries on with the
// same task; a relay that handed its task back asks for work again.
func ResumeRelayInstance(_ context.Context, instance *ProfileStore) (bool, error) {
	path := filepath.Join(instance.dir, relayControlFileName)
	current, readErr := readRelayControl(path)
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("remove relay control file: %w", err)
	}
	return readErr == nil && relayHoldingDirective(current.Directive), nil
}

func relayHoldingDirective(directive string) bool {
	switch directive {
	case relayDirectiveDrain, relayDirectivePause, relayDirectiveHandBack:
		return true
	}
	return false
}

// relayStateFileMaxBytes caps a read of relay-control.json or, in the
// auto-update watcher, relay-status.json: both are small JSON objects.
const relayStateFileMaxBytes int64 = 1 << 20

// readRelayControl reads the control file without following a link or
// blocking on a FIFO: the instance directory is writable from inside the
// container, and the auto-update watcher reads it during the launch (#28142).
func readRelayControl(path string) (relayControlFile, error) {
	var control relayControlFile
	data, err := readStagedFile(path, relayStateFileMaxBytes)
	if err != nil {
		return control, err
	}
	err = json.Unmarshal(data, &control)
	return control, err
}

// relayDrainRequestedBy names who asked for the drain a relay reports it
// honours: the requested_by on its control file, or "" when the file is gone
// or names no asker. The relay itself decides that it is drained, so a file
// for an earlier run never reaches here as a drain of the current one.
func relayDrainRequestedBy(instance *ProfileStore) string {
	current, err := readRelayControl(filepath.Join(instance.dir, relayControlFileName))
	if err != nil || current.Directive != relayDirectiveDrain {
		return ""
	}
	return current.RequestedBy
}

// writeRelayControl replaces the control file atomically, owner-only, so the
// relay never reads half a request.
func writeRelayControl(path string, control relayControlFile) error {
	return writeRelayControlJSON(path, control, "relay control")
}

func writeRelayControlJSON(path string, control any, description string) error {
	data, err := json.Marshal(control)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("write %s file: %w", description, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s file: %w", description, err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s file: %w", description, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s file: %w", description, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s file: %w", description, err)
	}
	return nil
}
