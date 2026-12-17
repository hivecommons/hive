package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

var (
	readRelayPIDFile = os.ReadFile
	runRelayCommand  = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	signalRelayPID = syscall.Kill
)

// RelaySwitchResult describes whether a running contributor relay was found
// and signaled to reload the generated contributor.env projection.
type RelaySwitchResult struct {
	Running bool
	Target  string
}

// ContributorRelay is the existing relay PID record, shared by profile switching
// and the contributor watch view. New fields remain optional for older relays.
type ContributorRelay struct {
	PID              int    `json:"pid"`
	StartedAt        string `json:"started_at,omitempty"`
	EnvFile          string `json:"env_file,omitempty"`
	ContainerRuntime string `json:"container_runtime,omitempty"`
	ContainerName    string `json:"container_name,omitempty"`
	TmuxSession      string `json:"tmux_session,omitempty"`
	Mode             string `json:"mode,omitempty"`
	LogFile          string `json:"log_file,omitempty"`
	// IsolationClass is the launcher's isolation signal ("microvm-krun" for krun),
	// kept on headless records, whose Mode is "headless".
	IsolationClass string `json:"isolation_class,omitempty"`
	// AgentSession is a native relay's tmux session, ended with it on stop.
	AgentSession string `json:"agent_session,omitempty"`
}

type relayPIDFile = ContributorRelay

// RunningContributor reads the pid records in this profile's config dir (the
// default one plus every per-instance record) and returns the first LIVE relay,
// checking liveness in the correct namespace (container PIDs are not host PIDs).
// It never starts work.
func RunningContributor(ctx context.Context, store *ProfileStore) (*ContributorRelay, error) {
	for _, path := range store.RelayPIDPaths() {
		r, err := runningContributorAt(ctx, path)
		if err != nil {
			return nil, err
		}
		if r != nil {
			return r, nil
		}
	}
	return nil, nil
}

// runningContributorAt reads one pid record and reports whether its relay is
// live. A missing record is (nil, nil).
func runningContributorAt(ctx context.Context, path string) (*ContributorRelay, error) {
	data, err := readRelayPIDFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r ContributorRelay
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse contributor PID record: %w", err)
	}
	if r.ContainerName != "" {
		if r.ContainerRuntime == "" {
			r.ContainerRuntime = "docker"
		}
		if r.ContainerRuntime != "docker" && r.ContainerRuntime != "podman" {
			return nil, fmt.Errorf("unsupported contributor runtime %q", r.ContainerRuntime)
		}
		out, err := runRelayCommand(ctx, r.ContainerRuntime, "inspect", "-f", "{{.State.Running}}", r.ContainerName)
		if err != nil || strings.TrimSpace(string(out)) != "true" {
			return nil, nil
		}
	} else if r.PID <= 0 || signalRelayPID(r.PID, 0) != nil {
		return nil, nil
	}
	return &r, nil
}

// recordPathFor returns the record file that names r. With per-instance records
// one config dir can hold several, so the caller must remove the record it
// actually read rather than the default filename. A record that names the same
// PID, start time and container wins; with none matching, the default path is
// the answer (the pre-#24315 shape).
func (s *ProfileStore) recordPathFor(r *ContributorRelay) string {
	for _, path := range s.RelayPIDPaths() {
		data, err := readRelayPIDFile(path)
		if err != nil {
			continue
		}
		var candidate ContributorRelay
		if json.Unmarshal(data, &candidate) != nil {
			continue
		}
		if candidate.PID == r.PID && candidate.StartedAt == r.StartedAt && candidate.ContainerName == r.ContainerName {
			return path
		}
	}
	return s.RelayPIDPath()
}

// ErrLocalStopUnsupported reports that `just contribute-stop` does not stop a
// local (non-container) contributor: it prints "Not running." and the viewer
// reports the same without signaling. Stopping a
// local relay is Ctrl-C in the launch terminal (#13357).
var ErrLocalStopUnsupported = errors.New("Not running. (just contribute-stop does not stop a local contributor; press Ctrl-C in the terminal running just contribute-hive)")

// StopContributor does what `just contribute-stop` does for the recorded
// contributor only, never unrelated containers: a container is stopped with
// its recorded runtime; a krun container (whose stop signal never reaches the
// guest) is then removed and its relay PID record dropped; a local relay is
// left alone, as contribute-stop leaves it.
func StopContributor(ctx context.Context, store *ProfileStore, r ContributorRelay) error {
	if r.ContainerName == "" {
		return ErrLocalStopUnsupported
	}
	if r.ContainerRuntime != "docker" && r.ContainerRuntime != "podman" {
		return fmt.Errorf("unsupported contributor runtime")
	}
	krun := r.Mode == "krun" || r.IsolationClass == "microvm-krun"
	out, err := runRelayCommand(ctx, r.ContainerRuntime, "stop", r.ContainerName)
	if err != nil && !krun {
		return fmt.Errorf("stop contributor: %w: %s", err, out)
	}
	if !krun {
		return nil
	}
	if out, err := runRelayCommand(ctx, r.ContainerRuntime, "rm", "-f", r.ContainerName); err != nil {
		return fmt.Errorf("remove krun contributor: %w: %s", err, out)
	}
	if err := os.Remove(store.recordPathFor(&r)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove relay PID record: %w", err)
	}
	return nil
}

// SignalRunningRelay asks every live relay recorded in this profile's config dir
// (the default record plus every per-instance record) to reload its projection.
// Native relays get SIGUSR1 directly; container-mode relays are signaled through
// docker/podman using the recorded container name. Missing or stale pid files
// are skipped without error, and so is a record that cannot be read or parsed:
// one bad record must not stop the reload signal reaching the other live
// instances (the same tolerance recordPathFor already applies). Running reports
// whether at least one relay was signaled.
//
// A skipped record is a WARNING, not a failure, whenever at least one live
// relay was signaled: the profile change committed and those instances did
// reload, so callers must not report the action as failed — the skip is
// appended to Target instead, where every caller that names the signaled
// relays shows it. The skip is returned as an error only when nothing was
// signaled, because then it is the reason nothing reloaded.
func SignalRunningRelay(ctx context.Context, store *ProfileStore) (RelaySwitchResult, error) {
	var targets []string
	var skipped []string
	for _, path := range store.RelayPIDPaths() {
		got, err := signalRelayAt(ctx, store, path)
		if err != nil {
			skipped = append(skipped, err.Error())
			continue
		}
		if got.Running && got.Target != "" {
			targets = append(targets, got.Target)
		}
	}
	var result RelaySwitchResult
	if len(targets) > 0 {
		result = RelaySwitchResult{Running: true, Target: strings.Join(targets, ", ")}
	}
	if len(skipped) == 0 {
		return result, nil
	}
	if result.Running {
		result.Target = fmt.Sprintf("%s; skipped %d unreadable relay pid record(s): %s", result.Target, len(skipped), strings.Join(skipped, "; "))
		return result, nil
	}
	return result, fmt.Errorf("skipped %d unreadable relay pid record(s): %s", len(skipped), strings.Join(skipped, "; "))
}

// signalRelayAt signals the one relay recorded at path. A missing or stale
// record reports Running=false without error.
func signalRelayAt(ctx context.Context, store *ProfileStore, path string) (RelaySwitchResult, error) {
	data, err := readRelayPIDFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return RelaySwitchResult{}, nil
	}
	if err != nil {
		return RelaySwitchResult{}, fmt.Errorf("read relay pid file %s: %w", path, err)
	}
	var pidFile relayPIDFile
	if err := json.Unmarshal(data, &pidFile); err != nil {
		return RelaySwitchResult{}, fmt.Errorf("parse relay pid file %s: %w", path, err)
	}
	if pidFile.ContainerName != "" {
		runtime := strings.TrimSpace(pidFile.ContainerRuntime)
		if runtime == "" {
			runtime = "docker"
		}
		// krun (#12199) runs only under podman, and the reload signal does not
		// reach a relay inside a krun guest. An inspect failure is not fatal:
		// the kill below reports a missing container with its own output.
		if runtime == "podman" {
			if out, err := runRelayCommand(ctx, runtime, "inspect", "--format", "{{.OCIRuntime}}", pidFile.ContainerName); err == nil && strings.TrimSpace(string(out)) == "krun" {
				return RelaySwitchResult{}, fmt.Errorf("relay controls are not supported under krun: podman container %s runs in a krun microVM, where the reload signal cannot reach the relay; restart it with just contribute-hive instead", pidFile.ContainerName)
			}
		}
		if out, err := runRelayCommand(ctx, runtime, "kill", "--signal", "USR1", pidFile.ContainerName); err != nil {
			if len(out) > 0 {
				return RelaySwitchResult{}, fmt.Errorf("signal relay container %s with %s: %w: %s", pidFile.ContainerName, runtime, err, strings.TrimSpace(string(out)))
			}
			return RelaySwitchResult{}, fmt.Errorf("signal relay container %s with %s: %w", pidFile.ContainerName, runtime, err)
		}
		return RelaySwitchResult{Running: true, Target: fmt.Sprintf("%s container %s", runtime, pidFile.ContainerName)}, nil
	}
	if pidFile.PID <= 0 {
		return RelaySwitchResult{}, fmt.Errorf("relay pid file %s has invalid pid %s", path, strconv.Itoa(pidFile.PID))
	}
	if err := signalRelayPID(pidFile.PID, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return RelaySwitchResult{}, nil
		}
		return RelaySwitchResult{}, fmt.Errorf("check relay pid %d from %s: %w", pidFile.PID, path, err)
	}
	if err := signalRelayPID(pidFile.PID, syscall.SIGUSR1); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return RelaySwitchResult{}, nil
		}
		return RelaySwitchResult{}, fmt.Errorf("signal relay pid %d from %s: %w", pidFile.PID, path, err)
	}
	return RelaySwitchResult{Running: true, Target: fmt.Sprintf("pid %d", pidFile.PID)}, nil
}
