package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func intakeSnap() relayStatusSnapshot {
	var snap relayStatusSnapshot
	raw := `{"subscriptions":[{"hive":"https://a.example"},{"hive":"https://b.example"}]}`
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		panic(err)
	}
	return snap
}

func TestNextRelayIntake(t *testing.T) {
	snap := intakeSnap()
	got, err := nextRelayIntake(snap, RelayIntakeV1{}, true, []string{"b.example", "https://a.example/"})
	if err != nil || got.All || !reflect.DeepEqual(got.Hives, []string{"https://a.example", "https://b.example"}) {
		t.Fatalf("stop two hives = %+v, %v", got, err)
	}
	got, err = nextRelayIntake(snap, got, false, []string{"a.example"})
	if err != nil || !reflect.DeepEqual(got.Hives, []string{"https://b.example"}) {
		t.Fatalf("resume one hive = %+v, %v", got, err)
	}
	if got, err = nextRelayIntake(snap, got, true, nil); err != nil || !got.All {
		t.Fatalf("stop relay-wide = %+v, %v", got, err)
	}
	if _, err = nextRelayIntake(snap, got, false, []string{"a.example"}); !errors.Is(err, ErrRelayIntakeAllStopped) {
		t.Fatalf("resume one hive of a stopped relay = %v, want ErrRelayIntakeAllStopped", err)
	}
	if got, err = nextRelayIntake(snap, got, false, nil); err != nil || got.All || len(got.Hives) != 0 {
		t.Fatalf("resume all = %+v, %v", got, err)
	}
	if _, err = nextRelayIntake(snap, RelayIntakeV1{}, true, []string{"nope.example"}); !errors.Is(err, ErrRelayUnknownHive) {
		t.Fatalf("unknown hive = %v, want ErrRelayUnknownHive", err)
	}
}

func TestIntakeRelayInstanceWritesRequestAndWaitsForTheRelay(t *testing.T) {
	id := withRelayControlClock(t)
	prev := relayIntakeWait
	relayIntakeWait = 50 * time.Millisecond
	t.Cleanup(func() { relayIntakeWait = prev })
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"hive":"https://a.example"}],`+
		`"intake":{"all":false,"hives":["https://a.example"],"id":"`+id+`"}}`)

	changed, err := IntakeRelayInstance(context.Background(), instance, true, []string{"b.example"})
	if err == nil {
		t.Fatalf("unknown hive must fail, got changed=%t", changed)
	}
	changed, err = IntakeRelayInstance(context.Background(), instance, true, []string{"a.example"})
	if err != nil || changed {
		t.Fatalf("stopping an already stopped hive = %t, %v; want no change", changed, err)
	}
	changed, err = IntakeRelayInstance(context.Background(), instance, false, []string{"a.example"})
	if err != nil || !changed {
		t.Fatalf("resume = %t, %v; want a request the relay applied", changed, err)
	}
	data, rerr := os.ReadFile(filepath.Join(dir, relayIntakeFileName))
	if rerr != nil || !strings.Contains(string(data), `"hives":[]`) || !strings.Contains(string(data), `"pid":4242`) {
		t.Fatalf("intake file = %q, %v", data, rerr)
	}
	status := InstanceRelayStatus(context.Background(), "acme", "", instance)
	if status.Intake == nil || len(status.Intake.Hives) != 1 {
		t.Fatalf("status intake = %+v", status.Intake)
	}
}

func TestIntakeRelayInstanceNeedsAFreshStatus(t *testing.T) {
	withRelayControlClock(t)
	_, instance := liveRelayDir(t, `{"pid":1,"started_at":"2026-12-16T10:00:00Z","subscriptions":[]}`)
	if _, err := IntakeRelayInstance(context.Background(), instance, true, nil); err == nil {
		t.Fatal("a status from another run must be refused")
	}
	if _, err := IntakeRelayInstance(context.Background(), NewProfileStore(t.TempDir()), true, nil); err == nil {
		t.Fatal("no running relay must fail")
	}
}
