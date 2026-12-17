package hivectl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The error and escalation paths of the relay supervisor (#24866).

func TestRelayStartErrorMessage(t *testing.T) {
	bare := (&RelayStartError{Reason: "boom", Log: "/x/relay-launch.log"}).Error()
	if bare != "boom; see /x/relay-launch.log" {
		t.Fatalf("no tail = %q", bare)
	}
	withTail := (&RelayStartError{Reason: "boom", Log: "/x/log", Tail: "last line"}).Error()
	if withTail != "boom; see /x/log\nlast line" {
		t.Fatalf("with tail = %q", withTail)
	}
}

func TestRelayHasStarted(t *testing.T) {
	for _, tt := range []struct {
		state, reason string
		want          bool
	}{
		{RelayStateStopped, "", false},
		{RelayStateError, "status_unavailable", false},
		{RelayStateError, "status_stale", false},
		{RelayStateError, "status_unreadable", false},
		{RelayStateError, "pid_record_unreadable", false},
		{RelayStateError, "supervisor_dead", true},
		{"running", "", true},
	} {
		if got := relayHasStarted(RelayStatusV1{State: tt.state, Reason: tt.reason}); got != tt.want {
			t.Errorf("relayHasStarted(%q, %q) = %v, want %v", tt.state, tt.reason, got, tt.want)
		}
	}
}

func TestReadRelaySupervisorRejectsACorruptRecord(t *testing.T) {
	dir := t.TempDir()
	writeInstanceFile(t, dir, relaySupervisorFileName, "{not json")
	if _, err := readRelaySupervisor(NewProfileStore(dir)); err == nil {
		t.Fatal("a corrupt record must be an error")
	}
	if got := relaySupervisorState(context.Background(), NewProfileStore(dir)); got != nil {
		t.Fatalf("state of a corrupt record = %+v, want nil", got)
	}
}

func TestReadRelaySupervisorReportsUnreadableRecord(t *testing.T) {
	dir := t.TempDir()
	// A directory where the record belongs cannot be read as a file.
	if err := os.Mkdir(filepath.Join(dir, relaySupervisorFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := readRelaySupervisor(NewProfileStore(dir)); err == nil {
		t.Fatal("an unreadable record must be an error")
	}
}

func TestLogTailKeepsTheLastLines(t *testing.T) {
	dir := t.TempDir()
	if got := logTail(filepath.Join(dir, "missing.log"), 3); got != "" {
		t.Fatalf("missing log = %q", got)
	}
	var b strings.Builder
	// More than the 64 KiB read window, so only the end is read.
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	writeInstanceFile(t, dir, "big.log", b.String())
	if got := logTail(filepath.Join(dir, "big.log"), 2); got != "line 19998\nline 19999" {
		t.Fatalf("tail = %q", got)
	}
}

func TestStopRelaySupervisorWithoutALiveSupervisor(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	instance := NewProfileStore(dir)
	if stopped, err := StopRelaySupervisor(context.Background(), instance); stopped || err != nil {
		t.Fatalf("no record: stop = %v, %v", stopped, err)
	}
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
	if stopped, err := StopRelaySupervisor(context.Background(), instance); stopped || err != nil {
		t.Fatalf("dead record: stop = %v, %v", stopped, err)
	}
	if fileExists(instance.RelaySupervisorPath()) {
		t.Fatal("a dead supervisor's record must be removed")
	}
}

func TestStopRelaySupervisorReportsASignalFailure(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, func(_ int, sig syscall.Signal) error {
		if sig == syscall.SIGTERM {
			return syscall.EPERM
		}
		return nil
	})
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
	if stopped, err := StopRelaySupervisor(context.Background(), NewProfileStore(dir)); stopped || !errors.Is(err, syscall.EPERM) {
		t.Fatalf("stop = %v, %v; want EPERM", stopped, err)
	}
}

// signalLog fakes a supervisor that ignores SIGTERM: it stays alive until it
// is sent SIGKILL, unless it is unkillable.
type signalLog struct {
	mu         sync.Mutex
	killed     bool
	unkillable bool
	killErr    error
	sent       []string
}

func (l *signalLog) signal(pid int, sig syscall.Signal) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if sig != 0 {
		l.sent = append(l.sent, fmt.Sprintf("%d:%d", pid, sig))
	}
	if sig == syscall.SIGKILL && pid == 555 {
		if l.killErr != nil {
			return l.killErr
		}
		l.killed = !l.unkillable
	}
	if pid == 555 && l.killed {
		return syscall.ESRCH
	}
	return nil
}

func TestStopRelaySupervisorKillsASupervisorThatIgnoresSIGTERM(t *testing.T) {
	for _, tt := range []struct {
		name        string
		unkillable  bool
		killErr     error
		wantErr     bool
		wantRecord  bool
		wantSignals []string
	}{
		{
			name:        "killed",
			wantSignals: []string{"555:15", "-556:9", "555:9"},
		},
		{
			name:       "kill refused",
			killErr:    syscall.EPERM,
			wantErr:    true,
			wantRecord: true,
		},
		{
			name:       "survives SIGKILL",
			unkillable: true,
			wantErr:    true,
			wantRecord: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			l := &signalLog{unkillable: tt.unkillable, killErr: tt.killErr}
			withSupervisorSeams(t, l.signal)
			prevGrace, prevStopGrace := relaySupervisorGrace, relayStopGrace
			relaySupervisorGrace, relayStopGrace = 10*time.Millisecond, 10*time.Millisecond
			t.Cleanup(func() { relaySupervisorGrace, relayStopGrace = prevGrace, prevStopGrace })
			writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"launcher_pid":556,"started_at":"x"}`)
			instance := NewProfileStore(dir)

			stopped, err := StopRelaySupervisor(context.Background(), instance)
			if !stopped || (err != nil) != tt.wantErr {
				t.Fatalf("stop = %v, %v; want stopped, error %v", stopped, err, tt.wantErr)
			}
			if fileExists(instance.RelaySupervisorPath()) != tt.wantRecord {
				t.Fatalf("record left = %v, want %v", !tt.wantRecord, tt.wantRecord)
			}
			if tt.wantSignals != nil && strings.Join(l.sent, " ") != strings.Join(tt.wantSignals, " ") {
				t.Fatalf("signals = %v, want %v", l.sent, tt.wantSignals)
			}
		})
	}
}

func TestSuperviseRelayRefusesASecondSupervisor(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs(555))
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
	launcher := exec.Command("true")
	err := SuperviseRelay(context.Background(), NewProfileStore(dir), launcher, nil)
	if err == nil || !strings.Contains(err.Error(), "already has a supervisor") {
		t.Fatalf("supervise = %v", err)
	}
	if launcher.Process != nil {
		t.Fatal("the launcher must not start under a second supervisor")
	}
}

func TestSuperviseRelayReportsALauncherThatCannotStart(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	launcher := exec.Command(filepath.Join(dir, "no-such-launcher"))
	if err := SuperviseRelay(context.Background(), NewProfileStore(dir), launcher, nil); err == nil || !strings.Contains(err.Error(), "start relay launcher") {
		t.Fatalf("supervise = %v", err)
	}
}

func TestSuperviseRelayDoesNotLaunchWhenItCannotRecordItself(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	// The instance dir sits under a regular file, so the record cannot be written.
	writeInstanceFile(t, dir, "file", "x")
	instance := NewProfileStore(filepath.Join(dir, "file", "instance"))
	launcher := exec.Command("sh", "-c", "trap 'exit 0' TERM; while :; do sleep 0.05; done")
	err := SuperviseRelay(context.Background(), instance, launcher, nil)
	if err == nil || !strings.Contains(err.Error(), "record relay supervisor") {
		t.Fatalf("supervise = %v", err)
	}
	// The claim comes before the launch, so nothing was started to clean up.
	if launcher.Process != nil {
		t.Fatal("the launcher must not start before the supervisor has claimed the instance")
	}
}

func TestSuperviseRelayPassesANonUnixSignalAsSIGTERM(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	stop := make(chan os.Signal, 1)
	stop <- fakeSignal{}
	// No trap: the launcher dies of whatever signal the supervisor passes on.
	launcher := exec.Command("sleep", "30")
	instance := NewProfileStore(dir)
	err := SuperviseRelay(context.Background(), instance, launcher, stop)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("supervise = %v, want the launcher's signalled exit", err)
	}
	if ws, ok := exitErr.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("launcher exit = %v, want SIGTERM", exitErr)
	}
	if fileExists(instance.RelaySupervisorPath()) {
		t.Fatal("the supervisor record was left behind")
	}
}

type fakeSignal struct{}

func (fakeSignal) String() string { return "fake" }
func (fakeSignal) Signal()        {}

func TestStartRelayInstanceRejectsABadQuotaReserve(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) {
		t.Fatal("a bad reserve must not start the relay")
		return nil, nil
	}
	instance := NewProfileStore(dir)
	if _, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: instance, QuotaReserve: "150"}); started || err == nil {
		t.Fatalf("start = %v, %v; want a reserve error", started, err)
	}
	if fileExists(instance.RelaySupervisorPath()) {
		t.Fatal("a dead supervisor's record must be cleared before a start")
	}
}

func TestStartRelayInstanceReportsASpawnFailure(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) { return nil, errors.New("no fork") }
	if _, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: NewProfileStore(dir)}); started || err == nil || err.Error() != "no fork" {
		t.Fatalf("start = %v, %v", started, err)
	}
}

func TestStartRelayInstanceReportsACorruptSupervisorRecord(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	writeInstanceFile(t, dir, relaySupervisorFileName, "{not json")
	if _, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: NewProfileStore(dir)}); started || err == nil {
		t.Fatalf("start = %v, %v", started, err)
	}
}

func TestStartRelayInstanceWaitsOnALiveSupervisorUntilTheDeadline(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs(555))
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
	writeInstanceFile(t, dir, RelayLaunchLogFileName, "still staging\n")
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) {
		t.Fatal("a live supervisor must not get a second one")
		return nil, nil
	}
	_, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: NewProfileStore(dir), Wait: 20 * time.Millisecond})
	var startErr *RelayStartError
	if started || !errors.As(err, &startErr) || !strings.Contains(startErr.Reason, "wrote no status") || startErr.Tail != "still staging" {
		t.Fatalf("start = %v, %v", started, err)
	}
}

func TestStartRelayInstanceReportsASupervisorThatDiesWhileStarting(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) {
		// It recorded itself and then died without a word.
		writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
		return make(chan error), nil
	}
	_, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: NewProfileStore(dir), Wait: 5 * time.Second})
	var startErr *RelayStartError
	if !started || !errors.As(err, &startErr) || startErr.Reason != "the relay supervisor died" {
		t.Fatalf("start = %v, %v", started, err)
	}
}

func TestStartRelayInstanceStopsWaitingWhenCancelled(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) { return make(chan error), nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := StartRelayInstance(ctx, RelayStartOptions{Name: "acme", Instance: NewProfileStore(dir), Wait: 5 * time.Second}); !errors.Is(err, context.Canceled) {
		t.Fatalf("start = %v, want context.Canceled", err)
	}
}

// TestStartSupervisorProcessRunsTheSupervisorDetached runs a stand-in for
// hivectl that records its argv, working dir and environment in the log.
func TestStartSupervisorProcessRunsTheSupervisorDetached(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	launchDir := filepath.Join(dir, "checkout")
	for _, d := range []string{bin, launchDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(bin, "hivectl")
	script := "#!/bin/sh\necho \"args=$*\"\necho \"pwd=$(pwd)\"\necho \"justfile=$" + RelayLauncherEnv + "\"\necho \"reserve=$" + RelayQuotaReserveEnv + "\"\necho \"hivectl=$HIVECTL\"\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil { // #nosec G306 -- test stand-in must be executable
		t.Fatal(err)
	}
	instanceDir := filepath.Join(dir, "instances", "acme")
	instance := NewProfileStore(instanceDir)
	launcher := filepath.Join(launchDir, "Justfile")
	exited, err := startSupervisorProcess(RelayStartOptions{Name: "acme", Instance: instance, Executable: exe, Launcher: launcher, QuotaReserve: "30"})
	if err != nil {
		t.Fatalf("start = %v", err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("supervisor exit = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor never exited")
	}
	data, err := os.ReadFile(instance.RelayLaunchLogPath())
	if err != nil {
		t.Fatal(err)
	}
	realLaunchDir, _ := filepath.EvalSymlinks(launchDir)
	for _, want := range []string{"args=relay supervise acme", "justfile=" + launcher, "reserve=30", "hivectl=" + exe} {
		if !strings.Contains(string(data), want) {
			t.Errorf("log missing %q:\n%s", want, data)
		}
	}
	if !strings.Contains(string(data), "pwd="+launchDir) && !strings.Contains(string(data), "pwd="+realLaunchDir) {
		t.Errorf("supervisor ran outside the checkout:\n%s", data)
	}
}

func TestStartSupervisorProcessReportsFailures(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	writeInstanceFile(t, dir, "file", "x")
	if _, err := startSupervisorProcess(RelayStartOptions{Name: "acme", Instance: NewProfileStore(filepath.Join(blocker, "acme"))}); err == nil || !strings.Contains(err.Error(), "create relay instance dir") {
		t.Fatalf("instance dir under a file = %v", err)
	}
	instanceDir := filepath.Join(dir, "acme")
	if err := os.MkdirAll(filepath.Join(instanceDir, RelayLaunchLogFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := startSupervisorProcess(RelayStartOptions{Name: "acme", Instance: NewProfileStore(instanceDir)}); err == nil || !strings.Contains(err.Error(), "open relay launch log") {
		t.Fatalf("log is a dir = %v", err)
	}
	ok := filepath.Join(dir, "ok")
	if _, err := startSupervisorProcess(RelayStartOptions{Name: "acme", Instance: NewProfileStore(ok), Executable: filepath.Join(dir, "no-such-hivectl"), Launcher: filepath.Join(dir, "Justfile")}); err == nil || !strings.Contains(err.Error(), "start relay supervisor") {
		t.Fatalf("missing executable = %v", err)
	}
}
