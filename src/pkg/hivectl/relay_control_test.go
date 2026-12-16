package hivectl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSignalRunningRelay(t *testing.T) {
	tests := []struct {
		name        string
		pidFile     string
		readErr     error
		killErrs    []error
		commandErr  error
		commandOut  string
		inspectOut  string
		inspectErr  error
		wantRunning bool
		wantTarget  string
		wantErr     string
		wantCommand []string
		wantSignals []syscall.Signal
		wantInspect bool
	}{
		{
			name:    "missing pid file means no relay running",
			readErr: os.ErrNotExist,
		},
		{
			name:    "read failure is surfaced",
			readErr: errors.New("permission denied"),
			wantErr: "read relay pid file",
		},
		{
			name:    "malformed pid file is surfaced",
			pidFile: "{",
			wantErr: "parse relay pid file",
		},
		{
			name:    "invalid pid is refused",
			pidFile: `{"pid":0}`,
			wantErr: "invalid pid",
		},
		{
			name:        "native relay is signaled",
			pidFile:     `{"pid":4242}`,
			wantRunning: true,
			wantTarget:  "pid 4242",
			wantSignals: []syscall.Signal{0, syscall.SIGUSR1},
		},
		{
			name:        "stale native pid reports no relay",
			pidFile:     `{"pid":4242}`,
			killErrs:    []error{syscall.ESRCH},
			wantSignals: []syscall.Signal{0},
		},
		{
			name:        "native pid check failure is surfaced",
			pidFile:     `{"pid":4242}`,
			killErrs:    []error{syscall.EPERM},
			wantErr:     "check relay pid",
			wantSignals: []syscall.Signal{0},
		},
		{
			name:        "native signal failure is surfaced",
			pidFile:     `{"pid":4242}`,
			killErrs:    []error{nil, syscall.EPERM},
			wantErr:     "signal relay pid",
			wantSignals: []syscall.Signal{0, syscall.SIGUSR1},
		},
		{
			name:        "stale pid between check and signal reports no relay",
			pidFile:     `{"pid":4242}`,
			killErrs:    []error{nil, syscall.ESRCH},
			wantSignals: []syscall.Signal{0, syscall.SIGUSR1},
		},
		{
			name:        "container relay is signaled with recorded runtime",
			pidFile:     `{"container_runtime":"podman","container_name":"hive-contributor-abc"}`,
			wantRunning: true,
			wantTarget:  "podman container hive-contributor-abc",
			wantCommand: []string{"podman", "kill", "--signal", "USR1", "hive-contributor-abc"},
			wantInspect: true,
		},
		{
			name:        "container relay defaults to docker runtime",
			pidFile:     `{"container_name":"hive-contributor-abc"}`,
			wantRunning: true,
			wantTarget:  "docker container hive-contributor-abc",
			wantCommand: []string{"docker", "kill", "--signal", "USR1", "hive-contributor-abc"},
		},
		{
			name:       "container signal failure includes output",
			pidFile:    `{"container_runtime":"podman","container_name":"hive-contributor-abc"}`,
			commandErr: errors.New("exit 125"),
			commandOut: "no such container",
			wantErr:    "no such container",
			wantCommand: []string{
				"podman", "kill", "--signal", "USR1", "hive-contributor-abc",
			},
			wantInspect: true,
		},
		{
			name:        "podman relay under krun is refused without signaling",
			pidFile:     `{"container_runtime":"podman","container_name":"hive-contributor-abc"}`,
			inspectOut:  "krun\n",
			wantErr:     "not supported under krun",
			wantInspect: true,
		},
		{
			name:        "podman relay under crun is signaled",
			pidFile:     `{"container_runtime":"podman","container_name":"hive-contributor-abc"}`,
			inspectOut:  "crun\n",
			wantRunning: true,
			wantTarget:  "podman container hive-contributor-abc",
			wantCommand: []string{"podman", "kill", "--signal", "USR1", "hive-contributor-abc"},
			wantInspect: true,
		},
		{
			name:        "podman inspect failure still signals",
			pidFile:     `{"container_runtime":"podman","container_name":"hive-contributor-abc"}`,
			inspectErr:  errors.New("exit 125"),
			wantRunning: true,
			wantTarget:  "podman container hive-contributor-abc",
			wantCommand: []string{"podman", "kill", "--signal", "USR1", "hive-contributor-abc"},
			wantInspect: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := NewProfileStore(t.TempDir())
			origRead, origRun, origSignal := readRelayPIDFile, runRelayCommand, signalRelayPID
			t.Cleanup(func() {
				readRelayPIDFile, runRelayCommand, signalRelayPID = origRead, origRun, origSignal
			})

			readRelayPIDFile = func(path string) ([]byte, error) {
				if path != store.RelayPIDPath() {
					t.Fatalf("read path = %q, want %q", path, store.RelayPIDPath())
				}
				return []byte(tt.pidFile), tt.readErr
			}

			var gotCommand, gotInspect []string
			runRelayCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
				if len(args) > 0 && args[0] == "inspect" {
					gotInspect = append([]string{name}, args...)
					return []byte(tt.inspectOut), tt.inspectErr
				}
				gotCommand = append([]string{name}, args...)
				return []byte(tt.commandOut), tt.commandErr
			}

			var gotSignals []syscall.Signal
			signalRelayPID = func(pid int, sig syscall.Signal) error {
				if pid != 4242 {
					t.Fatalf("pid = %d, want 4242", pid)
				}
				gotSignals = append(gotSignals, sig)
				idx := len(gotSignals) - 1
				if idx < len(tt.killErrs) {
					return tt.killErrs[idx]
				}
				return nil
			}

			got, err := SignalRunningRelay(context.Background(), store)
			if fmt.Sprint(gotCommand) != fmt.Sprint(tt.wantCommand) {
				t.Fatalf("command = %v, want %v", gotCommand, tt.wantCommand)
			}
			wantInspect := []string(nil)
			if tt.wantInspect {
				wantInspect = []string{"podman", "inspect", "--format", "{{.OCIRuntime}}", "hive-contributor-abc"}
			}
			if fmt.Sprint(gotInspect) != fmt.Sprint(wantInspect) {
				t.Fatalf("inspect = %v, want %v", gotInspect, wantInspect)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("SignalRunningRelay: %v", err)
			}
			if got.Running != tt.wantRunning || got.Target != tt.wantTarget {
				t.Fatalf("result = %+v, want running=%v target=%q", got, tt.wantRunning, tt.wantTarget)
			}
			if fmt.Sprint(gotSignals) != fmt.Sprint(tt.wantSignals) {
				t.Fatalf("signals = %v, want %v", gotSignals, tt.wantSignals)
			}
		})
	}
}

// Concurrent isolated relays (#24315): one config dir holds several per-instance
// records, and a reload signal must reach every live relay, not just the first.
func TestSignalRunningRelaySignalsEveryInstance(t *testing.T) {
	dir := t.TempDir()
	store := NewProfileStore(dir)
	for name, body := range map[string]string{
		"contributor-relay.pid":       `{"pid":4101,"started_at":"a","session":"s1"}`,
		"contributor-relay.acme.pid":  `{"pid":4102,"started_at":"b","session":"s2"}`,
		"contributor-relay.other.pid": `{"pid":4103,"started_at":"c","session":"s3"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	origRead, origSignal := readRelayPIDFile, signalRelayPID
	t.Cleanup(func() { readRelayPIDFile, signalRelayPID = origRead, origSignal })
	readRelayPIDFile = os.ReadFile
	var signaled []int
	signalRelayPID = func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGUSR1 {
			signaled = append(signaled, pid)
		}
		return nil
	}
	got, err := SignalRunningRelay(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Running {
		t.Fatal("Running = false with three live records")
	}
	if len(signaled) != 3 {
		t.Fatalf("signaled pids = %v, want all three instances", signaled)
	}
	for _, target := range []string{"pid 4101", "pid 4102", "pid 4103"} {
		if !strings.Contains(got.Target, target) {
			t.Errorf("Target %q does not name %q", got.Target, target)
		}
	}
}

// One corrupt per-instance record must not stop the reload signal reaching the
// other live instances: the bad record is skipped and reported, and every live
// relay is still signaled (the tolerance recordPathFor already applies).
func TestSignalRunningRelaySkipsBadRecord(t *testing.T) {
	dir := t.TempDir()
	store := NewProfileStore(dir)
	files := map[string]string{
		"contributor-relay.pid":       `{"pid":4201,"started_at":"a","session":"s1"}`,
		"contributor-relay.acme.pid":  "{not json",
		"contributor-relay.other.pid": `{"pid":4203,"started_at":"c","session":"s3"}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	origRead, origSignal := readRelayPIDFile, signalRelayPID
	t.Cleanup(func() { readRelayPIDFile, signalRelayPID = origRead, origSignal })
	readRelayPIDFile = os.ReadFile
	var signaled []int
	signalRelayPID = func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGUSR1 {
			signaled = append(signaled, pid)
		}
		return nil
	}
	got, err := SignalRunningRelay(context.Background(), store)
	if err != nil {
		t.Fatalf("error = %v with two live records, want the skip reported as a warning: callers treat err as a failed action and would hide that both relays reloaded", err)
	}
	if !got.Running {
		t.Fatal("Running = false with two live records")
	}
	if len(signaled) != 2 {
		t.Fatalf("signaled pids = %v, want both live instances", signaled)
	}
	for _, target := range []string{"pid 4201", "pid 4203"} {
		if !strings.Contains(got.Target, target) {
			t.Errorf("Target %q does not name %q", got.Target, target)
		}
	}
	if !strings.Contains(got.Target, "skipped 1 unreadable relay pid record") || !strings.Contains(got.Target, "contributor-relay.acme.pid") {
		t.Errorf("Target %q does not report the skipped record", got.Target)
	}
}

// A skipped record is an error only when nothing was signaled: then it is the
// reason nothing reloaded and the operator must see the action as failed.
func TestSignalRunningRelayBadRecordAloneFails(t *testing.T) {
	dir := t.TempDir()
	store := NewProfileStore(dir)
	if err := os.WriteFile(filepath.Join(dir, "contributor-relay.acme.pid"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	origRead, origSignal := readRelayPIDFile, signalRelayPID
	t.Cleanup(func() { readRelayPIDFile, signalRelayPID = origRead, origSignal })
	readRelayPIDFile = os.ReadFile
	got, err := SignalRunningRelay(context.Background(), store)
	if err == nil {
		t.Fatal("error = nil with only an unreadable record, want the failure surfaced")
	}
	if !strings.Contains(err.Error(), "contributor-relay.acme.pid") {
		t.Errorf("error %q does not name the skipped record", err)
	}
	if got.Running {
		t.Fatalf("Running = true with no live record, got Target %q", got.Target)
	}
}
