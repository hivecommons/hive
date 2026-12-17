package hivectl

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeRelayProcess stands in for the OS: one process that is alive until a
// signal it honours ends it.
type fakeRelayProcess struct {
	alive       bool
	ignoresTerm bool
	signals     []syscall.Signal
	commands    [][]string
	args        string
	inspectOut  string
}

func withFakeRelayProcess(t *testing.T, p *fakeRelayProcess) {
	t.Helper()
	prevSignal, prevRun, prevArgs := signalRelayPID, runRelayCommand, relayProcessArgs
	prevGrace, prevPoll := relayStopGrace, relayStopPoll
	signalRelayPID = func(_ int, sig syscall.Signal) error {
		p.signals = append(p.signals, sig)
		if !p.alive {
			return syscall.ESRCH
		}
		switch sig {
		case syscall.SIGTERM:
			if !p.ignoresTerm {
				p.alive = false
			}
		case syscall.SIGKILL:
			p.alive = false
		}
		return nil
	}
	runRelayCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		p.commands = append(p.commands, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "inspect" {
			return []byte(p.inspectOut), nil
		}
		return nil, nil
	}
	relayProcessArgs = func(context.Context, int) (string, error) { return p.args, nil }
	relayStopGrace, relayStopPoll = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		signalRelayPID, runRelayCommand, relayProcessArgs = prevSignal, prevRun, prevArgs
		relayStopGrace, relayStopPoll = prevGrace, prevPoll
	})
}

func writeInstanceFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

const nativeRecord = `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","agent_session":"hive-acme"}`

func TestInstanceRelayStatusStates(t *testing.T) {
	tests := []struct {
		name       string
		record     string
		status     string
		inspect    string
		wantState  string
		wantReason string
		wantLogin  string
		wantTask   *RelayTaskV1
		wantIso    *RelayIsolationV1
	}{
		{name: "no PID record is stopped", wantState: RelayStateStopped},
		{
			name:      "a held task is working",
			record:    nativeRecord,
			status:    `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"connected"}],"current_task":{"repository":"github/github.com/owner/repo","task_id":"ct-1","issue":123,"started_at":"2026-12-16T10:05:00Z","draining":false},"idle_reason":null,"future_field":{"x":1}}`,
			wantState: RelayStateWorking,
			wantTask:  &RelayTaskV1{ID: "ct-1", Repo: "owner/repo", StartedAt: "2026-12-16T10:05:00Z"},
			wantIso:   &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:      "a task the scope no longer covers is draining",
			record:    nativeRecord,
			status:    `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],"current_task":{"repository":null,"task_id":null,"issue":null,"started_at":"2026-12-16T10:05:00Z","draining":true},"idle_reason":null}`,
			wantState: RelayStateDraining,
			wantTask:  &RelayTaskV1{StartedAt: "2026-12-16T10:05:00Z"},
			wantIso:   &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:       "the quota guard holding is held",
			record:     nativeRecord,
			status:     `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"quota-held"}],"current_task":null,"idle_reason":null}`,
			wantState:  RelayStateHeld,
			wantReason: "quota_held",
			wantIso:    &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:       "an expired login names which sign-in to renew",
			record:     nativeRecord,
			status:     `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"connected"}],"current_task":null,"idle_reason":null,"login_hold":{"reason":"login_expired","login":"ai_tool","backend":"claude"}}`,
			wantState:  RelayStateHeld,
			wantReason: "login_expired",
			wantLogin:  "ai_tool",
			wantIso:    &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:       "an expired GitHub token names github",
			record:     nativeRecord,
			status:     `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"connected"}],"current_task":null,"idle_reason":null,"login_hold":{"reason":"login_expired","login":"github","backend":"claude"}}`,
			wantState:  RelayStateHeld,
			wantReason: "login_expired",
			wantLogin:  "github",
			wantIso:    &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:       "no quota reading holds as unmeasurable",
			record:     nativeRecord,
			status:     `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"quota-held"}],"current_task":null,"idle_reason":null,"quota_hold_reason":"quota_unmeasurable"}`,
			wantState:  RelayStateHeld,
			wantReason: "quota_unmeasurable",
			wantIso:    &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:       "an idle relay names why",
			record:     nativeRecord,
			status:     `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"hive-moved"}],"current_task":null,"idle_reason":"no-repositories-selected"}`,
			wantState:  RelayStateIdle,
			wantReason: "no_repositories_selected",
			wantIso:    &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:       "a status file from an earlier run is not trusted",
			record:     nativeRecord,
			status:     `{"pid":9999,"started_at":"2026-12-15T10:00:00Z","subscriptions":[],"current_task":{"task_id":"old"},"idle_reason":null}`,
			wantState:  RelayStateError,
			wantReason: "status_stale",
			wantIso:    &RelayIsolationV1{Runtime: "native"},
		},
		{
			name:       "a running container that has not written status yet",
			record:     `{"pid":7,"container_runtime":"podman","container_name":"hive-contributor-acme","mode":"krun"}`,
			inspect:    "true",
			wantState:  RelayStateError,
			wantReason: "status_unavailable",
			wantIso:    &RelayIsolationV1{Runtime: "podman", Mode: "krun"},
		},
		{
			name:      "a container that is no longer running is stopped",
			record:    `{"pid":7,"container_runtime":"docker","container_name":"hive-contributor-acme"}`,
			inspect:   "false",
			wantState: RelayStateStopped,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			withFakeRelayProcess(t, &fakeRelayProcess{alive: true, inspectOut: tt.inspect})
			if tt.record != "" {
				writeInstanceFile(t, dir, "contributor-relay.pid", tt.record)
			}
			if tt.status != "" {
				writeInstanceFile(t, dir, "relay-status.json", tt.status)
			}
			got := InstanceRelayStatus(context.Background(), "acme", "wss://acme.example/contribute", NewProfileStore(dir))
			if got.Schema != RelayStatusSchemaV1 || got.Name != "acme" || got.Hive != "https://acme.example" {
				t.Fatalf("identity = %+v", got)
			}
			if got.State != tt.wantState || got.Reason != tt.wantReason {
				t.Fatalf("state = %q (%q), want %q (%q)", got.State, got.Reason, tt.wantState, tt.wantReason)
			}
			if got.Login != tt.wantLogin {
				t.Errorf("login = %q, want %q", got.Login, tt.wantLogin)
			}
			if (got.Isolation == nil) != (tt.wantIso == nil) || (got.Isolation != nil && *got.Isolation != *tt.wantIso) {
				t.Errorf("isolation = %+v, want %+v", got.Isolation, tt.wantIso)
			}
			if (got.Task == nil) != (tt.wantTask == nil) {
				t.Fatalf("task = %+v, want %+v", got.Task, tt.wantTask)
			}
			if got.Task != nil {
				if got.Task.ID != tt.wantTask.ID || got.Task.Repo != tt.wantTask.Repo || got.Task.StartedAt != tt.wantTask.StartedAt {
					t.Errorf("task = %+v, want %+v", got.Task, tt.wantTask)
				}
			}
		})
	}
}

func TestInstanceRelayStatusCarriesTheIssueNumber(t *testing.T) {
	dir := t.TempDir()
	withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	writeInstanceFile(t, dir, "relay-status.json", `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[],"current_task":{"repository":"github/github.com/o/r","task_id":"ct-2","issue":77,"started_at":"x"},"idle_reason":null}`)
	got := InstanceRelayStatus(context.Background(), "acme", "", NewProfileStore(dir))
	if got.Task == nil || got.Task.Number == nil || *got.Task.Number != 77 {
		t.Fatalf("task = %+v", got.Task)
	}
	if got.Hive != "" {
		t.Errorf("hive = %q with no saved hub", got.Hive)
	}
}

func TestStopRelayInstanceNative(t *testing.T) {
	dir := t.TempDir()
	p := &fakeRelayProcess{alive: true, args: "node /app/bin/contributor-relay.js"}
	withFakeRelayProcess(t, p)
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)

	n, err := StopRelayInstance(context.Background(), NewProfileStore(dir))
	if err != nil || n != 1 {
		t.Fatalf("stop = %d, %v", n, err)
	}
	if p.alive {
		t.Fatal("the relay is still running")
	}
	if !slices.Contains(p.signals, syscall.SIGTERM) || slices.Contains(p.signals, syscall.SIGKILL) {
		t.Errorf("signals = %v, want SIGTERM and no SIGKILL", p.signals)
	}
	if !slices.ContainsFunc(p.commands, func(c []string) bool { return strings.Join(c, " ") == "tmux kill-session -t =hive-acme" }) {
		t.Errorf("the agent's tmux session was not ended: %v", p.commands)
	}
	if _, err := os.Stat(filepath.Join(dir, "contributor-relay.pid")); !os.IsNotExist(err) {
		t.Errorf("PID record left behind: %v", err)
	}
	// Idempotent: stopping a stopped relay succeeds and stops nothing.
	if n, err := StopRelayInstance(context.Background(), NewProfileStore(dir)); err != nil || n != 0 {
		t.Fatalf("second stop = %d, %v", n, err)
	}
}

func TestStopRelayInstanceKillsARelayThatIgnoresSIGTERM(t *testing.T) {
	dir := t.TempDir()
	p := &fakeRelayProcess{alive: true, ignoresTerm: true, args: "node contributor-relay.js"}
	withFakeRelayProcess(t, p)
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)

	if n, err := StopRelayInstance(context.Background(), NewProfileStore(dir)); err != nil || n != 1 {
		t.Fatalf("stop = %d, %v", n, err)
	}
	if !slices.Contains(p.signals, syscall.SIGKILL) || p.alive {
		t.Fatalf("signals = %v, alive = %v; want SIGKILL after the grace period", p.signals, p.alive)
	}
}

// A recorded PID the OS has since given to another program is never signaled.
func TestStopRelayInstanceLeavesARecycledPIDAlone(t *testing.T) {
	dir := t.TempDir()
	p := &fakeRelayProcess{alive: true, args: "/usr/bin/vim notes.txt"}
	withFakeRelayProcess(t, p)
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)

	if n, err := StopRelayInstance(context.Background(), NewProfileStore(dir)); err != nil || n != 0 {
		t.Fatalf("stop = %d, %v", n, err)
	}
	if slices.Contains(p.signals, syscall.SIGTERM) || slices.Contains(p.signals, syscall.SIGKILL) {
		t.Fatalf("an unrelated process was signaled: %v", p.signals)
	}
}

func TestStopRelayInstanceContainer(t *testing.T) {
	dir := t.TempDir()
	p := &fakeRelayProcess{alive: true, inspectOut: "true"}
	withFakeRelayProcess(t, p)
	writeInstanceFile(t, dir, "contributor-relay.acme.pid", `{"pid":7,"container_runtime":"podman","container_name":"hive-contributor-acme"}`)

	if n, err := StopRelayInstance(context.Background(), NewProfileStore(dir)); err != nil || n != 1 {
		t.Fatalf("stop = %d, %v", n, err)
	}
	if !slices.ContainsFunc(p.commands, func(c []string) bool { return strings.Join(c, " ") == "podman stop hive-contributor-acme" }) {
		t.Fatalf("the container was not stopped with its runtime: %v", p.commands)
	}
	if slices.Contains(p.signals, syscall.SIGTERM) {
		t.Errorf("a container PID was signaled on the host: %v", p.signals)
	}
}
