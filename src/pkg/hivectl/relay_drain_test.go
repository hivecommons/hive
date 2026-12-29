package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const liveStatus = `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"connected"}],"current_task":null,"idle_reason":null}`

func TestDrainRelayInstanceWritesARequestForThisRun(t *testing.T) {
	dir := t.TempDir()
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	writeInstanceFile(t, dir, "relay-status.json", liveStatus)
	instance := NewProfileStore(dir)

	changed, err := DrainRelayInstance(context.Background(), instance)
	if err != nil || !changed {
		t.Fatalf("drain = %t, %v; want a new request", changed, err)
	}
	path := filepath.Join(dir, "relay-control.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("control file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("control file mode = %v, want 0600", info.Mode().Perm())
	}
	var got map[string]any
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["schema"] != RelayControlSchemaV1 || got["directive"] != "drain" || got["pid"] != float64(4242) || got["started_at"] != "2026-12-16T10:00:00Z" {
		t.Fatalf("control = %v", got)
	}

	// Draining again is a no-op that succeeds.
	if changed, err := DrainRelayInstance(context.Background(), instance); err != nil || changed {
		t.Fatalf("second drain = %t, %v; want unchanged", changed, err)
	}

	if changed, err := ResumeRelayInstance(context.Background(), instance); err != nil || !changed {
		t.Fatalf("resume = %t, %v; want the request withdrawn", changed, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control file still present: %v", err)
	}
	if changed, err := ResumeRelayInstance(context.Background(), instance); err != nil || changed {
		t.Fatalf("second resume = %t, %v; want unchanged", changed, err)
	}
}

func TestDrainRelayInstanceNeedsALiveRelayWithCurrentStatus(t *testing.T) {
	dir := t.TempDir()
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	if _, err := DrainRelayInstance(context.Background(), NewProfileStore(dir)); !errors.Is(err, ErrRelayNotRunning) {
		t.Fatalf("drain with no relay = %v, want ErrRelayNotRunning", err)
	}
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	writeInstanceFile(t, dir, "relay-status.json", `{"pid":9999,"started_at":"2026-12-15T10:00:00Z"}`)
	if _, err := DrainRelayInstance(context.Background(), NewProfileStore(dir)); err == nil {
		t.Fatal("drain trusted a status file from an earlier run")
	}
	if _, err := os.Stat(filepath.Join(dir, "relay-control.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused drain wrote a control file: %v", err)
	}
}

func TestDrainRelayInstanceForCountRecordsWhoAsked(t *testing.T) {
	dir := t.TempDir()
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	writeInstanceFile(t, dir, "relay-status.json", liveStatus)
	instance := NewProfileStore(dir)
	path := filepath.Join(dir, "relay-control.json")
	requestedBy := func() string {
		control, err := readRelayControl(path)
		if err != nil {
			t.Fatalf("read control file: %v", err)
		}
		return control.RequestedBy
	}

	// The count's drain names the count as the asker, and a repeated one
	// leaves the request alone.
	if changed, err := DrainRelayInstanceForCount(context.Background(), instance); err != nil || !changed {
		t.Fatalf("count drain = %t, %v; want a new request", changed, err)
	}
	if got := requestedBy(); got != RelayDrainByStartCount {
		t.Fatalf("requested_by = %q, want %q", got, RelayDrainByStartCount)
	}
	if changed, err := DrainRelayInstanceForCount(context.Background(), instance); err != nil || changed {
		t.Fatalf("second count drain = %t, %v; want unchanged", changed, err)
	}
	if got := requestedBy(); got != RelayDrainByStartCount {
		t.Fatalf("requested_by = %q, want the count to keep the request", got)
	}

	// A person's drain takes the request over, so the drain is never left
	// credited to a count a person meant to keep.
	if changed, err := DrainRelayInstance(context.Background(), instance); err != nil || !changed {
		t.Fatalf("person drain over a count drain = %t, %v; want a new request", changed, err)
	}
	if got := requestedBy(); got != "" {
		t.Fatalf("requested_by = %q, want the person to hold the request", got)
	}

	// The count never takes a person's request over.
	if changed, err := DrainRelayInstanceForCount(context.Background(), instance); err != nil || changed {
		t.Fatalf("count drain over a person drain = %t, %v; want unchanged", changed, err)
	}
	if got := requestedBy(); got != "" {
		t.Fatalf("requested_by = %q, want the person to keep the request", got)
	}
}

func TestInstanceRelayStatusNamesWhoAskedForTheDrain(t *testing.T) {
	dir := t.TempDir()
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	writeInstanceFile(t, dir, "relay-status.json", `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],"current_task":null,"drain":true}`)
	writeInstanceFile(t, dir, "relay-control.json", `{"schema":"`+RelayControlSchemaV1+`","directive":"drain","pid":4242,"started_at":"2026-12-16T10:00:00Z","requested_at":"2026-12-16T10:01:00Z","requested_by":"`+RelayDrainByStartCount+`"}`)
	if got := InstanceRelayStatus(context.Background(), "acme", "", NewProfileStore(dir)); got.DrainRequestedBy != RelayDrainByStartCount {
		t.Fatalf("drain_requested_by = %q, want the count", got.DrainRequestedBy)
	}

	// A request without an asker, the launcher's among them, is reported too.
	writeInstanceFile(t, dir, "relay-control.json", `{"schema":"`+RelayControlSchemaV1+`","directive":"drain","pid":4242,"started_at":"2026-12-16T10:00:00Z","requested_at":"2026-12-16T10:01:00Z","requested_by":"launcher-auto-update"}`)
	if got := InstanceRelayStatus(context.Background(), "acme", "", NewProfileStore(dir)); got.DrainRequestedBy != "launcher-auto-update" {
		t.Fatalf("drain_requested_by = %q, want the launcher", got.DrainRequestedBy)
	}
	writeInstanceFile(t, dir, "relay-control.json", `{"schema":"`+RelayControlSchemaV1+`","directive":"drain","pid":4242,"started_at":"2026-12-16T10:00:00Z","requested_at":"2026-12-16T10:01:00Z"}`)
	if got := InstanceRelayStatus(context.Background(), "acme", "", NewProfileStore(dir)); got.DrainRequestedBy != "" {
		t.Fatalf("drain_requested_by = %q, want a person's unnamed request", got.DrainRequestedBy)
	}
}

func TestInstanceRelayStatusReportsDrain(t *testing.T) {
	for _, tt := range []struct {
		name, status, state, reason string
	}{
		{
			name:   "a drained relay with a task is draining",
			status: `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],"current_task":{"task_id":"ct-1","started_at":"x","draining":false},"idle_reason":null,"drain":true}`,
			state:  RelayStateDraining, reason: "drain_requested",
		},
		{
			name:   "a drained relay without a task is idle",
			status: `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"connected"}],"current_task":null,"idle_reason":null,"drain":true}`,
			state:  RelayStateIdle, reason: "drained",
		},
		{
			name:   "a drained relay still running a review round is draining",
			status: `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"connected"}],"current_task":null,"tasks":[{"id":"pr-review-1","role":"review_round","state":"running"}],"idle_reason":null,"drain":true}`,
			state:  RelayStateDraining, reason: "drain_requested",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
			writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
			writeInstanceFile(t, dir, "relay-status.json", tt.status)
			got := InstanceRelayStatus(context.Background(), "acme", "", NewProfileStore(dir))
			if got.State != tt.state || got.Reason != tt.reason {
				t.Fatalf("state = %q (%q), want %q (%q)", got.State, got.Reason, tt.state, tt.reason)
			}
		})
	}
}
