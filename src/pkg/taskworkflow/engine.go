package taskworkflow

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// The runner (design "Runner"). One Engine owns every run's state machine
// and is the only writer of run state. Tick advances every active run;
// Report applies a step-done report; Start, Cancel and Approve are the
// owner actions. All of them serialise on one mutex, so a report can never
// race a tick.

// AgentView is what the runner needs to know about one agent.
type AgentView struct {
	// Known is false for a name the runtime does not manage.
	Known bool
	// Available is true when the agent can take a kick: running (not
	// stopped or failed) and not paused.
	Available bool
	// DispatchPending is true while a kick delivery is in flight.
	DispatchPending bool
	// DispatchQueuedAt and DispatchError describe the latest delivery;
	// DispatchError is set when it failed.
	DispatchQueuedAt time.Time
	DispatchError    string
	// LastKick is when the latest kick was delivered (zero: never).
	LastKick time.Time
	// OutcomeKickAt is the KickAt of the latest settled turn: the turn that
	// started at LastKick has ended when it equals LastKick.
	OutcomeKickAt time.Time
}

// Idle reports whether the agent may be offered a kick now. The runtime
// itself refuses to type into a busy pane (the delivery fails and the step
// is re-queued without using an attempt), so a turn that never got a
// classified outcome does not wedge the agent forever.
func (v AgentView) Idle() bool {
	return v.Known && v.Available && !v.DispatchPending
}

// Settled reports whether the agent's latest turn is known to have ended.
// Settled agents are preferred when choosing among idle ones.
func (v AgentView) Settled() bool {
	return v.LastKick.IsZero() || v.OutcomeKickAt.Equal(v.LastKick)
}

// Runtime is the agent runtime as the runner uses it. cmd/hive adapts the
// crux runtime to it.
type Runtime interface {
	// Agent snapshots one agent.
	Agent(name string) AgentView
	// Kick asks the runtime to deliver prompt to the agent. started is
	// false when a delivery to it is already in flight.
	Kick(name, prompt string) (started bool, err error)
}

// Budget is the governor's spend gate as the runner uses it. Nil means no
// gate.
type Budget interface {
	// Exhausted reports whether the budget gate is closed for agent (the
	// governor's per-agent exemption already applied).
	Exhausted(agent string) bool
	// RecordKick counts a kick as spend.
	RecordKick(agent string)
}

// Auditor records an audit entry. Nil records nothing.
type Auditor func(action, user, agent, detail string)

// Settings are the runner's knobs (workflow.tasks).
type Settings struct {
	MaxConcurrentSteps int
	DefaultStepTimeout time.Duration
	ReportGrace        time.Duration
	RetentionRuns      int
	RetentionDays      int
	// MaxActiveRuns caps the runs active at once across the hive
	// (workflow.tasks.max_active_runs). A workflow never has more than one.
	MaxActiveRuns int
}

// DefaultMaxActiveRuns is the hive-wide cap on active runs when unset.
const DefaultMaxActiveRuns = 8

// dispatchTimeout bounds the dispatching phase: the runtime's own prompt
// wait is 120s, so a delivery that has not settled well after that failed.
const dispatchTimeout = 5 * time.Minute

// maxDeliveryFailures is how many failed deliveries a step absorbs (the
// agent's pane was busy, the dispatch never settled) before the attempt
// counts as failed. Each failure re-queues the step without using an
// attempt and cools the agent down for deliveryCooldown.
const maxDeliveryFailures = 5

// deliveryCooldown keeps the runner from offering a kick to an agent whose
// last delivery just failed.
const deliveryCooldown = 30 * time.Second

// dispatchClockSlack tolerates the runtime stamping LastKick a moment
// before the runner stamped DispatchedAt.
const dispatchClockSlack = 2 * time.Second

// Audit actions.
const (
	AuditRunStarted          = "task_workflow_run_started"
	AuditRunFinished         = "task_workflow_run_finished"
	AuditRunCancelled        = "task_workflow_run_cancelled"
	AuditRunPaused           = "task_workflow_run_paused"
	AuditStepKicked          = "task_workflow_step_kicked"
	AuditStepApproved        = "task_workflow_step_approved"
	AuditStepReportRefused   = "task_workflow_step_report_refused"
	AuditStepAttemptFinished = "task_workflow_step_attempt_finished"
)

// Errors returned to callers.
var (
	ErrNotEnabled      = errors.New("task workflow is not enabled")
	ErrInvalid         = errors.New("task workflow has validation errors")
	ErrRunEnded        = errors.New("run has already ended")
	ErrNotAwaiting     = errors.New("step is not awaiting approval")
	ErrReportNoAttempt = errors.New("no running attempt matches this report")
	// ErrRunActive refuses a start while the workflow has a run that has
	// not ended: runs of one workflow never overlap, whatever started them.
	ErrRunActive = errors.New("the workflow already has an active run")
	// ErrTooManyRuns refuses a start once the hive-wide cap on active runs
	// (workflow.tasks.max_active_runs) is reached.
	ErrTooManyRuns = errors.New("too many task workflow runs are active on this hive")
)

// Engine runs task workflows.
type Engine struct {
	store    *Store
	runtime  Runtime
	budget   Budget
	audit    Auditor
	logger   *slog.Logger
	now      func() time.Time
	settings func() Settings
	env      func() Env
	// OnRunFinished, when set, is called (outside the lock) with a copy of
	// each run that just ended. OnStepFinished likewise for steps.
	OnRunFinished  func(Run)
	OnStepFinished func(Run, StepRun)

	mu   sync.Mutex
	runs map[string]*Run // active runs by id
	// cooldown holds agents whose last delivery failed, until the time.
	cooldown map[string]time.Time
}

// EngineOptions configures NewEngine.
type EngineOptions struct {
	Store    *Store
	Runtime  Runtime
	Budget   Budget
	Audit    Auditor
	Logger   *slog.Logger
	Now      func() time.Time
	Settings func() Settings
	// Env is the validation environment (agents on this hive).
	Env func() Env
}

// NewEngine builds an engine and loads active runs from the store.
func NewEngine(o EngineOptions) (*Engine, error) {
	e := &Engine{store: o.Store, runtime: o.Runtime, budget: o.Budget, audit: o.Audit, logger: o.Logger, now: o.Now, settings: o.Settings, env: o.Env, runs: map[string]*Run{}, cooldown: map[string]time.Time{}}
	if e.now == nil {
		e.now = time.Now
	}
	if e.logger == nil {
		e.logger = slog.Default()
	}
	if e.settings == nil {
		e.settings = func() Settings { return Settings{} }
	}
	if e.env == nil {
		e.env = func() Env { return Env{} }
	}
	active, err := e.store.ActiveRuns()
	if err != nil {
		return nil, err
	}
	for _, r := range active {
		e.runs[r.ID] = r
	}
	return e, nil
}

func (e *Engine) cfg() Settings {
	s := e.settings()
	if s.MaxConcurrentSteps <= 0 {
		s.MaxConcurrentSteps = DefaultConcurrency
	}
	if s.DefaultStepTimeout <= 0 {
		s.DefaultStepTimeout = time.Hour
	}
	if s.ReportGrace <= 0 {
		s.ReportGrace = 30 * time.Second
	}
	if s.MaxActiveRuns <= 0 {
		s.MaxActiveRuns = DefaultMaxActiveRuns
	}
	return s
}

func (e *Engine) auditf(action, user, agent, format string, args ...any) {
	if e.audit != nil {
		e.audit(action, user, agent, fmt.Sprintf(format, args...))
	}
}

// Start begins a run of a saved, enabled workflow with params. The run is
// persisted before it is returned; the next Tick starts its first steps.
func (e *Engine) Start(name string, params map[string]string, trig Trigger) (*Run, error) {
	def, err := e.store.Definition(name)
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrNotEnabled
	}
	w := def.Workflow
	if diags := Validate(&w, e.env()); HasErrors(diags) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, diags[0].Detail)
	}
	resolved, err := w.Spec.ResolveParams(params)
	if err != nil {
		return nil, err
	}
	now := e.now()
	r := &Run{
		ID: NewRunID(now), Workflow: name, Revision: def.Revision, SpecHash: def.Hash, Spec: w,
		Params: resolved, Trigger: trig, Status: RunRunning, CreatedAt: now, StartedAt: timePtr(now),
	}
	for _, st := range w.Spec.Steps {
		r.Steps = append(r.Steps, StepRun{ID: st.ID, Status: StepPending})
	}
	limit := e.cfg().MaxActiveRuns
	e.mu.Lock()
	defer e.mu.Unlock()
	// Checked under the lock with the insert, so two starts cannot both
	// pass: the schedule, the API and a run-trigger token share this gate.
	for _, ar := range e.runs {
		if ar.Workflow == name {
			return nil, ErrRunActive
		}
	}
	if len(e.runs) >= limit {
		return nil, ErrTooManyRuns
	}
	if err := e.store.SaveRun(r); err != nil {
		return nil, err
	}
	e.runs[r.ID] = r
	e.auditf(AuditRunStarted, trig.By, "", "workflow=%s run=%s trigger=%s", name, r.ID, trig.Kind)
	cp := cloneRun(r)
	return &cp, nil
}

// ActiveRun reports whether name has a run that has not ended.
func (e *Engine) ActiveRun(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.runs {
		if r.Workflow == name {
			return true
		}
	}
	return false
}

// Snapshot returns a copy of an active run, or the stored run.
func (e *Engine) Snapshot(name, id string) (*Run, error) {
	e.mu.Lock()
	if r, ok := e.runs[id]; ok && r.Workflow == name {
		cp := cloneRun(r)
		e.mu.Unlock()
		return &cp, nil
	}
	e.mu.Unlock()
	return e.store.Run(name, id)
}

// Cancel ends an active run: active attempts and unfinished steps are
// marked cancelled. Agents already working are not interrupted.
func (e *Engine) Cancel(name, id, by string) error {
	e.mu.Lock()
	r, ok := e.runs[id]
	if !ok || r.Workflow != name {
		e.mu.Unlock()
		if _, err := e.store.Run(name, id); err != nil {
			return err
		}
		return ErrRunEnded
	}
	now := e.now()
	before := terminalSteps(r)
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.Status.Terminal() {
			continue
		}
		if a := s.current(); a != nil && a.Status.Active() {
			a.Status, a.Reason, a.FinishedAt = AttemptCancelled, ReasonCancelled, timePtr(now)
		}
		s.Status, s.Reason = StepCancelled, "run cancelled"
	}
	r.Reason = "cancelled by " + by
	finished := e.finishLocked(r, RunCancelled, now)
	steps := stepEventsSince(r, before)
	e.auditf(AuditRunCancelled, by, "", "workflow=%s run=%s", name, id)
	e.mu.Unlock()
	e.notifySteps(steps)
	e.notifyRun(finished)
	return nil
}

// Approve releases a step held by approval: required.
func (e *Engine) Approve(name, id, step, by string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.runs[id]
	if !ok || r.Workflow != name {
		return ErrRunEnded
	}
	s := r.Step(step)
	if s == nil || s.Status != StepAwaitingApproval {
		return ErrNotAwaiting
	}
	s.Status, s.ApprovedBy, s.ReadyAt = StepQueued, by, timePtr(e.now())
	e.auditf(AuditStepApproved, by, "", "workflow=%s run=%s step=%s", name, id, step)
	return e.store.SaveRun(r)
}

// Report is a step-done report from an agent. agent is the identity the
// transport proved (file UID or spool manifest), never a field the agent
// wrote.
type Report struct {
	Agent   string
	RunID   string
	StepID  string
	Attempt int
	// Succeeded is the reported status.
	Succeeded bool
	Result    string
}

// ApplyReport accepts a report only when the run is active, the step's
// current attempt is running with that number, and the agent is the one
// the attempt was kicked on (design "Reporting completion"). First report
// wins. A refusal is audited and returned.
func (e *Engine) ApplyReport(rep Report) error {
	e.mu.Lock()
	r, ok := e.runs[rep.RunID]
	refuse := func(reason string) error {
		e.auditf(AuditStepReportRefused, "", rep.Agent, "run=%s step=%s attempt=%d reason=%s", rep.RunID, rep.StepID, rep.Attempt, reason)
		e.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrReportNoAttempt, reason)
	}
	if !ok {
		return refuse("run is not active")
	}
	s := r.Step(rep.StepID)
	if s == nil {
		return refuse("unknown step")
	}
	a := s.current()
	switch {
	case a == nil || a.N != rep.Attempt:
		return refuse("attempt is not the step's current attempt")
	case !a.Status.Active():
		return refuse("attempt has already finished")
	case a.Agent != rep.Agent:
		return refuse(fmt.Sprintf("attempt was kicked on %s, not %s", a.Agent, rep.Agent))
	}
	now := e.now()
	before := terminalSteps(r)
	if a.KickedAt == nil {
		// The report proves delivery even if the runner has not seen it yet.
		a.KickedAt = timePtr(now)
	}
	res, trunc := truncateResult(rep.Result)
	a.Result, a.ResultTruncated = res, trunc
	if rep.Succeeded {
		a.Status, a.FinishedAt = AttemptSucceeded, timePtr(now)
		s.Status, s.Result, s.ResultTruncated, s.Reason = StepSucceeded, res, trunc, ""
	} else {
		e.failAttemptLocked(r, s, a, ReasonReportedFailed, now)
	}
	e.auditf(AuditStepAttemptFinished, "", rep.Agent, "workflow=%s run=%s step=%s attempt=%d status=%s", r.Workflow, r.ID, s.ID, a.N, a.Status)
	err := e.store.SaveRun(r)
	steps := stepEventsSince(r, before)
	e.mu.Unlock()
	e.notifySteps(steps)
	return err
}

// failAttemptLocked ends an attempt as failed and moves its step to
// retry-wait or failed.
func (e *Engine) failAttemptLocked(r *Run, s *StepRun, a *Attempt, reason string, now time.Time) {
	a.Status, a.Reason, a.FinishedAt = AttemptFailed, reason, timePtr(now)
	st := r.Spec.Step(s.ID)
	if st != nil && a.N < st.MaxAttempts() && !r.Stopping {
		s.Status, s.Reason = StepRetryWait, reason
		s.NextAttemptAt = timePtr(now.Add(st.BackoffBefore(a.N + 1)))
		return
	}
	s.Status, s.Reason = StepFailed, reason
	if st == nil || st.EffectiveOnFailure() == OnFailureStop {
		r.Stopping = true
	}
}

// Tick advances every active run once.
func (e *Engine) Tick() {
	e.mu.Lock()
	now := e.now()
	cfg := e.cfg()
	var finishedRuns []Run
	var finishedSteps []stepEvent

	ids := make([]string, 0, len(e.runs))
	for id := range e.runs {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	views := map[string]AgentView{}
	view := func(name string) AgentView {
		if v, ok := views[name]; ok {
			return v
		}
		v := e.runtime.Agent(name)
		views[name] = v
		return v
	}

	// 1-4: observe attempts, timeouts, retries, readiness.
	for _, id := range ids {
		r := e.runs[id]
		before := runFingerprint(r)
		ended := terminalSteps(r)
		if t := r.Spec.Spec.RunTimeout(); t > 0 && r.StartedAt != nil && now.Sub(*r.StartedAt) > t {
			e.endUnfinishedLocked(r, ReasonRunTimeout, now)
			r.Reason = "run timeout"
		}
		e.observeLocked(r, view, cfg, now)
		e.advanceLocked(r, now)
		finishedSteps = append(finishedSteps, stepEventsSince(r, ended)...)
		if done, status := runOutcome(r); done {
			finishedRuns = append(finishedRuns, e.finishLocked(r, status, now))
			continue
		}
		if runFingerprint(r) != before {
			e.saveLocked(r)
		}
	}

	// 5: kick queued steps, oldest ready first, under both caps.
	// A step can also end at dispatch (render-failed, prompt-too-long, a
	// refused kick).
	pending := map[string]map[string]bool{}
	for id, r := range e.runs {
		pending[id] = terminalSteps(r)
	}
	e.dispatchLocked(view, cfg, now)
	for _, id := range ids {
		if r, ok := e.runs[id]; ok {
			finishedSteps = append(finishedSteps, stepEventsSince(r, pending[id])...)
		}
	}
	e.mu.Unlock()

	e.notifySteps(finishedSteps)
	for _, r := range finishedRuns {
		e.notifyRun(r)
		e.prune(r.Workflow, cfg, now)
	}
}

type stepEvent struct {
	run  Run
	step StepRun
}

// terminalSteps is the set of r's steps that have already finished.
func terminalSteps(r *Run) map[string]bool {
	out := map[string]bool{}
	for _, s := range r.Steps {
		if s.Status.Terminal() {
			out[s.ID] = true
		}
	}
	return out
}

// stepEventsSince returns one step.finished event for each step of r that
// is terminal now but was not in before. Every path that ends a step
// (report, attempt failure, render failure, retry-wait under a stop
// policy, skip, run timeout, cancel) goes through it, and a terminal step
// never changes again, so each step is notified exactly once.
func stepEventsSince(r *Run, before map[string]bool) []stepEvent {
	var out []stepEvent
	var cp *Run
	for _, s := range r.Steps {
		if !s.Status.Terminal() || before[s.ID] {
			continue
		}
		if cp == nil {
			c := cloneRun(r)
			cp = &c
		}
		out = append(out, stepEvent{run: *cp, step: *cp.Step(s.ID)})
	}
	return out
}

// observeLocked checks every active attempt of r against its agent.
func (e *Engine) observeLocked(r *Run, view func(string) AgentView, cfg Settings, now time.Time) {
	for i := range r.Steps {
		s := &r.Steps[i]
		a := s.current()
		if a == nil || !a.Status.Active() {
			continue
		}
		v := view(a.Agent)
		reason := ""
		if a.Status == AttemptDispatching {
			undelivered := false
			switch {
			case !v.LastKick.IsZero() && !v.LastKick.Before(a.DispatchedAt.Add(-dispatchClockSlack)) && !v.DispatchPending:
				a.Status, a.KickedAt = AttemptRunning, timePtr(v.LastKick)
			case !v.DispatchPending && v.DispatchError != "" && !v.DispatchQueuedAt.Before(a.DispatchedAt.Add(-dispatchClockSlack)):
				undelivered = true
			case now.Sub(a.DispatchedAt) > dispatchTimeout:
				undelivered = true
			}
			if undelivered {
				e.cooldown[a.Agent] = now.Add(deliveryCooldown)
				s.DeliveryFailures++
				if s.DeliveryFailures < maxDeliveryFailures {
					// Not the agent's failure: give the attempt back.
					s.Attempts = s.Attempts[:len(s.Attempts)-1]
					s.Status, s.ReadyAt = StepQueued, timePtr(now)
					continue
				}
				reason = ReasonDeliveryFailed
			}
		}
		if reason == "" && a.Status == AttemptRunning {
			st := r.Spec.Step(s.ID)
			timeout := cfg.DefaultStepTimeout
			if st != nil {
				timeout = st.StepTimeout(cfg.DefaultStepTimeout)
			}
			ended := !v.LastKick.IsZero() && (v.OutcomeKickAt.Equal(*a.KickedAt) || v.LastKick.After(*a.KickedAt))
			if (ended || !v.Available) && a.TurnEndedAt == nil {
				a.TurnEndedAt = timePtr(now)
			}
			switch {
			case now.Sub(*a.KickedAt) > timeout:
				reason = ReasonTimeout
			case a.TurnEndedAt != nil && now.Sub(*a.TurnEndedAt) > cfg.ReportGrace:
				switch {
				case !v.Available:
					reason = ReasonAgentUnavailable
				case v.LastKick.After(*a.KickedAt):
					reason = ReasonPreempted
				default:
					reason = ReasonNoReport
				}
			}
		}
		if reason != "" {
			e.auditf(AuditStepAttemptFinished, "", a.Agent, "workflow=%s run=%s step=%s attempt=%d status=failed reason=%s", r.Workflow, r.ID, s.ID, a.N, reason)
			e.failAttemptLocked(r, s, a, reason, now)
		}
	}
}

// advanceLocked moves steps between waiting states: retry backoff elapsed,
// dependencies met or broken, stop policy.
func (e *Engine) advanceLocked(r *Run, now time.Time) {
	order, ok := r.Spec.TopoOrder()
	if !ok {
		return
	}
	for _, id := range order {
		s := r.Step(id)
		st := r.Spec.Step(id)
		if s == nil || st == nil {
			continue
		}
		switch s.Status {
		case StepRetryWait:
			if r.Stopping {
				s.Status = StepFailed
				continue
			}
			if s.NextAttemptAt != nil && !now.Before(*s.NextAttemptAt) {
				s.Status, s.ReadyAt, s.NextAttemptAt = StepQueued, timePtr(now), nil
			}
		case StepQueued, StepAwaitingApproval:
			if r.Stopping {
				s.Status, s.Reason = StepSkipped, "run stopping after a failed step"
			}
		case StepPending:
			if r.Stopping {
				s.Status, s.Reason = StepSkipped, "run stopping after a failed step"
				continue
			}
			ready := true
			for _, d := range st.DependsOn {
				ds := r.Step(d)
				if ds == nil {
					continue
				}
				switch ds.Status {
				case StepSucceeded:
				case StepFailed, StepSkipped, StepCancelled:
					s.Status, s.Reason = StepSkipped, fmt.Sprintf("dependency %s %s", d, ds.Status)
					ready = false
				default:
					ready = false
				}
				if s.Status == StepSkipped {
					break
				}
			}
			if !ready || s.Status == StepSkipped {
				continue
			}
			if st.NeedsApproval() && s.ApprovedBy == "" {
				s.Status = StepAwaitingApproval
			} else {
				s.Status, s.ReadyAt = StepQueued, timePtr(now)
			}
		}
	}
}

// endUnfinishedLocked fails every unfinished step of r with reason (run
// timeout).
func (e *Engine) endUnfinishedLocked(r *Run, reason string, now time.Time) {
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.Status.Terminal() {
			continue
		}
		if a := s.current(); a != nil && a.Status.Active() {
			a.Status, a.Reason, a.FinishedAt = AttemptFailed, reason, timePtr(now)
			s.Status, s.Reason = StepFailed, reason
			continue
		}
		s.Status, s.Reason = StepSkipped, reason
	}
	r.Stopping = true
}

// runOutcome reports whether r has ended and how.
func runOutcome(r *Run) (bool, RunStatus) {
	allOK := true
	for _, s := range r.Steps {
		if !s.Status.Terminal() {
			return false, ""
		}
		if s.Status != StepSucceeded {
			allOK = false
		}
	}
	if allOK {
		return true, RunSucceeded
	}
	return true, RunFailed
}

// finishLocked ends r, persists it and drops it from the active set. It
// returns a copy for notification.
func (e *Engine) finishLocked(r *Run, status RunStatus, now time.Time) Run {
	r.Status, r.FinishedAt, r.PausedReason = status, timePtr(now), ""
	e.saveLocked(r)
	delete(e.runs, r.ID)
	e.auditf(AuditRunFinished, "", "", "workflow=%s run=%s status=%s", r.Workflow, r.ID, status)
	return cloneRun(r)
}

func (e *Engine) saveLocked(r *Run) {
	if err := e.store.SaveRun(r); err != nil {
		e.logger.Error("task workflows: cannot save run", "run", r.ID, "error", err)
	}
}

// queuedStep is one step waiting for an agent.
type queuedStep struct {
	run  *Run
	step *StepRun
	spec *Step
}

// dispatchLocked kicks queued steps on idle agents, oldest ready first,
// under the per-run and hive-wide caps, pausing runs whose budget is
// exhausted.
func (e *Engine) dispatchLocked(view func(string) AgentView, cfg Settings, now time.Time) {
	held := map[string]bool{}
	total := 0
	perRun := map[string]int{}
	var queue []queuedStep
	for _, r := range e.runs {
		for i := range r.Steps {
			s := &r.Steps[i]
			if a := s.current(); a != nil && a.Status.Active() {
				held[a.Agent] = true
				total++
				perRun[r.ID]++
			}
			if s.Status == StepQueued {
				queue = append(queue, queuedStep{run: r, step: s, spec: r.Spec.Step(s.ID)})
			}
		}
	}
	sort.SliceStable(queue, func(i, j int) bool {
		a, b := queue[i].step.ReadyAt, queue[j].step.ReadyAt
		if a == nil || b == nil {
			return a != nil
		}
		if !a.Equal(*b) {
			return a.Before(*b)
		}
		return queue[i].run.ID < queue[j].run.ID
	})
	budgetBlocked := map[string]bool{}
	for _, q := range queue {
		// A stopping run starts nothing new, even a step queued before a
		// render failure earlier in this loop set Stopping.
		if q.spec == nil || q.run.Status.Terminal() || q.run.Stopping {
			continue
		}
		if total >= cfg.MaxConcurrentSteps || perRun[q.run.ID] >= q.run.Spec.Spec.EffectiveConcurrency() {
			continue
		}
		cands := q.run.Spec.Candidates(q.spec)
		prev := ""
		if a := q.step.current(); a != nil {
			prev = a.Agent
		}
		agent, budgetOnly := e.pickAgent(cands, prev, held, view)
		if agent == "" {
			if budgetOnly {
				budgetBlocked[q.run.ID] = true
			}
			continue
		}
		if e.kickLocked(q.run, q.step, q.spec, agent, now) {
			held[agent] = true
			total++
			perRun[q.run.ID]++
		}
	}
	for _, r := range e.runs {
		switch {
		case budgetBlocked[r.ID] && r.Status == RunRunning:
			r.Status, r.PausedReason = RunPaused, "budget"
			e.auditf(AuditRunPaused, "", "", "workflow=%s run=%s reason=budget", r.Workflow, r.ID)
			e.saveLocked(r)
		case !budgetBlocked[r.ID] && r.Status == RunPaused:
			r.Status, r.PausedReason = RunRunning, ""
			e.saveLocked(r)
		}
	}
}

// pickAgent chooses an idle candidate not held by another attempt,
// preferring one other than prev (the agent of the failed attempt).
// budgetOnly is true when some candidate was idle but every idle one was
// over budget.
func (e *Engine) pickAgent(cands []string, prev string, held map[string]bool, view func(string) AgentView) (string, bool) {
	var free []string
	sawBudget := false
	now := e.now()
	for _, c := range cands {
		if held[c] || !view(c).Idle() || now.Before(e.cooldown[c]) {
			continue
		}
		if e.budget != nil && e.budget.Exhausted(c) {
			sawBudget = true
			continue
		}
		free = append(free, c)
	}
	if len(free) == 0 {
		return "", sawBudget
	}
	// Prefer an agent whose last turn is known to have ended, then one that
	// did not run the failed attempt.
	sort.SliceStable(free, func(i, j int) bool {
		si, sj := view(free[i]).Settled(), view(free[j]).Settled()
		if si != sj {
			return si
		}
		return free[i] != prev && free[j] == prev
	})
	return free[0], false
}

// kickLocked creates and persists an attempt, then asks the runtime to
// deliver its prompt. It reports whether the agent is now held.
func (e *Engine) kickLocked(r *Run, s *StepRun, st *Step, agent string, now time.Time) bool {
	n := len(s.Attempts) + 1
	results := map[string]string{}
	for _, o := range r.Steps {
		if o.Status == StepSucceeded {
			results[o.ID] = o.Result
		}
	}
	a := Attempt{N: n, Agent: agent, Status: AttemptDispatching, DispatchedAt: now}
	s.Attempts = append(s.Attempts, a)
	s.Status, s.ReadyAt = StepRunning, nil
	cur := s.current()
	prompt, err := StepPrompt(&r.Spec, st, RenderContext{Workflow: r.Workflow, RunID: r.ID, StepID: s.ID, Attempt: n, Params: r.Params, Results: results})
	if err != nil {
		reason := ReasonRenderFailed
		if strings.Contains(err.Error(), "kick limit") {
			reason = ReasonPromptTooLong
		}
		cur.Result = err.Error()
		// A prompt that cannot be rendered will not render on retry either.
		cur.Status, cur.Reason, cur.FinishedAt = AttemptFailed, reason, timePtr(now)
		s.Status, s.Reason = StepFailed, reason+": "+err.Error()
		if st.EffectiveOnFailure() == OnFailureStop {
			r.Stopping = true
		}
		e.saveLocked(r)
		return false
	}
	e.saveLocked(r)
	started, err := e.runtime.Kick(agent, prompt)
	switch {
	case err != nil:
		e.failAttemptLocked(r, s, cur, ReasonAgentUnavailable, now)
		cur.Result = err.Error()
		e.saveLocked(r)
		return false
	case !started:
		// Another delivery to this agent is in flight; undo and re-queue.
		s.Attempts = s.Attempts[:len(s.Attempts)-1]
		s.Status, s.ReadyAt = StepQueued, timePtr(now)
		e.saveLocked(r)
		return false
	}
	if e.budget != nil {
		e.budget.RecordKick(agent)
	}
	e.auditf(AuditStepKicked, "", agent, "workflow=%s run=%s step=%s attempt=%d", r.Workflow, r.ID, s.ID, n)
	return true
}

func (e *Engine) prune(name string, cfg Settings, now time.Time) {
	maxAge := time.Duration(cfg.RetentionDays) * 24 * time.Hour
	if _, err := e.store.Prune(name, cfg.RetentionRuns, maxAge, now); err != nil {
		e.logger.Warn("task workflows: prune failed", "workflow", name, "error", err)
	}
}

func (e *Engine) notifyRun(r Run) {
	if e.OnRunFinished != nil {
		e.OnRunFinished(r)
	}
}

func (e *Engine) notifySteps(evs []stepEvent) {
	if e.OnStepFinished == nil {
		return
	}
	for _, ev := range evs {
		e.OnStepFinished(ev.run, ev.step)
	}
}

// RecordNotification stores a notification delivery outcome on a run,
// active or finished. It is the notifier's only way to write run state, and
// it takes the engine lock like every other writer.
func (e *Engine) RecordNotification(name, id string, rec NotifyRecord) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r, ok := e.runs[id]; ok && r.Workflow == name {
		appendNotifyRecord(r, rec)
		e.saveLocked(r)
		return
	}
	// A finished run: update it in place under the store lock, so a prune
	// that already removed it is not undone.
	if err := e.store.UpdateRun(name, id, func(r *Run) { appendNotifyRecord(r, rec) }); err != nil && !errors.Is(err, ErrRunUnknown) {
		e.logger.Warn("task workflows: cannot record a notification", "run", id, "error", err)
	}
}

func appendNotifyRecord(r *Run, rec NotifyRecord) {
	r.Notifications = append(r.Notifications, rec)
	if n := len(r.Notifications); n > maxNotifyRecords {
		r.Notifications = append([]NotifyRecord(nil), r.Notifications[n-maxNotifyRecords:]...)
	}
}

// runFingerprint is a cheap change detector for deciding whether to save.
func runFingerprint(r *Run) string {
	var b strings.Builder
	b.WriteString(string(r.Status))
	for _, s := range r.Steps {
		b.WriteString("|" + s.ID + ":" + string(s.Status))
		if a := s.current(); a != nil {
			fmt.Fprintf(&b, ":%d:%s:%v:%v", a.N, a.Status, a.KickedAt != nil, a.TurnEndedAt != nil)
		}
	}
	return b.String()
}

// cloneRun deep-copies a run for use outside the lock.
func cloneRun(r *Run) Run {
	cp := *r
	cp.Params = make(map[string]string, len(r.Params))
	for k, v := range r.Params {
		cp.Params[k] = v
	}
	cp.Notifications = append([]NotifyRecord(nil), r.Notifications...)
	cp.Steps = make([]StepRun, len(r.Steps))
	for i, s := range r.Steps {
		s.Attempts = append([]Attempt(nil), s.Attempts...)
		cp.Steps[i] = s
	}
	return cp
}

// Store is the engine's store.
func (e *Engine) Store() *Store { return e.store }

// Env is the engine's validation environment.
func (e *Engine) Env() Env { return e.env() }
