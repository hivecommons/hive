package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Runtime "no new tasks" (#24846 H9).
//
// `hivectl relay intake` writes relay-intake.json beside relay-control.json: a
// file of its own, so it never replaces a drain, pause or hand-back in force.
// While intake is stopped the relay asks a hive for nothing and declines what
// the hive pushes anyway, rework included, for the whole relay or for named
// hives. Nothing in profiles.yml changes and a restart takes work again. The
// file carries the full state each time and the relay applies it once per id.

// RelayIntakeSchemaV1 names the intake file's shape.
const RelayIntakeSchemaV1 = "hive.relay.intake/v1"

const relayIntakeFileName = "relay-intake.json"

// relayIntakeWait bounds how long the verb waits for the relay to take the
// request; the relay polls its control files every 2 seconds.
var relayIntakeWait = 15 * time.Second

// ErrRelayUnknownHive reports a --hive the relay does not serve.
var ErrRelayUnknownHive = errors.New("the relay does not serve that hive")

// ErrRelayIntakeAllStopped reports resuming one hive while the whole relay is stopped.
var ErrRelayIntakeAllStopped = errors.New("intake is stopped for the whole relay; resume without --hive")

// RelayIntakeV1 is a relay's intake stop: All for every hive, or the hives
// (their canonical ids) it takes nothing from.
type RelayIntakeV1 struct {
	All   bool     `json:"all" yaml:"all"`
	Hives []string `json:"hives,omitempty" yaml:"hives,omitempty"`
}

type relayIntakeFile struct {
	Schema      string   `json:"schema"`
	ID          string   `json:"id"`
	PID         int      `json:"pid"`
	StartedAt   string   `json:"started_at"`
	RequestedAt string   `json:"requested_at"`
	All         bool     `json:"all"`
	Hives       []string `json:"hives"`
}

// resolveRelayHive maps what the operator typed (a host or a hive URL) onto
// the canonical id of one of the relay's subscriptions.
func resolveRelayHive(snap relayStatusSnapshot, want string) (string, error) {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			return u.Host
		}
		return strings.TrimRight(s, "/")
	}
	target := norm(want)
	var served []string
	for _, sub := range snap.Subscriptions {
		if sub.Hive == "" {
			continue
		}
		served = append(served, sub.Hive)
		if norm(sub.Hive) == target {
			return sub.Hive, nil
		}
	}
	return "", fmt.Errorf("%w: %q (it serves %s)", ErrRelayUnknownHive, want, strings.Join(served, ", "))
}

// IntakeRelayInstance stops (stop true) or resumes taking new tasks on the
// live relay, relay-wide when hives is empty and per hive otherwise, and waits
// until the relay reports it. It reports whether it changed the relay's intake.
func IntakeRelayInstance(ctx context.Context, instance *ProfileStore, stop bool, hives []string) (bool, error) {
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
	current := RelayIntakeV1{}
	if snap.Intake != nil {
		current = RelayIntakeV1{All: snap.Intake.All, Hives: snap.Intake.Hives}
	}
	// A request the relay has not applied yet still would be, so the new one
	// starts from it and replaces it, also when the status needs no change.
	waiting, pending := pendingRelayIntake(instance.dir, snap)
	if pending {
		current = waiting
	}
	next, err := nextRelayIntake(snap, current, stop, hives)
	if err != nil {
		return false, err
	}
	if !pending && next.All == current.All && strings.Join(next.Hives, "\n") == strings.Join(current.Hives, "\n") {
		return false, nil
	}
	now := relayControlNow().UTC().Format(time.RFC3339Nano)
	req := relayIntakeFile{
		Schema: RelayIntakeSchemaV1, ID: now, PID: snap.PID, StartedAt: snap.StartedAt, RequestedAt: now,
		All: next.All, Hives: append([]string{}, next.Hives...),
	}
	if err := writeRelayIntake(filepath.Join(instance.dir, relayIntakeFileName), req); err != nil {
		return false, err
	}
	err = waitRelaySnapshot(ctx, instance, relayIntakeWait, func(s relayStatusSnapshot) (bool, error) {
		return s.Intake != nil && s.Intake.ID != nil && *s.Intake.ID == req.ID, nil
	})
	if errors.Is(err, errRelayWaitTimeout) {
		return true, fmt.Errorf("the relay has not applied the request within %s (a relay older than this hivectl ignores it); "+
			"the request stands and is applied when the relay next reads it", relayIntakeWait)
	}
	return err == nil, err
}

// pendingRelayIntake reads the request in the intake file when it is for this
// run of the relay and the status does not answer it yet.
func pendingRelayIntake(dir string, snap relayStatusSnapshot) (RelayIntakeV1, bool) {
	data, err := os.ReadFile(filepath.Join(dir, relayIntakeFileName))
	if err != nil {
		return RelayIntakeV1{}, false
	}
	var req relayIntakeFile
	if json.Unmarshal(data, &req) != nil || req.ID == "" || req.PID != snap.PID || req.StartedAt != snap.StartedAt {
		return RelayIntakeV1{}, false
	}
	if snap.Intake != nil && snap.Intake.ID != nil && *snap.Intake.ID == req.ID {
		return RelayIntakeV1{}, false
	}
	return RelayIntakeV1{All: req.All, Hives: req.Hives}, true
}

// nextRelayIntake computes the intake state after the verb.
func nextRelayIntake(snap relayStatusSnapshot, current RelayIntakeV1, stop bool, hives []string) (RelayIntakeV1, error) {
	if len(hives) == 0 {
		if stop {
			return RelayIntakeV1{All: true}, nil
		}
		return RelayIntakeV1{}, nil
	}
	set := map[string]bool{}
	for _, h := range current.Hives {
		set[h] = true
	}
	for _, want := range hives {
		id, err := resolveRelayHive(snap, want)
		if err != nil {
			return RelayIntakeV1{}, err
		}
		if stop {
			set[id] = true
		} else {
			if current.All {
				return RelayIntakeV1{}, ErrRelayIntakeAllStopped
			}
			delete(set, id)
		}
	}
	next := RelayIntakeV1{All: current.All}
	for h := range set {
		next.Hives = append(next.Hives, h)
	}
	sort.Strings(next.Hives)
	return next, nil
}

// writeRelayIntake replaces the intake file atomically, owner-only.
func writeRelayIntake(path string, req relayIntakeFile) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), relayIntakeFileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("write relay intake file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write relay intake file: %w", err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write relay intake file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write relay intake file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write relay intake file: %w", err)
	}
	return nil
}
