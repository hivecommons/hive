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

// One-task permit (#24846 H21).
//
// A relay started with HIVE_MAX_NEW_TASKS stops asking for work once it has
// taken that many new tasks, and HIVE_FIX_ONLY starts a relay in that state.
// `hivectl relay permit` lets the running relay take one more new task without
// a restart. It writes relay-permit.json beside relay-control.json, a file of
// its own so a permit never replaces a drain, pause or hand-back that is in
// force. The relay takes each permit once, keyed by its id, and reports the
// cap in relay-status.json's batch object.

// RelayPermitSchemaV1 names the permit file's shape.
const RelayPermitSchemaV1 = "hive.relay.permit/v1"

const relayPermitFileName = "relay-permit.json"

// relayPermitWait bounds how long permit waits for the relay to take it; the
// relay polls its control files every 2 seconds.
var relayPermitWait = 15 * time.Second

// ErrRelayNoBatchCap reports a relay with no task cap to lift: it was started
// without HIVE_MAX_NEW_TASKS or HIVE_FIX_ONLY, or it is older than the permit.
var ErrRelayNoBatchCap = errors.New("the relay reports no task cap (no HIVE_MAX_NEW_TASKS or HIVE_FIX_ONLY, or a relay older than this hivectl); nothing to permit")

// relayPermitFile is what hivectl writes and the relay reads.
type relayPermitFile struct {
	Schema      string `json:"schema"`
	ID          string `json:"id"`
	PID         int    `json:"pid"`
	StartedAt   string `json:"started_at"`
	RequestedAt string `json:"requested_at"`
}

// PermitRelayInstance lets the live relay take one more new task past its cap
// and waits until the relay has taken the permit. It always writes a new
// permit, so permitting twice allows two more tasks; it reports that as
// changed. A relay with no cap is ErrRelayNoBatchCap.
func PermitRelayInstance(ctx context.Context, instance *ProfileStore) (bool, error) {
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
	if snap.Batch == nil {
		return false, ErrRelayNoBatchCap
	}
	now := relayControlNow().UTC().Format(time.RFC3339Nano)
	permit := relayPermitFile{
		Schema:      RelayPermitSchemaV1,
		ID:          now,
		PID:         snap.PID,
		StartedAt:   snap.StartedAt,
		RequestedAt: now,
	}
	if err := writeRelayPermit(filepath.Join(instance.dir, relayPermitFileName), permit); err != nil {
		return false, err
	}
	err = waitRelaySnapshot(ctx, instance, relayPermitWait, func(s relayStatusSnapshot) (bool, error) {
		return s.Batch != nil && s.Batch.PermitID != nil && *s.Batch.PermitID == permit.ID, nil
	})
	if errors.Is(err, errRelayWaitTimeout) {
		return true, fmt.Errorf("the relay has not taken the permit within %s (a relay older than this hivectl ignores it); "+
			"the permit stands and is taken when the relay next reads it", relayPermitWait)
	}
	return err == nil, err
}

// writeRelayPermit replaces the permit file atomically, owner-only.
func writeRelayPermit(path string, permit relayPermitFile) error {
	data, err := json.Marshal(permit)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), relayPermitFileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("write relay permit file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write relay permit file: %w", err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write relay permit file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write relay permit file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write relay permit file: %w", err)
	}
	return nil
}
