package hivectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestControlRelayTaskWritesRequestAndReportsTheOutcome(t *testing.T) {
	id := withRelayControlClock(t)
	prev := relayTaskControlWait
	relayTaskControlWait = 50 * time.Millisecond
	t.Cleanup(func() { relayTaskControlWait = prev })

	cases := []struct {
		state string
		want  error
	}{
		{"applied", nil},
		{"sent", nil},
		{"task_not_found", ErrRelayTaskNotFound},
		{"unsupported", ErrRelayTaskUnsupported},
		{"relay_pause_holds", ErrRelayTaskPauseHeld},
	}
	for _, tc := range cases {
		dir, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z",`+
			`"task_control":{"id":"`+id+`","task_id":"t-1","action":"pause","state":"`+tc.state+`"}}`)
		changed, err := ControlRelayTask(context.Background(), instance, "t-1", RelayTaskPause)
		if !errors.Is(err, tc.want) || changed != (tc.want == nil) {
			t.Fatalf("state %s: changed=%t err=%v, want %v", tc.state, changed, err, tc.want)
		}
		data, rerr := os.ReadFile(filepath.Join(dir, relayTaskControlFileName))
		if rerr != nil || !strings.Contains(string(data), `"task_id":"t-1"`) || !strings.Contains(string(data), `"action":"pause"`) {
			t.Fatalf("task control file = %q, %v", data, rerr)
		}
	}

	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","task_control":{"id":"`+id+`","state":"agent_not_found"}}`)
	if _, err := ControlRelayTask(context.Background(), instance, "t-1", RelayTaskPause); err == nil {
		t.Fatal("a relay that cannot find the agent must fail the verb")
	}
}

func TestControlRelayTaskTimesOutOnAnOldRelayAndNeedsATask(t *testing.T) {
	withRelayControlClock(t)
	prev := relayTaskControlWait
	relayTaskControlWait = 50 * time.Millisecond
	t.Cleanup(func() { relayTaskControlWait = prev })

	_, instance := liveRelayDir(t, `{"pid":4242,"started_at":"2026-12-16T10:00:00Z"}`)
	changed, err := ControlRelayTask(context.Background(), instance, "t-1", RelayTaskHandBack)
	if err == nil || !changed {
		t.Fatalf("an unanswered request = %t, %v; want changed with a timeout error", changed, err)
	}
	if _, err := ControlRelayTask(context.Background(), instance, "", RelayTaskPause); err == nil {
		t.Fatal("an empty task id must fail")
	}
	if _, err := ControlRelayTask(context.Background(), NewProfileStore(t.TempDir()), "t-1", RelayTaskPause); err == nil {
		t.Fatal("a relay with no status must fail")
	}
}
