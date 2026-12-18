package hivectl

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A second `relay start` while the first is still spawning its supervisor
// (no record written yet) must wait on the first, not launch again.
func TestStartRelayInstanceWaitsWhileAnotherStartHoldsTheLock(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	instance := NewProfileStore(dir)
	held, err := lockRelaySupervisor(instance)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) {
		t.Fatal("a start must not spawn while another holds the launch lock")
		return nil, nil
	}
	writeInstanceFile(t, dir, RelayLaunchLogFileName, "first start's log\n")
	_, started, err := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: instance, Wait: 20 * time.Millisecond})
	var startErr *RelayStartError
	if started || !errors.As(err, &startErr) || !strings.Contains(startErr.Reason, "its supervisor is still starting it") {
		t.Fatalf("start = %v, %v; want a wait that times out while the relay is still starting", started, err)
	}
	if data, _ := os.ReadFile(instance.RelayLaunchLogPath()); string(data) != "first start's log\n" {
		t.Fatalf("the first start's log was touched: %q", data)
	}
}

func TestSuperviseRelayRefusesWhileTheLockIsHeld(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	instance := NewProfileStore(dir)
	held, err := lockRelaySupervisor(instance)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	launcher := exec.Command("true")
	if err := SuperviseRelay(context.Background(), instance, launcher, nil); err == nil || !strings.Contains(err.Error(), "already has a supervisor") {
		t.Fatalf("supervise = %v", err)
	}
	if launcher.Process != nil || fileExists(instance.RelaySupervisorPath()) {
		t.Fatal("a refused supervisor must neither launch nor write a record")
	}
}

// The supervisor writes its record before the launcher starts, so a stop or
// status in that window sees it.
func TestSuperviseRelayRecordsItselfBeforeLaunching(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	instance := NewProfileStore(dir)
	seen := filepath.Join(dir, "seen")
	launcher := exec.Command("sh", "-c", "cat "+shellQuoteTest(instance.RelaySupervisorPath())+" > "+shellQuoteTest(seen))
	if err := SuperviseRelay(context.Background(), instance, launcher, nil); err != nil {
		t.Fatalf("supervise = %v", err)
	}
	data, err := os.ReadFile(seen)
	if err != nil || !strings.Contains(string(data), `"pid":`+strconv.Itoa(os.Getpid())) {
		t.Fatalf("record at launch = %q, %v", data, err)
	}
	if fileExists(instance.RelaySupervisorPath()) {
		t.Fatal("the supervisor record was left behind")
	}
	if l, err := lockRelaySupervisor(instance); err != nil {
		t.Fatalf("lock after the supervisor exited = %v", err)
	} else {
		_ = l.Close()
	}
}

func TestInheritedRelaySupervisorLock(t *testing.T) {
	dir := t.TempDir()
	instance := NewProfileStore(dir)
	held, err := lockRelaySupervisor(instance)
	if err != nil {
		t.Fatal(err)
	}
	dup, err := syscall.Dup(int(held.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	_ = held.Close()
	t.Setenv(relaySupervisorLockFDEnv, strconv.Itoa(dup))
	got := inheritedRelaySupervisorLock(instance)
	if got == nil {
		t.Fatal("the inherited lock was not taken over")
	}
	if os.Getenv(relaySupervisorLockFDEnv) != "" {
		t.Fatal("the descriptor variable must not reach the launcher")
	}
	if _, err := lockRelaySupervisor(instance); !errors.Is(err, errRelaySupervisorLocked) {
		t.Fatalf("lock while inherited = %v, want held", err)
	}
	_ = got.Close()

	// A descriptor that is not this instance's lock file is ignored.
	other, err := os.CreateTemp(dir, "other")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	otherFD, err := syscall.Dup(int(other.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(relaySupervisorLockFDEnv, strconv.Itoa(otherFD))
	if got := inheritedRelaySupervisorLock(instance); got != nil {
		_ = got.Close()
		t.Fatal("an unrelated descriptor was taken as the lock")
	}
	for _, bad := range []string{"x", "1"} {
		t.Setenv(relaySupervisorLockFDEnv, bad)
		if inheritedRelaySupervisorLock(instance) != nil {
			t.Fatalf("descriptor %q was taken as the lock", bad)
		}
	}
}

// The real spawn hands the lock to the supervisor, which keeps it after
// `relay start` closes its own copy and until it exits.
func TestStartSupervisorProcessHandsTheLockToTheSupervisor(t *testing.T) {
	dir := t.TempDir()
	release := filepath.Join(dir, "release")
	exe := filepath.Join(dir, "hivectl")
	script := "#!/bin/sh\necho \"fd=$" + relaySupervisorLockFDEnv + "\"\nwhile [ ! -e " + shellQuoteTest(release) + " ]; do sleep 0.01; done\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil { // #nosec G306 -- test stand-in must be executable
		t.Fatal(err)
	}
	instance := NewProfileStore(filepath.Join(dir, "instance"))
	lock, err := lockRelaySupervisor(instance)
	if err != nil {
		t.Fatal(err)
	}
	exited, err := startSupervisorProcess(RelayStartOptions{Name: "acme", Instance: instance, Executable: exe, Launcher: filepath.Join(dir, "Justfile"), lock: lock})
	_ = lock.Close()
	if err != nil {
		t.Fatalf("start = %v", err)
	}
	if _, err := lockRelaySupervisor(instance); !errors.Is(err, errRelaySupervisorLocked) {
		t.Fatalf("lock while the supervisor runs = %v, want held", err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor never exited")
	}
	if l, err := lockRelaySupervisor(instance); err != nil {
		t.Fatalf("lock after the supervisor exited = %v", err)
	} else {
		_ = l.Close()
	}
	if data, _ := os.ReadFile(instance.RelayLaunchLogPath()); !strings.Contains(string(data), "fd=3") {
		t.Fatalf("supervisor log = %q", data)
	}
}

// A supervisor whose command line cannot be read is not reported dead, not
// signalled, and not replaced.
func TestUnreadableSupervisorIsTreatedAsUnknown(t *testing.T) {
	dir := t.TempDir()
	var signalled []syscall.Signal
	withSupervisorSeams(t, func(pid int, sig syscall.Signal) error {
		if sig != 0 {
			signalled = append(signalled, sig)
		}
		return nil
	})
	relayProcessArgs = func(context.Context, int) (string, error) { return "", errors.New("no /proc, no ps") }
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)
	instance := NewProfileStore(dir)

	if sup := relaySupervisorState(context.Background(), instance); sup == nil || sup.State != RelaySupervisorRunning {
		t.Fatalf("supervisor state = %+v, want running", sup)
	}
	if stopped, err := StopRelaySupervisor(context.Background(), instance); stopped || err != nil || len(signalled) != 0 {
		t.Fatalf("stop = %v, %v, signals %v; want it left alone", stopped, err, signalled)
	}
	if !fileExists(instance.RelaySupervisorPath()) {
		t.Fatal("an unknown supervisor's record was removed")
	}
	spawnRelaySupervisor = func(RelayStartOptions) (<-chan error, error) {
		t.Fatal("a start must not replace a supervisor it cannot rule out")
		return nil, nil
	}
	if _, started, _ := StartRelayInstance(context.Background(), RelayStartOptions{Name: "acme", Instance: instance, Wait: 10 * time.Millisecond}); started {
		t.Fatal("start replaced an unknown supervisor")
	}

	for _, tc := range []struct {
		name   string
		signal error
		args   string
		want   relaySupervisorLiveness
	}{
		{"gone", syscall.ESRCH, "", relaySupervisorGone},
		{"other user's supervisor", syscall.EPERM, "hivectl relay supervise acme", relaySupervisorLive},
		{"liveness check failed", syscall.EINVAL, "", relaySupervisorUnknown},
		{"recycled pid", nil, "/usr/bin/sleep 30", relaySupervisorGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signalRelayPID = func(int, syscall.Signal) error { return tc.signal }
			relayProcessArgs = func(context.Context, int) (string, error) { return tc.args, nil }
			if got := probeRelaySupervisor(context.Background(), &relaySupervisorRecord{PID: 555}); got != tc.want {
				t.Fatalf("probe = %v, want %v", got, tc.want)
			}
		})
	}
}

func shellQuoteTest(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func TestRelaySupervisorArgsMatch(t *testing.T) {
	rec := &relaySupervisorRecord{Name: "acme", Executable: "/usr/bin/hivectl"}
	for _, args := range []string{
		"/usr/bin/hivectl relay supervise other",
		"/usr/bin/echo relay supervise acme",
		"/usr/bin/hivectl relay supervise acme extra",
		"/bin/sh -c /usr/bin/hivectl relay supervise acme",
	} {
		if relaySupervisorArgsMatch(args, rec) {
			t.Errorf("matched unrelated command %q", args)
		}
	}
	if !relaySupervisorArgsMatch("/usr/bin/hivectl relay supervise acme", rec) {
		t.Fatal("did not match supervisor")
	}
}

func TestRelayStopCancelledBeforeGrace(t *testing.T) {
	dir := t.TempDir()
	var signals []syscall.Signal
	withSupervisorSeams(t, func(_ int, sig syscall.Signal) error {
		if sig != 0 {
			signals = append(signals, sig)
		}
		return nil
	})
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"launcher_pid":556,"started_at":"x"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	instance := NewProfileStore(dir)
	if stopped, err := StopRelaySupervisor(ctx, instance); !stopped || !errors.Is(err, context.Canceled) {
		t.Fatalf("stop = %v, %v", stopped, err)
	}
	if len(signals) != 1 || signals[0] != syscall.SIGTERM || !fileExists(instance.RelaySupervisorPath()) {
		t.Fatalf("signals = %v; must leave supervisor to finish cleanup", signals)
	}
}

func TestWaitingRelayStartDetectsExitedSupervisor(t *testing.T) {
	dir := t.TempDir()
	withSupervisorSeams(t, alivePIDs())
	instance := NewProfileStore(dir)
	writeInstanceFile(t, dir, RelayLaunchLogFileName, "launcher failed\n")
	_, started, err := waitRelayStarted(context.Background(), RelayStartOptions{Name: "acme", Instance: instance, Wait: time.Minute}, nil, false)
	var startErr *RelayStartError
	if started || !errors.As(err, &startErr) || !strings.Contains(startErr.Tail, "launcher failed") || !strings.Contains(startErr.Reason, "exited") {
		t.Fatalf("wait = %v, %v; want early exit with log", started, err)
	}
}

// A stop that read the record before the launcher started still kills the
// launcher's process group when it escalates, once the supervisor has
// recorded it.
func TestStopRelaySupervisorKillsALauncherRecordedAfterTheFirstRead(t *testing.T) {
	dir := t.TempDir()
	l := &signalLog{}
	withSupervisorSeams(t, func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGTERM {
			// The supervisor records its launcher during the grace period.
			writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"launcher_pid":556,"started_at":"x"}`)
		}
		return l.signal(pid, sig)
	})
	prevGrace, prevStopGrace := relaySupervisorGrace, relayStopGrace
	relaySupervisorGrace, relayStopGrace = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { relaySupervisorGrace, relayStopGrace = prevGrace, prevStopGrace })
	writeInstanceFile(t, dir, relaySupervisorFileName, `{"pid":555,"started_at":"x"}`)

	if stopped, err := StopRelaySupervisor(context.Background(), NewProfileStore(dir)); !stopped || err != nil {
		t.Fatalf("stop = %v, %v", stopped, err)
	}
	if got, want := strings.Join(l.sent, " "), "555:15 -556:9 555:9"; got != want {
		t.Fatalf("signals = %v, want %v", got, want)
	}
}

// A stop that lands after `relay start` took the launch lock but before the
// supervisor recorded itself waits for the record and stops that supervisor,
// instead of finding nothing and letting the relay launch.
func TestStopRelaySupervisorWaitsForAStartingSupervisor(t *testing.T) {
	// setup holds the launch lock as a spawning `relay start` does, with no
	// record yet; the supervisor, 555, exits on SIGTERM.
	setup := func(t *testing.T) (string, *ProfileStore, func() []string) {
		dir := t.TempDir()
		var mu sync.Mutex
		var sent []string
		terminated := false
		withSupervisorSeams(t, func(pid int, sig syscall.Signal) error {
			mu.Lock()
			defer mu.Unlock()
			if sig != 0 {
				sent = append(sent, strconv.Itoa(pid)+":"+strconv.Itoa(int(sig)))
			}
			if pid == 555 && sig == syscall.SIGTERM {
				terminated = true
			}
			if pid == 555 && terminated {
				return syscall.ESRCH
			}
			return nil
		})
		prevWait := relaySupervisorRecordWait
		t.Cleanup(func() { relaySupervisorRecordWait = prevWait })
		instance := NewProfileStore(dir)
		held, err := lockRelaySupervisor(instance)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = held.Close() })
		signals := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), sent...)
		}
		return dir, instance, signals
	}

	t.Run("record appears", func(t *testing.T) {
		dir, instance, signals := setup(t)
		relaySupervisorRecordWait = time.Minute
		go func() {
			// Written atomically, as the supervisor does, so a poll never
			// reads half a record.
			tmp := filepath.Join(dir, "record.tmp")
			if os.WriteFile(tmp, []byte(`{"pid":555,"started_at":"x"}`), 0o600) == nil {
				_ = os.Rename(tmp, filepath.Join(dir, relaySupervisorFileName))
			}
		}()
		if stopped, err := StopRelaySupervisor(context.Background(), instance); !stopped || err != nil {
			t.Fatalf("stop = %v, %v; want the starting supervisor stopped", stopped, err)
		}
		if got := strings.Join(signals(), " "); got != "555:15" {
			t.Fatalf("signals = %v, want SIGTERM to the supervisor", got)
		}
	})

	t.Run("record never appears", func(t *testing.T) {
		_, instance, signals := setup(t)
		relaySupervisorRecordWait = 20 * time.Millisecond
		stopped, err := StopRelaySupervisor(context.Background(), instance)
		if stopped || err == nil || !strings.Contains(err.Error(), "still starting") {
			t.Fatalf("stop = %v, %v; want a still-starting error, not a stopped relay", stopped, err)
		}
		if got := signals(); len(got) != 0 {
			t.Fatalf("signals = %v", got)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		_, instance, _ := setup(t)
		relaySupervisorRecordWait = time.Minute
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if stopped, err := StopRelaySupervisor(ctx, instance); stopped || !errors.Is(err, context.Canceled) {
			t.Fatalf("stop = %v, %v; want cancelled", stopped, err)
		}
	})

	t.Run("lock free", func(t *testing.T) {
		withSupervisorSeams(t, alivePIDs())
		instance := NewProfileStore(t.TempDir())
		l, err := lockRelaySupervisor(instance)
		if err != nil {
			t.Fatal(err)
		}
		_ = l.Close()
		if stopped, err := StopRelaySupervisor(context.Background(), instance); stopped || err != nil {
			t.Fatalf("stop = %v, %v; want nothing to stop", stopped, err)
		}
	})
}
