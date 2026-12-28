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

// shortenRelayIntakeWait keeps the verb's wait bounded in tests.
func shortenRelayIntakeWait(t *testing.T) {
	t.Helper()
	prev := relayIntakeWait
	relayIntakeWait = 50 * time.Millisecond
	t.Cleanup(func() { relayIntakeWait = prev })
}

// intakeFile reads and decodes the request the verb left beside the status.
func intakeFile(t *testing.T, dir string) relayIntakeFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, relayIntakeFileName))
	if err != nil {
		t.Fatalf("intake file: %v", err)
	}
	var got relayIntakeFile
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, relayIntakeFileName))
	if err != nil {
		t.Fatalf("stat intake file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("intake file mode = %o, want owner-only", info.Mode().Perm())
	}
	return got
}

// intakeEchoStatus is the relay's status once it applied the request the
// pinned clock makes the verb write: same id, the intake state carried.
// allAndHives is the tail of the intake object after "id", e.g.
// `true,"hives":[]`.
func intakeEchoStatus(t *testing.T, dir, requestedAt, allAndHives string) {
	t.Helper()
	writeInstanceFile(t, dir, "relay-status.json",
		`{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"hive":"https://a.example"},{"hive":"https://b.example"}],`+
			`"intake":{"id":"`+requestedAt+`","all":`+allAndHives+`}}`)
}

func TestIntakeRelayInstanceStopsTheWholeRelay(t *testing.T) {
	requestedAt := withRelayControlClock(t)
	shortenRelayIntakeWait(t)
	dir, instance := liveRelayDir(t,
		`{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"hive":"https://a.example"}],`+
			`"intake":{"id":"`+requestedAt+`","all":false,"hives":[]}}`)

	changed, err := IntakeRelayInstance(context.Background(), instance, true, nil)
	if err != nil || !changed {
		t.Fatalf("stop = %t, %v; want a new request", changed, err)
	}
	got := intakeFile(t, dir)
	if got.Schema != RelayIntakeSchemaV1 || got.ID != requestedAt || got.PID != 4242 ||
		got.StartedAt != "2026-12-16T10:00:00Z" || got.RequestedAt != requestedAt || !got.All || len(got.Hives) != 0 {
		t.Fatalf("intake file = %+v, want the whole relay stopped", got)
	}

	intakeEchoStatus(t, dir, requestedAt, `true,"hives":[]`)
	if changed, err = IntakeRelayInstance(context.Background(), instance, true, nil); err != nil || changed {
		t.Fatalf("second stop = %t, %v; want unchanged", changed, err)
	}
	if changed, err = IntakeRelayInstance(context.Background(), instance, false, nil); err != nil || !changed {
		t.Fatalf("resume = %t, %v; want the stop lifted", changed, err)
	}
	if got = intakeFile(t, dir); got.All || len(got.Hives) != 0 {
		t.Fatalf("intake file = %+v, want the relay taking work again", got)
	}
}

func TestIntakeRelayInstanceOutlivesARelayThatCannotApplyIt(t *testing.T) {
	withRelayControlClock(t)
	shortenRelayIntakeWait(t)
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[]}`)

	changed, err := IntakeRelayInstance(context.Background(), instance, true, nil)
	if err == nil || !changed {
		t.Fatalf("stop = %t, %v; want the request written and a timeout reported", changed, err)
	}
	if !strings.Contains(err.Error(), "has not applied the request") {
		t.Fatalf("stop = %v, want the timeout to say the request stands", err)
	}
	if _, err := os.Stat(filepath.Join(dir, relayIntakeFileName)); err != nil {
		t.Fatalf("the request must stand for a relay that reads it later: %v", err)
	}
}

func TestIntakeRelayInstanceLeavesNoRequestBehindARefusal(t *testing.T) {
	withRelayControlClock(t)
	shortenRelayIntakeWait(t)
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	dir := t.TempDir()
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	instance := NewProfileStore(dir)

	if _, err := IntakeRelayInstance(context.Background(), instance, true, nil); !strings.Contains(err.Error(), "has not written its status yet") {
		t.Fatalf("stop without a status = %v", err)
	}
	writeInstanceFile(t, dir, "relay-status.json", `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"hive":"https://a.example"}]}`)
	if _, err := IntakeRelayInstance(context.Background(), instance, true, []string{"nope.example"}); !errors.Is(err, ErrRelayUnknownHive) {
		t.Fatalf("stop for an unserved hive = %v, want ErrRelayUnknownHive", err)
	}
	if _, err := os.Stat(filepath.Join(dir, relayIntakeFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused verb must leave no request standing (stat: %v)", err)
	}
}

func TestInstanceRelayStatusHidesAnEmptyIntakeStop(t *testing.T) {
	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],`+
		`"intake":{"id":"x","all":false,"hives":[]}}`)
	if got := InstanceRelayStatus(context.Background(), "acme", "", instance); got.Intake != nil {
		t.Fatalf("status intake = %+v, want none while nothing is stopped", got.Intake)
	}
}

// pendingIntake leaves a request the live relay has not applied: its status
// still answers an earlier one.
func pendingIntake(t *testing.T, allAndHives string) (string, *ProfileStore) {
	t.Helper()
	withRelayControlClock(t)
	shortenRelayIntakeWait(t)
	dir, instance := liveRelayDir(t,
		`{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"hive":"https://a.example"},{"hive":"https://b.example"}],`+
			`"intake":{"id":"earlier","all":false,"hives":[]}}`)
	writeInstanceFile(t, dir, relayIntakeFileName,
		`{"schema":"`+RelayIntakeSchemaV1+`","id":"pending","pid":4242,"started_at":"2026-12-16T10:00:00Z",`+
			`"requested_at":"pending","all":`+allAndHives+`}`)
	return dir, instance
}

func TestIntakeRelayInstanceResumeWithdrawsAStopTheRelayHasNotApplied(t *testing.T) {
	dir, instance := pendingIntake(t, `true,"hives":[]`)

	changed, err := IntakeRelayInstance(context.Background(), instance, false, nil)
	if !changed {
		t.Fatalf("resume = %t, %v; want a request that withdraws the pending stop", changed, err)
	}
	if got := intakeFile(t, dir); got.All || len(got.Hives) != 0 || got.ID == "pending" {
		t.Fatalf("intake file = %+v, want the relay taking work", got)
	}
}

func TestIntakeRelayInstanceAddsToAStopTheRelayHasNotApplied(t *testing.T) {
	dir, instance := pendingIntake(t, `false,"hives":["https://a.example"]`)

	if changed, err := IntakeRelayInstance(context.Background(), instance, true, []string{"b.example"}); !changed {
		t.Fatalf("stop = %t, %v; want a new request", changed, err)
	}
	if got := intakeFile(t, dir); !reflect.DeepEqual(got.Hives, []string{"https://a.example", "https://b.example"}) {
		t.Fatalf("stopped hives = %v, want both", got.Hives)
	}
}
