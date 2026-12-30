package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux/agent/tmux"
)

// Relay lifecycle without a hive checkout (#24535).
//
// `hivectl relay status` and `hivectl relay stop` read and end a saved relay
// through the files it already keeps in its instance directory — the PID
// record and relay-status.json — and the container runtime that record names.
// Nothing here needs the Justfile or a source checkout.

// RelayStatusSchemaV1 names the versioned status object. Readers must ignore
// fields they do not know; fields are only ever added within a major version.
const RelayStatusSchemaV1 = "hive.relay.status/v1"

// Relay states.
const (
	RelayStateWorking  = "working"
	RelayStateIdle     = "idle"
	RelayStateDraining = "draining"
	// RelayStatePaused is a relay `hivectl relay pause` holds: its task's
	// agent is frozen, or it holds no task, and it takes no new work.
	RelayStatePaused  = "paused"
	RelayStateHeld    = "held"
	RelayStateStopped = "stopped"
	RelayStateError   = "error"
)

// RelayStatusV1 is the machine-readable, credential-free status of one relay.
type RelayStatusV1 struct {
	Schema string `json:"schema" yaml:"schema"`
	Name   string `json:"name" yaml:"name"`
	Hive   string `json:"hive,omitempty" yaml:"hive,omitempty"`
	State  string `json:"state" yaml:"state"`
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
	// DrainRequestedBy names who asked a draining or drained relay to take no
	// more work (#28143): "hivectl-start-count" when an earlier
	// `relay start --count` did, "launcher-auto-update" when the launcher's
	// image update did, and empty when a person's `relay drain` did or the
	// asker is unknown. Present only while Reason is "drained" or
	// "drain_requested".
	DrainRequestedBy string `json:"drain_requested_by,omitempty" yaml:"drain_requested_by,omitempty"`
	// Login names the expired sign-in ("ai_tool" or "github") while Reason is
	// "login_expired" (#24538).
	Login     string            `json:"login,omitempty" yaml:"login,omitempty"`
	Isolation *RelayIsolationV1 `json:"isolation,omitempty" yaml:"isolation,omitempty"`
	Task      *RelayTaskV1      `json:"task" yaml:"task"`
	// Quota is the reading the relay's quota guard decides on (#24846 H6).
	// Absent when the relay predates it.
	Quota *RelayQuotaV1 `json:"quota,omitempty" yaml:"quota,omitempty"`
	// Budget is the relay's declared budget kind, cap and this month's
	// estimated spend (#25051 H20). Absent when none is declared.
	Budget *RelayBudgetV1 `json:"budget,omitempty" yaml:"budget,omitempty"`
	// HandBack is the relay's last `hivectl relay hand-back`, while that
	// request stands.
	HandBack *RelayHandBackV1 `json:"hand_back,omitempty" yaml:"hand_back,omitempty"`
	// Batch is the relay's task cap (HIVE_MAX_NEW_TASKS, HIVE_FIX_ONLY) and
	// how much of it is used (#24846 H21). Absent when the relay has no cap.
	Batch *RelayBatchV1 `json:"batch,omitempty" yaml:"batch,omitempty"`
	// Hives lists each hive the relay serves with the longest it holds a
	// paused task for this relay (#24846 H12).
	Hives []RelayHiveV1 `json:"hives,omitempty" yaml:"hives,omitempty"`
	// Tasks lists every task the relay holds, keyed by id: the primary task or
	// the relay's own review round, and each parallel fix session (#24846 H13).
	// Task stays the primary.
	Tasks []RelayHeldTaskV1 `json:"tasks,omitempty" yaml:"tasks,omitempty"`
	// Intake is set while the relay takes no new tasks, rework included, from
	// every hive or from the named ones (#24846 H9).
	Intake *RelayIntakeV1 `json:"intake,omitempty" yaml:"intake,omitempty"`
	// UpdatedAt is when the relay last wrote its status file, when known.
	UpdatedAt string `json:"updated_at,omitempty" yaml:"updated_at,omitempty"`
	// Supervisor is the `hivectl relay supervise` process of a relay started
	// with `hivectl relay start` (#24866); absent for any other launch.
	Supervisor *RelaySupervisorV1 `json:"supervisor,omitempty" yaml:"supervisor,omitempty"`
	// ImagePull is set while a relay that has not started yet waits for its
	// contributor image to be pulled.
	ImagePull *RelayImagePullV1 `json:"image_pull,omitempty" yaml:"image_pull,omitempty"`
	// AutoUpdate reports the relay's saved launcher auto-update choice
	// (#28142): true keeps its contributor image current. A relay with no
	// saved choice reports false; the launching environment's
	// HIVE_RELAY_AUTO_UPDATE still governs that relay's next start.
	AutoUpdate bool `json:"auto_update" yaml:"auto_update"`
}

// RelayIsolationV1 says how the relay runs: "docker", "podman" or "native",
// and the launcher's mode ("krun", "headless", ...) when it recorded one.
type RelayIsolationV1 struct {
	Runtime string `json:"runtime" yaml:"runtime"`
	Mode    string `json:"mode,omitempty" yaml:"mode,omitempty"`
}

// RelayQuotaV1 is the quota reading behind a relay's holds. Source is
// "automatic", "file" or "unprovisioned"; the percentages are null while there
// is no fresh reading.
type RelayQuotaV1 struct {
	Source         string   `json:"source" yaml:"source"`
	LeftPercent    *float64 `json:"left_percent" yaml:"left_percent"`
	ReservePercent *float64 `json:"reserve_percent" yaml:"reserve_percent"`
	// State is the reading's own state: "available", "unknown", "stale" or
	// "unprovisioned". Cause says why LeftPercent is null and is empty when it
	// is a number. Both are empty for a relay that predates them.
	State string `json:"state,omitempty" yaml:"state,omitempty"`
	Cause string `json:"cause,omitempty" yaml:"cause,omitempty"`
}

// RelayTaskV1 is the task the relay currently holds.
type RelayTaskV1 struct {
	ID        string `json:"id,omitempty" yaml:"id,omitempty"`
	Repo      string `json:"repo,omitempty" yaml:"repo,omitempty"`
	Number    *int   `json:"number,omitempty" yaml:"number,omitempty"`
	StartedAt string `json:"started_at,omitempty" yaml:"started_at,omitempty"`
	// PausedAt is when the relay froze the task's agent; HoldDeadline is when
	// the hive releases a task paused that long, when the hive said.
	PausedAt     string `json:"paused_at,omitempty" yaml:"paused_at,omitempty"`
	HoldDeadline string `json:"hold_deadline,omitempty" yaml:"hold_deadline,omitempty"`
}

// RelayHeldTaskV1 is one row of the relay's task table. Role is "primary",
// "parallel_fix" or "review_round" (the relay's own review of its open pull
// requests, with no Hive, Repo or Number); State is "running" or "paused".
type RelayHeldTaskV1 struct {
	ID           string `json:"id" yaml:"id"`
	Role         string `json:"role" yaml:"role"`
	Hive         string `json:"hive,omitempty" yaml:"hive,omitempty"`
	Repo         string `json:"repo,omitempty" yaml:"repo,omitempty"`
	Number       *int   `json:"number,omitempty" yaml:"number,omitempty"`
	StartedAt    string `json:"started_at,omitempty" yaml:"started_at,omitempty"`
	State        string `json:"state" yaml:"state"`
	PausedAt     string `json:"paused_at,omitempty" yaml:"paused_at,omitempty"`
	HoldDeadline string `json:"hold_deadline,omitempty" yaml:"hold_deadline,omitempty"`
}

// RelayHiveV1 is one hive a relay serves. PauseMaxHoldS is the hive's
// advertised maximum hold of a paused task in seconds; 0 means the hive
// refuses pauses (or is not connected), so a pause would be refused.
type RelayHiveV1 struct {
	Hive          string `json:"hive" yaml:"hive"`
	PauseMaxHoldS int    `json:"pause_max_hold_s" yaml:"pause_max_hold_s"`
}

// RelayHandBackV1 is where a hand-back stands: "sent" (the relay released the
// task and stopped its agent; the hub has not answered yet), "released" (the
// hub acknowledged), "no_task" (there was nothing to hand back) or
// "unsupported" (the hub is not connected or does not take the frame).
type RelayHandBackV1 struct {
	TaskID     string `json:"task_id,omitempty" yaml:"task_id,omitempty"`
	State      string `json:"state" yaml:"state"`
	ReleasedAt string `json:"released_at,omitempty" yaml:"released_at,omitempty"`
}

// RelayBatchV1 is a relay's task cap. MaxNewTasks is HIVE_MAX_NEW_TASKS (0
// when only HIVE_FIX_ONLY is set); EffectiveMaxNewTasks adds the permits
// granted since the relay started. FixOnly is true while the relay asks for no
// new work.
type RelayBatchV1 struct {
	MaxNewTasks          int  `json:"max_new_tasks" yaml:"max_new_tasks"`
	EffectiveMaxNewTasks int  `json:"effective_max_new_tasks" yaml:"effective_max_new_tasks"`
	NewTasks             int  `json:"new_tasks" yaml:"new_tasks"`
	Permits              int  `json:"permits" yaml:"permits"`
	FixOnly              bool `json:"fix_only" yaml:"fix_only"`
}

// relayStatusSnapshot is the subset of relay-status.json the v1 projection
// reads. Unlike LoadRelayStatus it is lenient: a relay newer than this hivectl
// may add readiness values or fields, and status must still answer.
type relayStatusSnapshot struct {
	PID           int    `json:"pid"`
	StartedAt     string `json:"started_at"`
	Subscriptions []struct {
		Hive          string `json:"hive"`
		Readiness     string `json:"readiness"`
		PauseMaxHoldS *int   `json:"pause_max_hold_s"`
	} `json:"subscriptions"`
	CurrentTask *struct {
		Repository   *string `json:"repository"`
		TaskID       *string `json:"task_id"`
		Issue        *int    `json:"issue"`
		StartedAt    string  `json:"started_at"`
		Draining     bool    `json:"draining"`
		PausedAt     *string `json:"paused_at"`
		HoldDeadline *string `json:"hold_deadline"`
	} `json:"current_task"`
	Tasks []struct {
		ID           string  `json:"task_id"`
		Role         string  `json:"role"`
		Hive         *string `json:"hive"`
		Repository   *string `json:"repository"`
		Issue        *int    `json:"issue"`
		StartedAt    string  `json:"started_at"`
		State        string  `json:"state"`
		PausedAt     *string `json:"paused_at"`
		HoldDeadline *string `json:"hold_deadline"`
	} `json:"tasks"`
	Quota *RelayQuotaV1 `json:"quota"`
	// QuotaHoldReason is the relay's own name for why its quota guard holds,
	// e.g. "quota_unmeasurable" when no reading is available.
	QuotaHoldReason *string `json:"quota_hold_reason"`
	// LoginHold is set while an expired login holds the relay.
	LoginHold *struct {
		Reason string `json:"reason"`
		Login  string `json:"login"`
	} `json:"login_hold"`
	IdleReason *string `json:"idle_reason"`
	CLIReason  *string `json:"cli_reason"`
	// Drain is true while the relay honours a `hivectl relay drain` request.
	Drain bool `json:"drain"`
	// Control is the directive the relay honours ("drain", "pause",
	// "hand_back"); relays older than pause do not write it.
	Control *string `json:"control"`
	// Batch is the relay's task cap; permit_id names the last permit it took.
	Batch *struct {
		MaxNewTasks          int     `json:"max_new_tasks"`
		EffectiveMaxNewTasks int     `json:"effective_max_new_tasks"`
		NewTasks             int     `json:"new_tasks"`
		Permits              int     `json:"permits"`
		PermitID             *string `json:"permit_id"`
		FixOnly              bool    `json:"fix_only"`
	} `json:"batch"`
	// Intake is the runtime no-new-tasks state; ID names the last request taken.
	Intake *struct {
		ID    *string  `json:"id"`
		All   bool     `json:"all"`
		Hives []string `json:"hives"`
	} `json:"intake"`
	// TaskControl is the outcome of the last per-task request; ID names it.
	TaskControl *struct {
		ID     string `json:"id"`
		TaskID string `json:"task_id"`
		Action string `json:"action"`
		State  string `json:"state"`
	} `json:"task_control"`
	// PauseError says why the relay could not freeze its agent.
	PauseError *string `json:"pause_error"`
	HandBack   *struct {
		RequestedAt string  `json:"requested_at"`
		TaskID      *string `json:"task_id"`
		State       string  `json:"state"`
		ReleasedAt  *string `json:"released_at"`
	} `json:"hand_back"`
}

// InstanceRelayStatus reports the v1 status of the relay whose instance
// directory is instance. hive is the saved hive it serves (any spelling
// NormalizeHiveID accepts; empty omits it). It never starts or signals
// anything: liveness is read the way RunningContributor reads it. A relay
// whose supervisor died is reported with reason "supervisor_dead".
func InstanceRelayStatus(ctx context.Context, name, hive string, instance *ProfileStore) RelayStatusV1 {
	return withSupervisor(ctx, instanceRelayStatus(ctx, name, hive, instance), instance)
}

func instanceRelayStatus(ctx context.Context, name, hive string, instance *ProfileStore) RelayStatusV1 {
	status := RelayStatusV1{Schema: RelayStatusSchemaV1, Name: name}
	if hive != "" {
		if id, err := NormalizeHiveID(hive); err == nil {
			status.Hive = id
		}
	}
	// The saved auto-update choice (#28142) is a property of the saved relay,
	// not of the run, so it is reported for a stopped relay too.
	status.AutoUpdate = relaySavedAutoUpdate(instance)
	live, err := RunningContributor(ctx, instance)
	if err != nil {
		status.State, status.Reason = RelayStateError, "pid_record_unreadable"
		return status
	}
	if live == nil {
		status.State = RelayStateStopped
		return status
	}
	status.Isolation = relayIsolation(live)
	status.Budget = instanceBudgetStatus(instance, time.Now())
	path := filepath.Join(instance.dir, "relay-status.json")
	data, err := os.ReadFile(path)
	if err != nil {
		status.State, status.Reason = RelayStateError, "status_unavailable"
		return status
	}
	var snap relayStatusSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		status.State, status.Reason = RelayStateError, "status_unreadable"
		return status
	}
	// The snapshot must belong to the live relay: a status file left by an
	// earlier run would otherwise describe work this relay is not doing.
	if snap.PID != live.PID || (live.StartedAt != "" && snap.StartedAt != live.StartedAt) {
		status.State, status.Reason = RelayStateError, "status_stale"
		return status
	}
	if info, err := os.Stat(path); err == nil {
		status.UpdatedAt = info.ModTime().UTC().Format(time.RFC3339)
	}
	status.Quota = snap.Quota
	if b := snap.Batch; b != nil {
		status.Batch = &RelayBatchV1{MaxNewTasks: b.MaxNewTasks, EffectiveMaxNewTasks: b.EffectiveMaxNewTasks,
			NewTasks: b.NewTasks, Permits: b.Permits, FixOnly: b.FixOnly}
	}
	for _, sub := range snap.Subscriptions {
		if sub.PauseMaxHoldS != nil {
			status.Hives = append(status.Hives, RelayHiveV1{Hive: sub.Hive, PauseMaxHoldS: *sub.PauseMaxHoldS})
		}
	}
	for _, t := range snap.Tasks {
		row := RelayHeldTaskV1{ID: t.ID, Role: t.Role, Number: t.Issue, StartedAt: t.StartedAt, State: t.State}
		if t.Hive != nil {
			row.Hive = *t.Hive
		}
		if t.Repository != nil {
			row.Repo = shortRepository(*t.Repository)
		}
		if t.PausedAt != nil {
			row.PausedAt = *t.PausedAt
		}
		if t.HoldDeadline != nil {
			row.HoldDeadline = *t.HoldDeadline
		}
		status.Tasks = append(status.Tasks, row)
	}
	if in := snap.Intake; in != nil && (in.All || len(in.Hives) > 0) {
		status.Intake = &RelayIntakeV1{All: in.All, Hives: in.Hives}
	}
	control := ""
	if snap.Control != nil {
		control = *snap.Control
	}
	if snap.Drain {
		status.DrainRequestedBy = relayDrainRequestedBy(instance)
	}
	if hb := snap.HandBack; hb != nil && control == relayDirectiveHandBack {
		status.HandBack = &RelayHandBackV1{State: hb.State}
		if hb.TaskID != nil {
			status.HandBack.TaskID = *hb.TaskID
		}
		if hb.ReleasedAt != nil {
			status.HandBack.ReleasedAt = *hb.ReleasedAt
		}
	}
	if task := snap.CurrentTask; task != nil {
		status.Task = &RelayTaskV1{Number: task.Issue, StartedAt: task.StartedAt}
		if task.TaskID != nil {
			status.Task.ID = *task.TaskID
		}
		if task.Repository != nil {
			status.Task.Repo = shortRepository(*task.Repository)
		}
		if task.PausedAt != nil {
			status.Task.PausedAt = *task.PausedAt
		}
		if task.HoldDeadline != nil {
			status.Task.HoldDeadline = *task.HoldDeadline
		}
		status.State = RelayStateWorking
		switch {
		case control == relayDirectivePause && task.PausedAt != nil:
			status.State, status.Reason = RelayStatePaused, "pause_requested"
		case control == relayDirectivePause:
			status.Reason = "pause_pending"
			if snap.PauseError != nil && *snap.PauseError != "" {
				status.Reason = "pause_" + *snap.PauseError
			}
		case control == relayDirectiveHandBack:
			status.Reason = "hand_back_pending"
			if status.HandBack != nil && status.HandBack.State == "unsupported" {
				status.Reason = "hand_back_unsupported"
			}
		case snap.Drain:
			status.State, status.Reason = RelayStateDraining, "drain_requested"
		case task.Draining:
			status.State = RelayStateDraining
		}
		return status
	}
	switch {
	case control == relayDirectivePause:
		status.State, status.Reason = RelayStatePaused, "pause_requested"
		return status
	case control == relayDirectiveHandBack:
		status.State, status.Reason = RelayStateIdle, "handed_back"
		return status
	case snap.Drain && len(status.Tasks) > 0:
		// A review round or parallel fix is still held, running or paused: the
		// relay is not finished, whatever the primary task says (#28144).
		status.State, status.Reason = RelayStateDraining, "drain_requested"
		return status
	case snap.Drain:
		status.State, status.Reason = RelayStateIdle, "drained"
		return status
	}
	if snap.LoginHold != nil {
		status.State, status.Reason = RelayStateHeld, "login_expired"
		status.Login = snap.LoginHold.Login
		return status
	}
	for _, sub := range snap.Subscriptions {
		if sub.Readiness == "quota-held" {
			status.State, status.Reason = RelayStateHeld, "quota_held"
			if snap.QuotaHoldReason != nil && *snap.QuotaHoldReason == "quota_unmeasurable" {
				status.Reason = "quota_unmeasurable"
			}
			if snap.QuotaHoldReason != nil && *snap.QuotaHoldReason == BudgetHoldReason {
				status.Reason = BudgetHoldReason
			}
			return status
		}
	}
	status.State, status.Reason = RelayStateIdle, "no_work"
	switch {
	case snap.IdleReason != nil && *snap.IdleReason != "":
		status.Reason = strings.ReplaceAll(*snap.IdleReason, "-", "_")
	case snap.CLIReason != nil && *snap.CLIReason != "":
		status.Reason = "cli_not_ready"
	}
	return status
}

func relayIsolation(r *ContributorRelay) *RelayIsolationV1 {
	iso := &RelayIsolationV1{Runtime: "native", Mode: r.Mode}
	if r.ContainerName != "" {
		iso.Runtime = r.ContainerRuntime
	}
	if r.IsolationClass == "microvm-krun" && iso.Mode == "" {
		iso.Mode = "krun"
	}
	return iso
}

// shortRepository turns the relay's canonical "github/github.com/owner/repo"
// into "owner/repo"; any other shape is returned unchanged.
func shortRepository(id string) string {
	parts := strings.Split(id, "/")
	if len(parts) == 4 && parts[0] != "" && parts[1] != "" {
		return parts[2] + "/" + parts[3]
	}
	return id
}

var (
	// relayStopGrace is how long a native relay has to exit after SIGTERM
	// before it is killed — the same 10 s `just contribute-stop` allows.
	relayStopGrace = 10 * time.Second
	relayStopPoll  = 200 * time.Millisecond
	// relayProcessArgs reads a process's command line, so a recycled PID that
	// no longer runs the relay is never signaled.
	relayProcessArgs = func(ctx context.Context, pid int) (string, error) {
		if data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline")); err == nil {
			return strings.ReplaceAll(string(data), "\x00", " "), nil
		}
		out, err := runRelayCommand(ctx, "ps", "-o", "args=", "-p", strconv.Itoa(pid))
		return string(out), err
	}
)

// StopRelayInstance ends every live relay recorded in an instance directory,
// as `just contribute-stop <name>` does, and reports how many it stopped. It
// returns when each has exited: a container relay through its recorded
// runtime (a krun one is removed, since the stop signal never reaches the
// guest), a native relay by SIGTERM, then SIGKILL after relayStopGrace. In
// both cases the relay's own shutdown drops its hub connection, which releases
// any task it held. Stopping a relay that is not running succeeds with 0.
//
// A relay started by `hivectl relay start` is stopped through its supervisor
// first, and this returns only once the supervisor has exited, so the
// launcher's cleanup (staging dirs, credential sync-back) has finished.
func StopRelayInstance(ctx context.Context, instance *ProfileStore) (int, error) {
	stopped := 0
	supervised, err := StopRelaySupervisor(ctx, instance)
	if err != nil {
		return stopped, err
	}
	if supervised {
		stopped++
	}
	for _, path := range instance.RelayPIDPaths() {
		r, err := runningContributorAt(ctx, path)
		if err != nil {
			return stopped, err
		}
		if r == nil {
			continue
		}
		if r.ContainerName != "" {
			if err := StopContributor(ctx, instance, *r); err != nil {
				return stopped, err
			}
			if !supervised {
				stopped++
			}
			continue
		}
		ok, err := stopNativeRelay(ctx, path, r)
		if err != nil {
			return stopped, err
		}
		if ok && !supervised {
			stopped++
		}
	}
	return stopped, nil
}

// stopNativeRelay signals the relay process named by a live record. A PID now
// running something other than the relay is left alone and reported as not
// stopped.
func stopNativeRelay(ctx context.Context, path string, r *ContributorRelay) (bool, error) {
	args, err := relayProcessArgs(ctx, r.PID)
	if err != nil || !strings.Contains(args, "contributor-relay") {
		return false, nil
	}
	if err := signalRelayPID(r.PID, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, fmt.Errorf("stop relay pid %d: %w", r.PID, err)
	}
	if !waitRelayExit(ctx, r.PID, relayStopGrace) {
		if err := signalRelayPID(r.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return false, fmt.Errorf("kill relay pid %d: %w", r.PID, err)
		}
		if !waitRelayExit(ctx, r.PID, relayStopGrace) {
			return false, fmt.Errorf("relay pid %d did not exit", r.PID)
		}
	}
	if r.AgentSession != "" {
		// "=" matches the tmux session name exactly, never a prefix. The
		// binary name comes from the Crux tmux funnel (#13536), so this
		// package invokes no tmux of its own.
		_, _ = runRelayCommand(ctx, tmux.Binary, "kill-session", "-t", "="+r.AgentSession)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("remove relay PID record: %w", err)
	}
	return true, nil
}

// waitRelayExit polls until pid is gone, the grace runs out, or ctx ends.
func waitRelayExit(ctx context.Context, pid int, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	for {
		if signalRelayPID(pid, 0) != nil {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(relayStopPoll):
		}
	}
}
