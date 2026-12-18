package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPermitRelayInstanceWritesAPermitAndWaitsForTheRelay(t *testing.T) {
	id := withRelayControlClock(t)
	prev := relayPermitWait
	relayPermitWait = 50 * time.Millisecond
	t.Cleanup(func() { relayPermitWait = prev })
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],`+
		`"batch":{"max_new_tasks":2,"effective_max_new_tasks":3,"new_tasks":2,"permits":1,"permit_id":"`+id+`","fix_only":false}}`)

	changed, err := PermitRelayInstance(context.Background(), instance)
	if err != nil || !changed {
		t.Fatalf("permit = %t, %v; want a new permit taken", changed, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "relay-permit.json"))
	if err != nil {
		t.Fatalf("permit file: %v", err)
	}
	var got relayPermitFile
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != RelayPermitSchemaV1 || got.ID != id || got.PID != 4242 || got.StartedAt != "2026-12-16T10:00:00Z" {
		t.Fatalf("permit = %+v", got)
	}
	status := InstanceRelayStatus(context.Background(), "acme", "", instance)
	if status.Batch == nil || status.Batch.EffectiveMaxNewTasks != 3 || status.Batch.Permits != 1 || status.Batch.FixOnly {
		t.Fatalf("batch = %+v", status.Batch)
	}
}

func TestPermitRelayInstanceRefusesARelayWithoutACap(t *testing.T) {
	withRelayControlClock(t)
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[]}`)
	if _, err := PermitRelayInstance(context.Background(), instance); !errors.Is(err, ErrRelayNoBatchCap) {
		t.Fatalf("err = %v, want ErrRelayNoBatchCap", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "relay-permit.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a permit was written for a relay with no cap (stat: %v)", err)
	}
}

func TestPermitRelayInstanceTimesOutOnARelayThatDoesNotTakeIt(t *testing.T) {
	withRelayControlClock(t)
	prev := relayPermitWait
	relayPermitWait = 50 * time.Millisecond
	t.Cleanup(func() { relayPermitWait = prev })
	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],`+
		`"batch":{"max_new_tasks":1,"effective_max_new_tasks":1,"new_tasks":1,"permits":0,"permit_id":null,"fix_only":true}}`)
	if _, err := PermitRelayInstance(context.Background(), instance); err == nil {
		t.Fatal("permit succeeded against a relay that never took it")
	}
}
