package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/taskworkflow"
)

// Task workflows (hivecommons/hive#20642, src/docs/design/task-workflows.md).
//
// When workflow.tasks.enabled is on, boot starts one runner loop that ticks
// the engine and serves the hive-step-done drop box. Off (the default),
// nothing here starts and the drop box is not created.
//
// hive-step-done drops {agent, run, step, attempt, status, result} in the
// step-requests queue as the agent's own UID. The relay attributes the
// request to the agent whose per-agent UID owns the file (never to the name
// in it), hands it to the engine, which accepts it only for that agent's
// current running attempt, and writes <name>.result.json. Without per-agent
// UIDs the relay refuses, fail closed, as hive-status does.

const (
	// stepRequestDir is the step-done queue. hive-step-done writes it.
	stepRequestDir = "/var/run/hive-metrics/step-requests"
	// stepResponseSchemaVersion is the version of stepDoneResponse.
	stepResponseSchemaVersion = 1
	// stepStatusSucceeded and stepStatusFailed are the reportable statuses.
	stepStatusSucceeded = "succeeded"
	stepStatusFailed    = "failed"
	// stepOpProgress marks a hive-step-progress request.
	stepOpProgress = "progress"
)

// taskWorkflowTickInterval is the runner's cadence, the same as the other
// agent relays' poll.
var taskWorkflowTickInterval = 2 * time.Second

// stepResultTTL is how long settled step-request files stay in the queue.
var stepResultTTL = 5 * time.Minute

// stepDoneRequest is what hive-step-done writes.
type stepDoneRequest struct {
	Agent   string `json:"agent"`
	Run     string `json:"run"`
	Step    string `json:"step"`
	Attempt int    `json:"attempt"`
	Status  string `json:"status"`
	Result  string `json:"result,omitempty"`
	// Op is "" for a step report and stepOpProgress for hive-step-progress,
	// which sends Message, Percent and LogURL instead of Status and Result.
	Op      string `json:"op,omitempty"`
	Message string `json:"message,omitempty"`
	Percent *int   `json:"percent,omitempty"`
	LogURL  string `json:"log_url,omitempty"`
}

// stepDoneResponse is written next to the request as .result.json.
type stepDoneResponse struct {
	OK            bool   `json:"ok"`
	SchemaVersion int    `json:"schema_version"`
	Error         string `json:"error,omitempty"`
	At            string `json:"at"`
}

// taskRuntime adapts the crux runtime to taskworkflow.Runtime.
type taskRuntime struct {
	mgr interface {
		GetStatusFast(name string) (*crux.Process, error)
		KickDispatchState(name string) (crux.KickDispatch, bool)
		SendKickAsync(name, message string) (bool, error)
	}
	// primer adds the agent's declared skills and scoped knowledge to a step
	// kick (#24447). Nil sends the step prompt unchanged.
	primer func(agent, prompt string, maxBytes int) string
	// resolutions surfaces approved fixes for failures the prompt carries
	// (#24455). Nil disables it.
	resolutions *knowledge.ResolutionStore
}

func (t taskRuntime) Agent(name string) taskworkflow.AgentView {
	p, err := t.mgr.GetStatusFast(name)
	if err != nil || p == nil {
		return taskworkflow.AgentView{}
	}
	v := taskworkflow.AgentView{
		Known:     true,
		Available: !p.Paused && !p.OperatorStopped && (p.State == crux.StateRunning || p.State == crux.StateIdle),
	}
	if p.LastKick != nil {
		v.LastKick = *p.LastKick
	}
	if p.KickOutcome.Kind != "" {
		v.OutcomeKickAt = p.KickOutcome.KickAt
	}
	if d, ok := t.mgr.KickDispatchState(name); ok {
		v.DispatchPending = d.Pending()
		v.DispatchQueuedAt = d.QueuedAt
		if d.Phase == crux.KickPhaseFailed {
			v.DispatchError = d.Error
			if v.DispatchError == "" {
				v.DispatchError = "delivery failed"
			}
		}
	}
	return v
}

// Kick delivers a step prompt, prepending approved failure fixes, then the
// agent's skills and knowledge, while the whole text stays within the kick
// prompt limit the engine already enforced on the bare prompt.
func (t taskRuntime) Kick(name, prompt string) (bool, error) {
	room := taskworkflow.MaxKickPromptLen - len(prompt)
	var pre strings.Builder
	if t.resolutions != nil && room > 0 {
		if sec := knowledge.RenderResolutions(t.resolutions.Match(prompt), room); sec != "" {
			pre.WriteString(sec + "\n\n")
			room -= pre.Len()
		}
	}
	if t.primer != nil && room > 0 {
		pre.WriteString(t.primer(name, prompt, room))
	}
	return t.mgr.SendKickAsync(name, pre.String()+prompt)
}

// taskBudget adapts the governor's budget gate.
type taskBudget struct{ gov *governor.Governor }

func (b taskBudget) Exhausted(agent string) bool { return b.gov.BudgetGateClosedFor(agent) }
func (b taskBudget) RecordKick(agent string)     { b.gov.RecordKick(agent) }

// taskWorkflowSettings snapshots workflow.tasks into engine settings.
func taskWorkflowSettings(c config.WorkflowTasksConfig) taskworkflow.Settings {
	return taskworkflow.Settings{
		MaxConcurrentSteps: c.EffectiveMaxConcurrentSteps(),
		DefaultStepTimeout: c.EffectiveDefaultStepTimeout(),
		ReportGrace:        c.EffectiveReportGrace(),
		RetentionRuns:      c.EffectiveRetentionRuns(),
		RetentionDays:      c.EffectiveRetentionDays(),
		MaxActiveRuns:      c.EffectiveMaxActiveRuns(),
	}
}

// taskWorkflowNotifyConfig snapshots workflow.tasks.notify.
func taskWorkflowNotifyConfig(c config.WorkflowTasksConfig) taskworkflow.NotifyConfig {
	return taskworkflow.NotifyConfig{Enabled: c.NotifyOn(), AllowedPrivateHosts: c.NotifyAllowedPrivateHosts()}
}

// taskWorkflowEnv snapshots the governor's current per-target schedules and
// the global sandbox gate for one validation.
func (b *boot) taskWorkflowEnv() taskworkflow.Env {
	var cadences map[string]governor.AgentCadence
	if b.gov != nil {
		cadences = b.gov.GetState().Cadences
	}
	b.lockCfg()
	sandbox := b.cfg.AgentSandbox
	b.unlockCfg()
	return taskworkflow.Env{
		AgentExists: func(name string) bool {
			p, err := b.agentMgr.GetStatusFast(name)
			return err == nil && p != nil
		},
		AgentHasCadence: func(name string) bool {
			for _, cadence := range cadences {
				if cadence.Agent == name && !cadence.Paused {
					return true
				}
			}
			return false
		},
		AgentSandboxed: func(name string) bool {
			p, err := b.agentMgr.GetStatusFast(name)
			return err == nil && p != nil && p.Config.SandboxEnabled(sandbox)
		},
	}
}

// startTaskWorkflows starts the runner when the feature is on. It returns
// the engine (nil when off) so the dashboard can be handed it.
func (b *boot) startTaskWorkflows() *taskworkflow.Engine {
	if b.ctx == nil || b.agentMgr == nil || b.cfg == nil || !b.cfg.Workflow.Tasks.IsEnabled() {
		return nil
	}
	var settings atomic.Pointer[taskworkflow.Settings]
	var schedulesOn, tokensOn atomic.Bool
	initial := taskWorkflowSettings(b.cfg.Workflow.Tasks)
	settings.Store(&initial)
	schedulesOn.Store(b.cfg.Workflow.Tasks.SchedulesOn())
	tokensOn.Store(b.cfg.Workflow.Tasks.TriggerTokensOn())
	var notifyCfg atomic.Pointer[taskworkflow.NotifyConfig]
	initialNotify := taskWorkflowNotifyConfig(b.cfg.Workflow.Tasks)
	notifyCfg.Store(&initialNotify)
	// The loop re-reads the knobs under the config lock each tick, so a
	// Settings change applies without a restart.
	snap := func() {
		b.lockCfg()
		tc := b.cfg.Workflow.Tasks
		b.unlockCfg()
		s := taskWorkflowSettings(tc)
		settings.Store(&s)
		schedulesOn.Store(tc.SchedulesOn())
		tokensOn.Store(tc.TriggerTokensOn())
		nc := taskWorkflowNotifyConfig(tc)
		notifyCfg.Store(&nc)
	}
	var budget taskworkflow.Budget
	if b.gov != nil {
		budget = taskBudget{gov: b.gov}
	}
	audit := func(action, user, agent, detail string) {
		if b.dashSrv == nil {
			return
		}
		if user == "" {
			user = "hive"
		}
		b.dashSrv.AuditLog(user, action, detail, agent)
	}
	mgr := b.agentMgr
	eng, err := taskworkflow.NewEngine(taskworkflow.EngineOptions{
		Store:    taskworkflow.OpenStore(taskworkflow.DataRoot(b.cfg.Data.WorkflowsDir)),
		Runtime:  b.newTaskRuntime(),
		Budget:   budget,
		Audit:    audit,
		Logger:   b.logger,
		Settings: func() taskworkflow.Settings { return *settings.Load() },
		Env:      b.taskWorkflowEnv,
	})
	if err != nil {
		if b.logger != nil {
			b.logger.Error("task workflows: cannot start the runner", "error", err)
		}
		return nil
	}
	// Outbound notifications (#20647): wired always, sending only while
	// workflow.tasks.notify.enabled is on and a workflow names a URL.
	notifySecrets := taskworkflow.NewNotifySecretStore(eng.Store().Dir(), nil)
	notifier := taskworkflow.NewNotifier(taskworkflow.NotifierOptions{
		Secrets: notifySecrets,
		Config:  func() taskworkflow.NotifyConfig { return *notifyCfg.Load() },
		Record:  eng.RecordNotification,
		Logger:  b.logger,
	})
	notifier.Start(b.ctx)
	eng.OnRunFinished = notifier.RunFinished
	eng.OnStepFinished = notifier.StepFinished
	sched := taskworkflow.NewScheduler(eng)
	schedWasOn := schedulesOn.Load()
	tick := func(now time.Time) {
		snap()
		on := schedulesOn.Load()
		if on && !schedWasOn {
			// Back on after a pause: look forward only, no replay of
			// fires that fell while schedules were off.
			sched.Reset()
		}
		schedWasOn = on
		if on {
			sched.Tick(now)
		}
	}
	if b.dashSrv != nil {
		b.dashSrv.SetTaskWorkflows(dashboard.TaskWorkflows{
			Engine:        eng,
			Tokens:        taskworkflow.NewTokenStore(eng.Store().Dir(), nil),
			TokensEnabled: tokensOn.Load,
			NotifySecrets: notifySecrets,
			NotifyConfig:  func() taskworkflow.NotifyConfig { return *notifyCfg.Load() },
		})
	}
	startTaskWorkflowLoop(b.ctx, b.logger, eng, stepRequestDir, mgr.AllStatuses, tick)
	return eng
}

// startTaskWorkflowLoop ticks the engine and serves the step-done queue
// until ctx is done. The returned channel closes once the loop has exited.
func startTaskWorkflowLoop(ctx context.Context, logger *slog.Logger, eng *taskworkflow.Engine, dir string, statuses func() map[string]*crux.Process, before func(time.Time)) <-chan struct{} {
	done := make(chan struct{})
	dropBox := github.EnsureRequestDir(logger, "step", dir)
	go func() {
		defer close(done)
		t := time.NewTicker(taskWorkflowTickInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if before != nil {
					before(time.Now())
				}
				if dropBox {
					processStepRequestsOnce(logger, dir, eng, statuses, time.Now)
				}
				eng.Tick()
			}
		}
	}()
	if logger != nil {
		logger.Info("task workflow runner started", "dir", dir, "drop_box", dropBox)
	}
	return done
}

// processStepRequestsOnce applies every pending step-done request once.
func processStepRequestsOnce(logger *slog.Logger, dir string, eng *taskworkflow.Engine, statuses func() map[string]*crux.Process, now func() time.Time) {
	for _, path := range pendingRequestFiles(dir) {
		handleStepRequest(logger, path, eng, statuses, now)
	}
	github.SweepSettledRequestFiles(logger, dir, stepResultTTL, now())
}

func handleStepRequest(logger *slog.Logger, path string, eng *taskworkflow.Engine, statuses func() map[string]*crux.Process, now func() time.Time) {
	handleStepRequestAs(logger, path, eng, statuses, now, "")
}

// handleSandboxStepRequest uses only the authenticated spool manifest's agent.
func (b *boot) handleSandboxStepRequest(path, agent string) {
	handleStepRequestAs(b.logger, path, b.taskEngine.Load(), nil, time.Now, agent)
}

func handleStepRequestAs(logger *slog.Logger, path string, eng *taskworkflow.Engine, statuses func() map[string]*crux.Process, now func() time.Time, spoolAgent string) {
	stamp := now().UTC().Format(time.RFC3339)
	data, fileUID, err := github.ReadRequestFileOwner(path)
	if err != nil {
		if github.IsRequestFileRejected(err) {
			_ = os.Rename(path, path+".rejected")
			if logger != nil {
				logger.Warn("step-done relay: REJECTED (unsafe file)", "path", path, "reason", err.Error())
			}
		}
		return
	}
	var req stepDoneRequest
	if err := json.Unmarshal(data, &req); err != nil {
		if github.RequestFileTorn(path, now()) {
			return
		}
		writeRelayResult(path, stepDoneResponse{SchemaVersion: stepResponseSchemaVersion, Error: "invalid JSON: " + err.Error(), At: stamp})
		_ = os.Rename(path, path+".bad")
		return
	}
	if reason := stepRequestShape(req); reason != "" {
		writeRelayResult(path, stepDoneResponse{SchemaVersion: stepResponseSchemaVersion, Error: reason, At: stamp})
		_ = os.Rename(path, path+".bad")
		return
	}
	agent := spoolAgent
	if agent == "" && statuses != nil {
		agent, err = stepRequestAgent(req.Agent, fileUID, statuses())
	} else if agent == "" {
		err = fmt.Errorf("sandbox manifest has no agent")
	}
	if err != nil {
		writeRelayResult(path, stepDoneResponse{SchemaVersion: stepResponseSchemaVersion, Error: "authorization denied: " + err.Error(), At: stamp})
		_ = os.Rename(path, path+".denied")
		if logger != nil {
			logger.Warn("step-done relay: DENIED", "agent", req.Agent, "uid", fileUID, "reason", err.Error())
		}
		return
	}
	if eng == nil {
		writeRelayResult(path, stepDoneResponse{SchemaVersion: stepResponseSchemaVersion, Error: "task workflows are unavailable", At: stamp})
		_ = os.Rename(path, path+".denied")
		return
	}
	if req.Op == stepOpProgress {
		err = eng.ApplyProgress(taskworkflow.ProgressReport{
			Agent: agent, RunID: req.Run, StepID: req.Step, Attempt: req.Attempt,
			Message: req.Message, Percent: req.Percent, LogURL: req.LogURL,
		})
		if err != nil {
			writeRelayResult(path, stepDoneResponse{SchemaVersion: stepResponseSchemaVersion, Error: err.Error(), At: stamp})
			_ = os.Rename(path, path+".denied")
			return
		}
		writeRelayResult(path, stepDoneResponse{OK: true, SchemaVersion: stepResponseSchemaVersion, At: stamp})
		_ = os.Remove(path)
		return
	}
	err = eng.ApplyReport(taskworkflow.Report{
		Agent: agent, RunID: req.Run, StepID: req.Step, Attempt: req.Attempt,
		Succeeded: req.Status == stepStatusSucceeded, Result: req.Result,
	})
	if err != nil {
		writeRelayResult(path, stepDoneResponse{SchemaVersion: stepResponseSchemaVersion, Error: err.Error(), At: stamp})
		_ = os.Rename(path, path+".denied")
		return
	}
	writeRelayResult(path, stepDoneResponse{OK: true, SchemaVersion: stepResponseSchemaVersion, At: stamp})
	_ = os.Remove(path)
}

// stepRequestShape is why a request is malformed, or "".
func stepRequestShape(req stepDoneRequest) string {
	switch {
	case !taskworkflow.ValidRunID(req.Run):
		return "run is not a run id"
	case strings.TrimSpace(req.Step) == "":
		return "step is required"
	case req.Attempt < 1:
		return "attempt must be 1 or more"
	case req.Op == stepOpProgress:
		return ""
	case req.Op != "":
		return fmt.Sprintf("unknown op %q", req.Op)
	case req.Status != stepStatusSucceeded && req.Status != stepStatusFailed:
		return fmt.Sprintf("status must be %q or %q", stepStatusSucceeded, stepStatusFailed)
	}
	return ""
}

// stepRequestAgent is the agent a request file speaks for: the one agent
// whose per-agent UID owns it, which must be the agent it names.
func stepRequestAgent(claimed string, fileUID int, procs map[string]*crux.Process) (string, error) {
	name := strings.TrimSpace(claimed)
	if name == "" {
		return "", fmt.Errorf("no agent named in the request")
	}
	if fileUID <= 0 {
		return "", fmt.Errorf("the step-done relay needs per-agent UIDs, and the request file's owner (uid %d) cannot be checked against one", fileUID)
	}
	var owners []string
	for n, p := range procs {
		if p != nil && p.UID > 0 && p.UID == fileUID {
			owners = append(owners, n)
		}
	}
	switch {
	case len(owners) == 0:
		return "", fmt.Errorf("request file owned by unknown uid %d (not a registered agent)", fileUID)
	case len(owners) > 1:
		sort.Strings(owners)
		return "", fmt.Errorf("uid %d is shared by agents %s; it cannot identify the caller", fileUID, strings.Join(owners, ", "))
	case owners[0] != name:
		return "", fmt.Errorf("request claims agent %q but file is owned by agent %q (uid %d)", name, owners[0], fileUID)
	}
	return name, nil
}

// newTaskRuntime wires step priming to the scheduler. The scheduler is read at
// kick time because it may be attached after the runner is built.
func (b *boot) newTaskRuntime() taskRuntime {
	return taskRuntime{
		mgr: b.agentMgr,
		primer: func(agent, prompt string, maxBytes int) string {
			if b.sched == nil {
				return ""
			}
			return b.sched.PrimeStepKick(agent, prompt, maxBytes)
		},
		resolutions: b.resolutionStore(),
	}
}

// resolutionStore is the failure-resolution memory shared with the dashboard.
func (b *boot) resolutionStore() *knowledge.ResolutionStore {
	return knowledge.NewResolutionStore(knowledge.ResolutionsDir)
}
