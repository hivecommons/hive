package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// `hivectl relay start` and its detached supervisor (#24866).
//
// `relay start` forks `hivectl relay supervise <name>` into its own session
// and returns once the relay has written its first status. The supervisor
// owns the relay's launcher for the whole run, the way the foreground
// `just contribute-hive` process owns it today: the launcher's staging dirs,
// credential sync-back and container cleanup all run under it, and it exits
// only when the launcher has (after a stop, its whole process group). It
// records itself in the instance directory so `relay stop` can wait for it and
// `relay status` can tell when it died.

const (
	relaySupervisorFileName = "relay-supervisor.json"
	// relaySupervisorLockFileName is flocked by the one process allowed to
	// launch the instance: `relay start` while it spawns the supervisor, then
	// the supervisor (which inherits it) for its whole run. The kernel drops
	// the lock when the holder dies, so a crash never leaves it stale.
	relaySupervisorLockFileName = "relay-supervisor.lock"
	// relaySupervisorLockFDEnv names the descriptor through which `relay
	// start` hands its held lock to the supervisor it spawns.
	relaySupervisorLockFDEnv = "HIVECTL_RELAY_SUPERVISOR_LOCK_FD"
	// RelayLaunchLogFileName is where the supervisor and its launcher write
	// their output; the TUI's launcher writes the same file.
	RelayLaunchLogFileName = "relay-launch.log"
	// RelayQuotaReserveEnv carries `relay start --quota-reserve` to the
	// launcher, which writes it into this run's instance projection.
	RelayQuotaReserveEnv = "HIVE_RELAY_QUOTA_RESERVE_PCT"
	// RelayLauncherEnv names the Justfile the supervisor runs the launcher
	// from; `just contribute-tui` exports the same variable.
	RelayLauncherEnv = "HIVE_JUSTFILE"
	// RelayLauncherBuiltinEnv tells the supervisor `relay start` resolved no
	// Justfile and chose the built-in checkout-free launcher (#24866):
	// `hivectl relay launch`, which runs the contributor container itself.
	// "just" (the default when unset) resolves the Justfile as before.
	RelayLauncherBuiltinEnv = "HIVECTL_RELAY_LAUNCHER"
)

// Supervisor states reported in RelayStatusV1.Supervisor.
const (
	RelaySupervisorRunning = "running"
	RelaySupervisorDead    = "dead"
)

// RelaySupervisorV1 is the supervisor half of a relay's status: absent when
// the relay was not started by `relay start`.
type RelaySupervisorV1 struct {
	PID   int    `json:"pid" yaml:"pid"`
	State string `json:"state" yaml:"state"`
}

// relaySupervisorRecord is relay-supervisor.json.
type relaySupervisorRecord struct {
	PID         int    `json:"pid"`
	LauncherPID int    `json:"launcher_pid,omitempty"`
	StartedAt   string `json:"started_at"`
	Name        string `json:"name,omitempty"`
	Executable  string `json:"executable,omitempty"`
}

var (
	// relaySupervisorGrace is how long `relay stop` gives the supervisor's
	// launcher to stop the relay and clean up after it before killing it —
	// the same bound the TUI puts on `just contribute-stop`.
	relaySupervisorGrace = 60 * time.Second
	// relayStartPoll is how often `relay start` re-reads the relay's status.
	relayStartPoll = 500 * time.Millisecond
	// relaySupervisorRecordWait bounds how long `relay stop` waits for a
	// supervisor that `relay start` is spawning to record itself.
	relaySupervisorRecordWait = 10 * time.Second
	// spawnRelaySupervisor starts the detached supervisor process; tests
	// replace it.
	spawnRelaySupervisor = startSupervisorProcess
)

// RelaySupervisorPath is the supervisor record in an instance directory.
func (s *ProfileStore) RelaySupervisorPath() string {
	return filepath.Join(s.dir, relaySupervisorFileName)
}

// RelayLaunchLogPath is the supervisor's log in an instance directory.
func (s *ProfileStore) RelayLaunchLogPath() string {
	return filepath.Join(s.dir, RelayLaunchLogFileName)
}

func readRelaySupervisor(instance *ProfileStore) (*relaySupervisorRecord, error) {
	data, err := os.ReadFile(instance.RelaySupervisorPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec relaySupervisorRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("parse relay supervisor record: %w", err)
	}
	return &rec, nil
}

func writeRelaySupervisor(instance *ProfileStore, rec relaySupervisorRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return instance.writeFile(instance.RelaySupervisorPath(), "relay-supervisor-*.json.tmp", append(data, '\n'))
}

// removeRelaySupervisor drops the record only while it still names pid, so a
// supervisor that exits late never removes a newer one's record.
func removeRelaySupervisor(instance *ProfileStore, pid int) {
	if rec, err := readRelaySupervisor(instance); err == nil && rec != nil && rec.PID == pid {
		_ = os.Remove(instance.RelaySupervisorPath())
	}
}

type relaySupervisorLiveness int

const (
	relaySupervisorGone relaySupervisorLiveness = iota
	relaySupervisorLive
	// relaySupervisorUnknown: the PID exists but its command line could not
	// be read, so it may well be the supervisor. It is neither signalled nor
	// reported dead, and its record is kept.
	relaySupervisorUnknown
)

// probeRelaySupervisor tells whether rec's process is still a relay
// supervisor. Only a PID that is gone (ESRCH) or positively runs another
// program counts as dead; a failed liveness or command-line read is unknown.
func probeRelaySupervisor(ctx context.Context, rec *relaySupervisorRecord) relaySupervisorLiveness {
	if rec == nil || rec.PID <= 0 {
		return relaySupervisorGone
	}
	if err := signalRelayPID(rec.PID, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return relaySupervisorGone
		}
		if !errors.Is(err, syscall.EPERM) {
			return relaySupervisorUnknown
		}
	}
	args, err := relayProcessArgs(ctx, rec.PID)
	switch {
	case err != nil:
		return relaySupervisorUnknown
	case relaySupervisorArgsMatch(args, rec):
		return relaySupervisorLive
	default:
		return relaySupervisorGone
	}
}

// Match the command and target as separate tokens, not text in an
// unrelated process's arguments. Legacy records lack name and executable.
func relaySupervisorArgsMatch(args string, rec *relaySupervisorRecord) bool {
	fields := strings.Fields(args)
	if len(fields) < 4 {
		return false
	}
	pos := len(fields) - 3
	if fields[pos] != "relay" || fields[pos+1] != "supervise" {
		return false
	}
	executable := strings.Join(fields[:pos], " ")
	if rec.Executable != "" {
		if executable != rec.Executable {
			return false
		}
	} else if filepath.Base(executable) != "hivectl" || pos != 1 {
		return false
	}
	return rec.Name == "" || rec.Name == fields[pos+2]
}

// relaySupervisorMayBeAlive is true unless rec's process is positively not a
// running relay supervisor.
func relaySupervisorMayBeAlive(ctx context.Context, rec *relaySupervisorRecord) bool {
	return probeRelaySupervisor(ctx, rec) != relaySupervisorGone
}

// errRelaySupervisorLocked means another process holds the instance's launch
// lock: a supervisor is running or `relay start` is spawning one.
var errRelaySupervisorLocked = errors.New("relay supervisor lock is held")

// errRelaySupervisorExitedReason is the start failure when the supervisor
// exits before the relay's first status.
const errRelaySupervisorExitedReason = "the relay supervisor exited before the relay wrote its first status"

// lockRelaySupervisor takes the instance's launch lock without waiting.
func lockRelaySupervisor(instance *ProfileStore) (*os.File, error) {
	if err := os.MkdirAll(instance.dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(instance.dir, relaySupervisorLockFileName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errRelaySupervisorLocked
		}
		return nil, err
	}
	return f, nil
}

// inheritedRelaySupervisorLock returns the launch lock `relay start` passed
// down, when the descriptor it names is this instance's lock file. The
// descriptor is marked close-on-exec so the launcher does not inherit it.
func inheritedRelaySupervisorLock(instance *ProfileStore) *os.File {
	raw := os.Getenv(relaySupervisorLockFDEnv)
	if raw == "" {
		return nil
	}
	_ = os.Unsetenv(relaySupervisorLockFDEnv)
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < 3 {
		return nil
	}
	f := os.NewFile(uintptr(fd), relaySupervisorLockFileName)
	if f == nil {
		return nil
	}
	held, err := f.Stat()
	want, werr := os.Stat(filepath.Join(instance.dir, relaySupervisorLockFileName))
	if err != nil || werr != nil || !os.SameFile(held, want) {
		_ = f.Close()
		return nil
	}
	syscall.CloseOnExec(fd)
	// Same open file description as the parent's lock: this succeeds at once
	// and confirms the lock is still held.
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil
	}
	return f
}

// relaySupervisorState is the supervisor half of the status; nil when there
// is no record.
func relaySupervisorState(ctx context.Context, instance *ProfileStore) *RelaySupervisorV1 {
	rec, err := readRelaySupervisor(instance)
	if err != nil || rec == nil {
		return nil
	}
	state := RelaySupervisorDead
	if relaySupervisorMayBeAlive(ctx, rec) {
		state = RelaySupervisorRunning
	}
	return &RelaySupervisorV1{PID: rec.PID, State: state}
}

// withSupervisor reports a dead supervisor instead of a healthy relay. A live
// relay whose supervisor died runs without its credential re-staging and
// cleanup, so it is an error; a stopped one (after a crash or a reboot) is
// stopped, with the reason saying why.
func withSupervisor(ctx context.Context, status RelayStatusV1, instance *ProfileStore) RelayStatusV1 {
	sup := relaySupervisorState(ctx, instance)
	status.Supervisor = sup
	if sup == nil || sup.State != RelaySupervisorDead {
		if sup != nil && status.State == RelayStateStopped {
			status.ImagePull = relayImagePull(instance)
		}
		return status
	}
	if status.State != RelayStateStopped {
		status.State = RelayStateError
	}
	status.Reason = "supervisor_dead"
	return status
}

// SuperviseRelay runs launcher as the relay's supervisor and returns when it
// exits. While it runs, the instance directory records this process and the
// launcher; a signal on stop is passed to the launcher's whole process group,
// so the launcher's own cleanup (stopping the container, deleting its staging
// dirs, syncing credentials back) runs before the supervisor exits. After a
// signal it waits for that whole group, not only the launcher process: `just`
// dies of SIGTERM at once while its recipe is still removing the container
// (#28179).
func SuperviseRelay(ctx context.Context, instance *ProfileStore, launcher *exec.Cmd, stop <-chan os.Signal) error {
	// Claim the instance before launching anything: the lock makes a second
	// supervisor fail here deterministically instead of racing the record.
	lock := inheritedRelaySupervisorLock(instance)
	if lock == nil {
		var err error
		if lock, err = lockRelaySupervisor(instance); errors.Is(err, errRelaySupervisorLocked) {
			return fmt.Errorf("relay already has a supervisor")
		} else if err != nil {
			return fmt.Errorf("record relay supervisor: %w", err)
		}
	}
	defer func() { _ = lock.Close() }()
	if live, _ := readRelaySupervisor(instance); live != nil && live.PID != os.Getpid() && relaySupervisorMayBeAlive(ctx, live) {
		return fmt.Errorf("relay already has a supervisor (pid %d)", live.PID)
	}
	self := os.Getpid()
	rec := relaySupervisorRecord{PID: self, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if len(os.Args) == 4 && os.Args[1] == "relay" && os.Args[2] == "supervise" {
		rec.Name, rec.Executable = os.Args[3], os.Args[0]
	}
	if err := writeRelaySupervisor(instance, rec); err != nil {
		return fmt.Errorf("record relay supervisor: %w", err)
	}
	launcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := launcher.Start(); err != nil {
		removeRelaySupervisor(instance, self)
		return fmt.Errorf("start relay launcher: %w", err)
	}
	rec.LauncherPID = launcher.Process.Pid
	if err := writeRelaySupervisor(instance, rec); err != nil {
		_ = syscall.Kill(-launcher.Process.Pid, syscall.SIGTERM)
		_ = launcher.Wait()
		removeRelaySupervisor(instance, self)
		return fmt.Errorf("record relay supervisor: %w", err)
	}
	defer removeRelaySupervisor(instance, self)
	done := make(chan error, 1)
	go func() { done <- launcher.Wait() }()
	signalled := false
	for {
		select {
		case err := <-done:
			if signalled {
				waitLauncherGroupExit(ctx, launcher.Process.Pid)
			}
			return err
		case sig := <-stop:
			s, ok := sig.(syscall.Signal)
			if !ok {
				s = syscall.SIGTERM
			}
			signalled = true
			_ = syscall.Kill(-launcher.Process.Pid, s)
		}
	}
}

// waitLauncherGroupExit waits until no process is left in the launcher's
// process group, for at most relaySupervisorGrace; `relay stop` kills the
// group when its own grace, which started earlier, runs out.
func waitLauncherGroupExit(ctx context.Context, pgid int) {
	deadline := time.Now().Add(relaySupervisorGrace)
	for syscall.Kill(-pgid, 0) == nil && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(relayStopPoll):
		}
	}
}

// StopRelaySupervisor ends a live supervisor and waits for it: SIGTERM, which
// it passes to its launcher, then SIGKILL to both after relaySupervisorGrace.
// A record left by a dead supervisor is removed. It reports whether a live
// supervisor was stopped.
func StopRelaySupervisor(ctx context.Context, instance *ProfileStore) (bool, error) {
	rec, err := readRelaySupervisor(instance)
	if err == nil && rec == nil {
		rec, err = awaitStartingRelaySupervisor(ctx, instance)
	}
	if err != nil || rec == nil {
		return false, err
	}
	switch probeRelaySupervisor(ctx, rec) {
	case relaySupervisorGone:
		_ = os.Remove(instance.RelaySupervisorPath())
		return false, nil
	case relaySupervisorUnknown:
		// Cannot tell it is still the supervisor: leave it and its record
		// alone, as stopNativeRelay does, and stop the relay by its PID record.
		return false, nil
	}
	if err := signalRelayPID(rec.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return false, fmt.Errorf("stop relay supervisor pid %d: %w", rec.PID, err)
	}
	if !waitRelayExit(ctx, rec.PID, relaySupervisorGrace) {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		// A stop that read the record before the launcher started has no
		// launcher PID; the supervisor may have recorded one since.
		launcherPID := rec.LauncherPID
		if now, err := readRelaySupervisor(instance); err == nil && now != nil && now.PID == rec.PID && now.LauncherPID > 0 {
			launcherPID = now.LauncherPID
		}
		if launcherPID > 0 {
			_ = signalRelayPID(-launcherPID, syscall.SIGKILL)
		}
		if err := signalRelayPID(rec.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return true, fmt.Errorf("kill relay supervisor pid %d: %w", rec.PID, err)
		}
		if !waitRelayExit(ctx, rec.PID, relayStopGrace) {
			return true, fmt.Errorf("relay supervisor pid %d did not exit", rec.PID)
		}
	}
	removeRelaySupervisor(instance, rec.PID)
	return true, nil
}

// awaitStartingRelaySupervisor covers a stop that lands after `relay start`
// took the launch lock but before its supervisor recorded itself: it waits,
// up to relaySupervisorRecordWait, for the record. It returns nil when the
// lock is free and there is no record, so nothing is starting.
func awaitStartingRelaySupervisor(ctx context.Context, instance *ProfileStore) (*relaySupervisorRecord, error) {
	// No lock file means no start ever ran here; do not create one (or the
	// instance directory) just to probe it.
	if _, err := os.Stat(filepath.Join(instance.dir, relaySupervisorLockFileName)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	deadline := time.Now().Add(relaySupervisorRecordWait)
	for {
		lock, err := lockRelaySupervisor(instance)
		if err == nil {
			_ = lock.Close()
			return readRelaySupervisor(instance)
		}
		if !errors.Is(err, errRelaySupervisorLocked) {
			return nil, fmt.Errorf("check relay launch lock: %w", err)
		}
		if rec, err := readRelaySupervisor(instance); err != nil || rec != nil {
			return rec, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("relay is still starting: its launch lock is held but no supervisor recorded itself within %s", relaySupervisorRecordWait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(relayStopPoll):
		}
	}
}

// ErrRelayLauncherMissing means `relay start` found no launcher to run.
var ErrRelayLauncherMissing = errors.New("no relay launcher found")

// ResolveRelayLauncher finds the Justfile whose contribute-hive-instance
// recipe launches a relay: $HIVE_JUSTFILE, else the nearest Justfile above
// dir that has the recipe. An empty path with a nil error means none
// resolved, and the supervisor launches the relay with its built-in
// checkout-free launcher instead (#24866): `hivectl relay launch`, which
// needs no checkout, no just and no node. An explicit $HIVE_JUSTFILE that
// does not resolve is still an error — the operator named it.
func ResolveRelayLauncher(dir string) (string, error) {
	if path := os.Getenv(RelayLauncherEnv); path != "" {
		if !hasLaunchRecipe(path) {
			return "", fmt.Errorf("%w: %s=%s has no contribute-hive-instance recipe", ErrRelayLauncherMissing, RelayLauncherEnv, path)
		}
		return filepath.Abs(path)
	}
	for d := dir; ; {
		for _, name := range []string{"Justfile", "justfile"} {
			if path := filepath.Join(d, name); hasLaunchRecipe(path) {
				return path, nil
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return "", nil
}

func hasLaunchRecipe(path string) bool {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- operator-chosen Justfile, only read
	return err == nil && strings.Contains(string(data), "\ncontribute-hive-instance ")
}

// RelayStartOptions says which relay `relay start` launches and how.
type RelayStartOptions struct {
	Name     string
	Hive     string
	Instance *ProfileStore
	// Executable is the hivectl that runs `relay supervise`.
	Executable string
	// Launcher is the Justfile the supervisor launches the relay from; empty
	// means the built-in checkout-free launcher (#24866).
	Launcher string
	// QuotaReserve is this run's reserve percentage; empty keeps the saved one.
	QuotaReserve string
	// Memory is this run's container memory limit, such as 6g or none; empty
	// keeps HIVE_CONTAINER_MEMORY.
	Memory string
	// QuotaGuard is this run's quota guard mode: ask, pause or off; empty
	// keeps HIVE_CONTRIBUTOR_QUOTA_GUARD.
	QuotaGuard string
	// Wait bounds how long start waits for the relay's first status.
	Wait time.Duration
	// lock is the held launch lock the supervisor inherits.
	lock *os.File
}

// RelayStartError is a start that did not reach a first status. Log names the
// supervisor's log; Tail is its last lines.
type RelayStartError struct {
	Reason string
	Log    string
	Tail   string
}

func (e *RelayStartError) Error() string {
	msg := e.Reason + "; see " + e.Log
	if e.Tail != "" {
		msg += "\n" + e.Tail
	}
	return msg
}

// StartRelayInstance starts the relay under a detached supervisor and returns
// its status once the relay has written its first status file. It reports
// whether it started anything: a relay that is already running, or already
// starting under a live supervisor, is waited for and reported unchanged.
func StartRelayInstance(ctx context.Context, opts RelayStartOptions) (RelayStatusV1, bool, error) {
	status := func() RelayStatusV1 { return InstanceRelayStatus(ctx, opts.Name, opts.Hive, opts.Instance) }
	if live, err := RunningContributor(ctx, opts.Instance); err != nil {
		return status(), false, err
	} else if live != nil {
		return status(), false, nil
	}
	rec, err := readRelaySupervisor(opts.Instance)
	if err != nil {
		return status(), false, err
	}
	if relaySupervisorMayBeAlive(ctx, rec) {
		return waitRelayStarted(ctx, opts, nil, false)
	}
	// Hold the launch lock from here until the supervisor has it: a second
	// `relay start` in this window finds it held and waits for this start
	// instead of truncating its log and launching the same instance again.
	lock, err := lockRelaySupervisor(opts.Instance)
	if errors.Is(err, errRelaySupervisorLocked) {
		return waitRelayStarted(ctx, opts, nil, false)
	} else if err != nil {
		return status(), false, fmt.Errorf("lock relay instance: %w", err)
	}
	defer func() { _ = lock.Close() }()
	if rec != nil {
		_ = os.Remove(opts.Instance.RelaySupervisorPath())
	}
	if opts.QuotaReserve != "" {
		if err := (QuotaReserve{MinRemainingPct: opts.QuotaReserve}).Validate(); err != nil {
			return status(), false, err
		}
	}
	// A previous run's status file must not read as this run's first status.
	_ = os.Remove(filepath.Join(opts.Instance.dir, "relay-status.json"))
	opts.lock = lock
	exited, err := spawnRelaySupervisor(opts)
	if err != nil {
		return status(), false, err
	}
	// The supervisor now holds the lock through the inherited descriptor;
	// closing ours leaves it held for the supervisor's run.
	_ = lock.Close()
	return waitRelayStarted(ctx, opts, exited, true)
}

// waitRelayStarted polls until the relay's status file belongs to a live
// relay, the supervisor exits, or opts.Wait runs out.
func waitRelayStarted(ctx context.Context, opts RelayStartOptions, exited <-chan error, started bool) (RelayStatusV1, bool, error) {
	wait := opts.Wait
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	logPath := opts.Instance.RelayLaunchLogPath()
	for {
		status := InstanceRelayStatus(ctx, opts.Name, opts.Hive, opts.Instance)
		if status.Supervisor != nil && status.Supervisor.State == RelaySupervisorDead {
			return status, started, &RelayStartError{Reason: "the relay supervisor died", Log: logPath, Tail: logTail(logPath, 20)}
		}
		if relayHasStarted(status) {
			return status, started, nil
		}
		if exited == nil && status.Supervisor == nil {
			lock, err := lockRelaySupervisor(opts.Instance)
			if err == nil {
				_ = lock.Close()
				return status, started, &RelayStartError{Reason: errRelaySupervisorExitedReason, Log: logPath, Tail: logTail(logPath, 20)}
			}
			if !errors.Is(err, errRelaySupervisorLocked) {
				return status, started, fmt.Errorf("check relay launch lock: %w", err)
			}
		}
		select {
		case err := <-exited:
			reason := errRelaySupervisorExitedReason
			if err != nil {
				reason += " (" + err.Error() + ")"
			}
			return status, started, &RelayStartError{Reason: reason, Log: logPath, Tail: logTail(logPath, 20)}
		case <-deadline.C:
			return status, started, &RelayStartError{Reason: fmt.Sprintf("the relay wrote no status within %s; its supervisor is still starting it", wait), Log: logPath, Tail: logTail(logPath, 20)}
		case <-ctx.Done():
			return status, started, ctx.Err()
		case <-time.After(relayStartPoll):
		}
	}
}

// relayHasStarted is true once the status file is the live relay's own.
func relayHasStarted(s RelayStatusV1) bool {
	switch s.State {
	case RelayStateStopped:
		return false
	case RelayStateError:
		switch s.Reason {
		case "status_unavailable", "status_stale", "status_unreadable", "pid_record_unreadable":
			return false
		}
	}
	return true
}

// startSupervisorProcess runs `hivectl relay supervise <name>` in its own
// session with its output in the instance's launch log. The channel receives
// its exit, so a start that fails early is reported rather than waited out.
func startSupervisorProcess(opts RelayStartOptions) (<-chan error, error) {
	if err := os.MkdirAll(opts.Instance.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create relay instance dir: %w", err)
	}
	logFile, err := os.OpenFile(opts.Instance.RelayLaunchLogPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open relay launch log: %w", err)
	}
	defer func() { _ = logFile.Close() }()
	args := []string{"relay", "supervise", opts.Name}
	// Fixed argv, no shell: the executable is this hivectl and the name passed
	// ValidateRelayName or names a saved hive.
	cmd := exec.Command(opts.Executable, args...) // #nosec G204 -- this binary, validated relay name
	cmd.Env = append(os.Environ(), "HIVECTL="+opts.Executable)
	if opts.Launcher != "" {
		cmd.Env = append(cmd.Env, RelayLauncherEnv+"="+opts.Launcher)
	} else {
		// No Justfile resolved: the supervisor runs the built-in
		// checkout-free launcher (#24866). Pinned here, so supervise (which
		// re-resolves from its own working directory) launches the same way
		// start decided.
		cmd.Env = append(cmd.Env, RelayLauncherBuiltinEnv+"=builtin")
	}
	if opts.QuotaReserve != "" {
		cmd.Env = append(cmd.Env, RelayQuotaReserveEnv+"="+opts.QuotaReserve)
	}
	if opts.Memory != "" {
		// The last value wins over the one in this process's environment.
		cmd.Env = append(cmd.Env, "HIVE_CONTAINER_MEMORY="+opts.Memory)
	}
	if opts.QuotaGuard != "" {
		cmd.Env = append(cmd.Env, "HIVE_CONTRIBUTOR_QUOTA_GUARD="+opts.QuotaGuard)
	}
	if opts.lock != nil {
		// ExtraFiles[0] is descriptor 3 in the supervisor.
		cmd.ExtraFiles = []*os.File{opts.lock}
		cmd.Env = append(cmd.Env, relaySupervisorLockFDEnv+"=3")
	}
	if opts.Launcher != "" {
		cmd.Dir = filepath.Dir(opts.Launcher)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start relay supervisor: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}

// logTail returns the last n lines of path, or "" when it cannot be read.
func logTail(path string, n int) string {
	f, err := os.Open(path) // #nosec G304 -- the instance's own launch log
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	const maxRead = 64 << 10
	if info, err := f.Stat(); err == nil && info.Size() > maxRead {
		_, _ = f.Seek(info.Size()-maxRead, io.SeekStart)
	}
	data, _ := io.ReadAll(f)
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
