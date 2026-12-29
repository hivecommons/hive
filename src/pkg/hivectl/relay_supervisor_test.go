package hivectl

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

const startedStatus = `{"pid":4242,"started_at":"2026-12-16T10:00:00Z","subscriptions":[{"readiness":"connected"}],"current_task":null,"idle_reason":null}`

// withSupervisorSeams fakes the OS for the supervisor: alive reports which
// PIDs are running, and every process reads as a relay supervisor.
func withSupervisorSeams(t *testing.T, alive func(pid int, sig syscall.Signal) error) {
	t.Helper()
	prevSignal, prevArgs, prevSpawn := signalRelayPID, relayProcessArgs, spawnRelaySupervisor
	prevPoll, prevGrace, prevStopPoll := relayStartPoll, relaySupervisorGrace, relayStopPoll
	signalRelayPID = alive
	relayProcessArgs = func(context.Context, int) (string, error) { return "/usr/bin/hivectl relay supervise acme", nil }
	relayStartPoll, relaySupervisorGrace, relayStopPoll = time.Millisecond, 5*time.Second, 5*time.Millisecond
	t.Cleanup(func() {
		signalRelayPID, relayProcessArgs, spawnRelaySupervisor = prevSignal, prevArgs, prevSpawn
		relayStartPoll, relaySupervisorGrace, relayStopPoll = prevPoll, prevGrace, prevStopPoll
	})
}

func alivePIDs(pids ...int) func(int, syscall.Signal) error {
	return func(pid int, _ syscall.Signal) error {
		for _, p := range pids {
			if p == pid {
				return nil
			}
		}
		return syscall.ESRCH
	}
}

func TestStartRelayInstanceReturnsAtTheFirstStatus(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs(4242, 555))
	// A status file left by an earlier run must not count as this one's.
	writeInstanceFile(t, dir, "relay-status.json", `{"pid":9999,"started_at":"2026-12-15T10:00:00Z","subscriptions":[],"current_task":null,"idle_reason":null}`)
	var spawned RelayStartOptions
	spawnRelaySupervisor = func(opts RelayStartOptions) (<-chan error, error) {
		spawned = opts
		writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"launcher_pid":556,"started_at":"x"}`)
		go func() {
			// Renamed into place, as the relay writes them, so a poll never
			// reads half a file.
			for name, body := range map[string]string{"contributor-relay.pid": nativeRecord, "relay-status.json": startedStatus} {
				tmp := filepath.Join(dir, name+".tmp")
				if os.WriteFile(tmp, []byte(body), 0o600) == nil {
					_ = os.Rename(tmp, filepath.Join(dir, name))
				}
			}
		}()
		return make(chan error), nil
	}

	got, started, err := StartRelayInstance(context.Background(), RelayStartOptions{
		Name: "acme", Instance: NewProfileStore(dir), Executable: "/usr/bin/hivectl",
		Launcher: "/src/hive/Justfile", QuotaReserve: "25", Wait: 5 * time.Second,
	})
	if err != nil || !started {
		t.Fatalf("start = %v, %v", started, err)
	}
	if got.State == RelayStateStopped || got.State == RelayStateError {
		t.Fatalf("status = %+v, want the running relay", got)
	}
	if got.Supervisor == nil || got.Supervisor.PID != 555 || got.Supervisor.State != RelaySupervisorRunning {
		t.Fatalf("supervisor = %+v", got.Supervisor)
	}
	if spawned.QuotaReserve != "25" || spawned.Launcher != "/src/hive/Justfile" {
		t.Fatalf("spawned with %+v", spawned)
	}
}

func TestStartRelayInstanceLeavesARunningRelayAlone(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs(4242))
	writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
	writeInstanceFile(t, dir, "relay-status.json", startedStatus)
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) {
		t.Fatal("a running relay must not be started again")
		return nil, nil
	}
	got, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: NewProfileStore(dir)})
	if err != nil || started || got.State == RelayStateStopped {
		t.Fatalf("start = %+v, %v, %v", got, started, err)
	}
}

func TestStartRelayInstanceReportsAnEarlyExitWithTheLog(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) {
		writeInstanceFile(t, dir, RelayLaunchLogFileName, "staging\nNot set up yet. Run: just contribute-setup <cli>\n")
		exited := make(chan error, 1)
		exited <- errors.New("exit status 1")
		return exited, nil
	}
	_, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: NewProfileStore(dir), Wait: 5 * time.Second})
	var startErr *RelayStartError
	if !errors.As(err, &startErr) || !started {
		t.Fatalf("start = %v, %v; want a RelayStartError", started, err)
	}
	if !strings.Contains(startErr.Tail, "Not set up yet") || startErr.Log != filepath.Join(dir, RelayLaunchLogFileName) {
		t.Fatalf("start error = %+v", startErr)
	}
}

func TestInstanceRelayStatusReportsADeadSupervisor(t *testing.T) {
	for _, tt := range []struct {
		name      string
		relayUp   bool
		wantState string
	}{
		{name: "relay still running", relayUp: true, wantState: RelayStateError},
		{name: "relay gone too", wantState: RelayStateStopped},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			withSupervisorSeams(t, alivePIDs(4242))
			writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
			if tt.relayUp {
				writeInstanceFile(t, dir, "contributor-relay.pid", nativeRecord)
				writeInstanceFile(t, dir, "relay-status.json", startedStatus)
			}
			got := InstanceRelayStatus(context.Background(), "acme", "", NewProfileStore(dir))
			if got.State != tt.wantState || got.Reason != "supervisor_dead" {
				t.Fatalf("status = %q (%q), want %q (supervisor_dead)", got.State, got.Reason, tt.wantState)
			}
			if got.Supervisor == nil || got.Supervisor.State != RelaySupervisorDead {
				t.Fatalf("supervisor = %+v", got.Supervisor)
			}
		})
	}
}

// TestRelayStopWaitsForTheSupervisorsCleanup runs a real launcher that makes
// a staging dir and removes it on SIGTERM, as contribute-hive does: once stop
// returns, the dir and the supervisor record are gone. `just` itself dies of
// the SIGTERM while its recipe is still cleaning up, so stop must wait for the
// launcher's whole process group (#28179).
func TestRelayStopWaitsForTheSupervisorsCleanup(t *testing.T) {
	const recipe = `d=$(mktemp -d "$1/hive-cli-stage.XXXXXX"); trap 'sleep 0.3; rm -rf "$d"; exit 0' TERM; : > "$d/ready"; while :; do sleep 0.05; done`
	for _, tt := range []struct {
		name     string
		launcher func(dir string) *exec.Cmd
		dies     bool // the launcher process is killed by the SIGTERM
	}{
		{name: "launcher cleans up", launcher: func(dir string) *exec.Cmd {
			return exec.Command("sh", "-c", recipe, "sh", dir)
		}},
		{name: "launcher dies before its child has cleaned up", dies: true, launcher: func(dir string) *exec.Cmd {
			return exec.Command("sh", "-c", `sh -c "$2" sh "$1" & wait`, "sh", dir, recipe)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			stop := make(chan os.Signal, 1)
			var exited atomic.Bool
			self := os.Getpid()
			withSupervisorSeams(t, func(pid int, sig syscall.Signal) error {
				if pid != self || exited.Load() {
					return syscall.ESRCH
				}
				if sig == syscall.SIGTERM {
					stop <- sig
				}
				return nil
			})
			launcher := tt.launcher(dir)
			instance := NewProfileStore(dir)
			done := make(chan error, 1)
			go func() {
				err := SuperviseRelay(context.Background(), instance, launcher, stop)
				exited.Store(true)
				done <- err
			}()
			stages := func() []string { m, _ := filepath.Glob(filepath.Join(dir, "hive-cli-stage.*")); return m }
			testutil.Eventually(t, 5*time.Second, func() bool {
				dirs := stages()
				return len(dirs) == 1 && fileExists(filepath.Join(dirs[0], "ready")) && fileExists(instance.RelaySupervisorPath())
			}, "the launcher never staged")

			stopped, err := StopRelaySupervisor(context.Background(), instance)
			if err != nil || !stopped {
				t.Fatalf("stop = %v, %v", stopped, err)
			}
			if left := stages(); len(left) != 0 {
				t.Fatalf("staging dirs left behind: %v", left)
			}
			if err := <-done; (err != nil) != tt.dies {
				t.Fatalf("supervise = %v", err)
			}
			if fileExists(instance.RelaySupervisorPath()) {
				t.Fatal("the supervisor record was left behind")
			}
		})
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestResolveRelayLauncher(t *testing.T) {
	t.Setenv(RelayLauncherEnv, "")
	root := t.TempDir()
	sub := filepath.Join(root, "src", "pkg")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveRelayLauncher(sub); err != nil || got != "" {
		t.Fatalf("no checkout: launcher = %q, %v; want the built-in launcher (#24866)", got, err)
	}
	justfile := filepath.Join(root, "Justfile")
	writeInstanceFile(t, root, "Justfile", "set shell := [\"bash\"]\n\ncontribute-hive-instance profile backend=\"\" mode=\"docker\":\n    true\n")
	if got, err := ResolveRelayLauncher(sub); err != nil || got != justfile {
		t.Fatalf("from a subdir = %q, %v; want %q", got, err, justfile)
	}
	t.Setenv(RelayLauncherEnv, filepath.Join(root, "missing"))
	if _, err := ResolveRelayLauncher(sub); !errors.Is(err, ErrRelayLauncherMissing) {
		t.Fatalf("bad %s: err = %v", RelayLauncherEnv, err)
	}
}
