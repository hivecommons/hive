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

// withRelayControlClock pins requested_at and shortens the waits.
func withRelayControlClock(t *testing.T) string {
	t.Helper()
	at := time.Date(2026, 12, 17, 10, 0, 0, 123, time.UTC)
	prevNow, prevPause, prevHandBack, prevPoll := relayControlNow, relayPauseWait, relayHandBackWait, relayActionPoll
	relayControlNow = func() time.Time { return at }
	relayPauseWait, relayHandBackWait, relayActionPoll = 50*time.Millisecond, 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		relayControlNow, relayPauseWait, relayHandBackWait, relayActionPoll = prevNow, prevPause, prevHandBack, prevPoll
	})
	return at.Format(time.RFC3339Nano)
}

func liveRelayDir(t *testing.T, status string) (string, *ProfileStore) {
	t.Helper()
	dir := t.TempDir()
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	writeInstanceFile(t, dir, "relay-status.json", status)
	return dir, NewProfileStore(dir)
}

func controlDirective(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "relay-control.json"))
	if err != nil {
		t.Fatalf("control file: %v", err)
	}
	var got relayControlFile
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got.Directive
}

const pausedStatus = `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],"drain":true,"control":"pause",` +
	`"current_task":{"task_id":"ct-1","repository":"github/github.com/acme/app","issue":42,"started_at":"2026-12-17T09:00:00Z",` +
	`"paused_at":"2026-12-17T10:00:01Z","hold_deadline":"2026-12-17T11:00:01Z"}}`

func TestPauseRelayInstanceWaitsForTheFrozenAgent(t *testing.T) {
	withRelayControlClock(t)
	dir, instance := liveRelayDir(t, pausedStatus)

	changed, err := PauseRelayInstance(context.Background(), instance)
	if err != nil || !changed {
		t.Fatalf("pause = %t, %v; want a new request", changed, err)
	}
	if got := controlDirective(t, dir); got != "pause" {
		t.Fatalf("directive = %q, want pause", got)
	}
	if changed, err := PauseRelayInstance(context.Background(), instance); err != nil || changed {
		t.Fatalf("second pause = %t, %v; want unchanged", changed, err)
	}
	if changed, err := ResumeRelayInstance(context.Background(), instance); err != nil || !changed {
		t.Fatalf("resume = %t, %v; want the pause withdrawn", changed, err)
	}

	got := InstanceRelayStatus(context.Background(), "acme", "", instance)
	if got.State != RelayStatePaused || got.Reason != "pause_requested" || got.Task == nil ||
		got.Task.PausedAt != "2026-12-17T10:00:01Z" || got.Task.HoldDeadline != "2026-12-17T11:00:01Z" {
		t.Fatalf("status = %+v (task %+v), want paused with its hold", got, got.Task)
	}
}

// noControlRequest fails unless the relay's control request was withdrawn.
func noControlRequest(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "relay-control.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("relay-control.json still stands after a failed verb (stat: %v); the relay would keep withholding work", err)
	}
}

func TestPauseRelayInstanceReportsAnAgentItCouldNotFreeze(t *testing.T) {
	withRelayControlClock(t)
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","control":"pause","pause_error":"agent_not_found",`+
		`"current_task":{"task_id":"ct-1","started_at":"x","paused_at":null}}`)
	if _, err := PauseRelayInstance(context.Background(), instance); !errors.Is(err, ErrRelayPauseFailed) {
		t.Fatalf("pause = %v, want ErrRelayPauseFailed", err)
	}
	noControlRequest(t, dir)
	if got := InstanceRelayStatus(context.Background(), "acme", "", instance); got.State != RelayStateWorking || got.Reason != "pause_agent_not_found" {
		t.Fatalf("status = %q (%q), want working (pause_agent_not_found)", got.State, got.Reason)
	}
}

func TestPauseRelayInstanceRefusedByAHiveWithoutTaskPause(t *testing.T) {
	withRelayControlClock(t)
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","control":"pause","pause_error":"unsupported",`+
		`"current_task":{"task_id":"ct-1","started_at":"x","paused_at":null}}`)
	if _, err := PauseRelayInstance(context.Background(), instance); !errors.Is(err, ErrRelayPauseUnsupported) {
		t.Fatalf("pause = %v, want ErrRelayPauseUnsupported", err)
	}
	noControlRequest(t, dir)
	if got := InstanceRelayStatus(context.Background(), "acme", "", instance); got.State != RelayStateWorking || got.Reason != "pause_unsupported" {
		t.Fatalf("status = %q (%q), want working (pause_unsupported)", got.State, got.Reason)
	}
}

func TestFailedVerbLeavesANewerRequestStanding(t *testing.T) {
	withRelayControlClock(t)
	dir, instance := liveRelayDir(t, liveStatus)
	newer := relayControlFile{Schema: RelayControlSchemaV1, Directive: relayDirectivePause, PID: 4242,
		StartedAt: "2026-12-16T10:00:00Z", RequestedAt: "2026-12-17T11:00:00Z"}
	if err := writeRelayControl(filepath.Join(dir, relayControlFileName), newer); err != nil {
		t.Fatal(err)
	}
	withdrawRelayControl(instance, relayDirectivePause, "2026-12-17T10:00:00Z")
	if got := controlDirective(t, dir); got != "pause" {
		t.Fatalf("directive = %q; a request another hivectl wrote since must stand", got)
	}
	withdrawRelayControl(instance, relayDirectivePause, newer.RequestedAt)
	noControlRequest(t, dir)
}

func TestPauseRelayInstanceTimesOutOnARelayThatCannotPause(t *testing.T) {
	withRelayControlClock(t)
	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","current_task":{"task_id":"ct-1","started_at":"x"},"drain":true}`)
	if _, err := PauseRelayInstance(context.Background(), instance); err == nil {
		t.Fatal("pause succeeded against a relay that never confirmed it")
	}
}

func TestHandBackRelayInstanceWaitsForTheHub(t *testing.T) {
	requestedAt := withRelayControlClock(t)
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","drain":true,"control":"hand_back",`+
		`"current_task":null,"hand_back":{"requested_at":"`+requestedAt+`","task_id":"ct-1","state":"released","released_at":"2026-12-17T10:00:02Z"}}`)

	changed, err := HandBackRelayInstance(context.Background(), instance)
	if err != nil || !changed {
		t.Fatalf("hand-back = %t, %v; want a new request", changed, err)
	}
	if got := controlDirective(t, dir); got != "hand_back" {
		t.Fatalf("directive = %q, want hand_back", got)
	}
	got := InstanceRelayStatus(context.Background(), "acme", "", instance)
	if got.State != RelayStateIdle || got.Reason != "handed_back" || got.HandBack == nil ||
		got.HandBack.State != "released" || got.HandBack.TaskID != "ct-1" {
		t.Fatalf("status = %+v (hand_back %+v), want idle, handed back", got, got.HandBack)
	}
}

func TestHandBackRelayInstanceWithoutHubSupportKeepsTheTask(t *testing.T) {
	requestedAt := withRelayControlClock(t)
	dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","drain":true,"control":"hand_back",`+
		`"current_task":{"task_id":"ct-1","started_at":"x"},"hand_back":{"requested_at":"`+requestedAt+`","task_id":"ct-1","state":"unsupported"}}`)
	if _, err := HandBackRelayInstance(context.Background(), instance); !errors.Is(err, ErrRelayHandBackUnsupported) {
		t.Fatalf("hand-back = %v, want ErrRelayHandBackUnsupported", err)
	}
	noControlRequest(t, dir)
	if got := InstanceRelayStatus(context.Background(), "acme", "", instance); got.State != RelayStateWorking || got.Reason != "hand_back_unsupported" {
		t.Fatalf("status = %q (%q), want working (hand_back_unsupported)", got.State, got.Reason)
	}
}

func TestHandBackRelayInstanceReportsAnUnansweredReleaseWithoutFailing(t *testing.T) {
	withRelayControlClock(t)
	_, instance := liveRelayDir(t, liveStatus)
	if changed, err := HandBackRelayInstance(context.Background(), instance); err != nil || !changed {
		t.Fatalf("hand-back = %t, %v; want the request written and no error", changed, err)
	}
}

func TestPauseAndHandBackNeedALiveRelay(t *testing.T) {
	withRelayControlClock(t)
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	instance := NewProfileStore(t.TempDir())
	if _, err := PauseRelayInstance(context.Background(), instance); !errors.Is(err, ErrRelayNotRunning) {
		t.Fatalf("pause with no relay = %v, want ErrRelayNotRunning", err)
	}
	if _, err := HandBackRelayInstance(context.Background(), instance); !errors.Is(err, ErrRelayNotRunning) {
		t.Fatalf("hand-back with no relay = %v, want ErrRelayNotRunning", err)
	}
}

func TestInstanceRelayStatusReportsAPausedRelayWithoutATask(t *testing.T) {
	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","current_task":null,"drain":true,"control":"pause"}`)
	if got := InstanceRelayStatus(context.Background(), "acme", "", instance); got.State != RelayStatePaused || got.Task != nil {
		t.Fatalf("status = %+v, want paused with no task", got)
	}
}

func TestRelayStatusAdvertisesEachHivesPauseHold(t *testing.T) {
	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[`+
		`{"hive":"a.example","readiness":"ready","pause_max_hold_s":14400},`+
		`{"hive":"b.example","readiness":"ready","pause_max_hold_s":0},`+
		`{"hive":"old.example","readiness":"ready"}]}`)
	got := InstanceRelayStatus(context.Background(), "acme", "", instance)
	want := []RelayHiveV1{{Hive: "a.example", PauseMaxHoldS: 14400}, {Hive: "b.example", PauseMaxHoldS: 0}}
	if len(got.Hives) != len(want) || got.Hives[0] != want[0] || got.Hives[1] != want[1] {
		t.Fatalf("hives = %+v, want %+v (a relay that does not report the field is left out, not shown as 0)", got.Hives, want)
	}
}

func TestRelayStatusListsEveryHeldTask(t *testing.T) {
	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","tasks":[`+
		`{"task_id":"t1","role":"primary","hive":"https://a.example","repository":"github/github.com/o/r","issue":7,"started_at":"2026-12-16T10:00:00Z","state":"paused","paused_at":"2026-12-16T10:05:00Z","hold_deadline":null},`+
		`{"task_id":"t2","role":"parallel_fix","hive":null,"repository":null,"issue":null,"started_at":"2026-12-16T10:01:00Z","state":"running","paused_at":null,"hold_deadline":null}]}`)
	got := InstanceRelayStatus(context.Background(), "acme", "", instance)
	if len(got.Tasks) != 2 || got.Tasks[0].ID != "t1" || got.Tasks[0].State != "paused" || got.Tasks[0].PausedAt == "" ||
		got.Tasks[0].Hive != "https://a.example" || got.Tasks[0].Repo == "" || got.Tasks[0].Number == nil ||
		got.Tasks[1].Role != "parallel_fix" || got.Tasks[1].State != "running" {
		t.Fatalf("tasks = %+v", got.Tasks)
	}
	_, old := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z"}`)
	if got := InstanceRelayStatus(context.Background(), "acme", "", old); got.Tasks != nil {
		t.Fatalf("a relay that does not report tasks must show none, got %+v", got.Tasks)
	}
}
