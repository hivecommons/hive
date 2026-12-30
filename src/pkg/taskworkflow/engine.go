package taskworkflow

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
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
	// (workflow.tasks.max_active_runs). A workflow has at most its own
	// spec.max_active_runs of them (one when unset).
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
	// ErrResultInvalid refuses a succeeded result that does not satisfy the
	// step's result_schema; the step stays running so the agent can report
	// again.
	ErrResultInvalid = errors.New("result does not satisfy the step's result_schema")
	// ErrProgressInvalid refuses a malformed progress report.
	ErrProgressInvalid = errors.New("invalid progress report")
	// ErrProgressRateLimited refuses a progress report sent too soon after
	// the previous one.
	ErrProgressRateLimited = errors.New("progress reported too often")
	// ErrRunActive refuses a start while the workflow already has as many
	// active runs as its spec.max_active_runs allows (one by default),
	// whatever started them.
	ErrRunActive = errors.New("the workflow already has an active run")
	// ErrNotResumable refuses a resume of a run that did not fail or get
	// cancelled.
	ErrNotResumable = errors.New("only a failed or cancelled run can be resumed")
	// ErrSpecChanged refuses a resume once the workflow was saved again:
	// reused results belong to the spec they ran under.
	ErrSpecChanged = errors.New("the workflow changed since this run, so it cannot be resumed; start a new run")
	// ErrStepNotWaiting refuses a callback for a step that is not a
	// callback step in a state that can still complete.
	ErrStepNotWaiting = errors.New("step is not waiting for a callback")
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
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.admitLocked(r, trig)
}

// admitLocked applies the run caps, persists r and makes it active. The
// caps are checked under the lock with the insert, so two starts cannot
// both pass: the schedule, the API and a run-trigger token share this gate.
func (e *Engine) admitLocked(r *Run, trig Trigger) (*Run, error) {
	active := 0
	for _, ar := range e.runs {
		if ar.Workflow == r.Workflow {
			active++
		}
	}
	if active >= r.Spec.Spec.EffectiveMaxActiveRuns() {
		return nil, ErrRunActive
	}
	if len(e.runs) >= e.cfg().MaxActiveRuns {
		return nil, ErrTooManyRuns
	}
	if err := e.store.SaveRun(r); err != nil {
		return nil, err
	}
	e.runs[r.ID] = r
	e.auditf(AuditRunStarted, trig.By, "", "workflow=%s run=%s trigger=%s", r.Workflow, r.ID, trig.Kind)
	cp := cloneRun(r)
	return &cp, nil
}

// Resume continues a failed or cancelled run as a new run linked by
// resumed_from. Steps that succeeded are carried over with their results
// and do not run again; the failed step, the steps skipped or cancelled
// behind it and every always step start fresh with new attempts. It is
// refused when the run did not fail or was cancelled, or when the workflow
// was saved again since the run started.
func (e *Engine) Resume(name, id string, by string) (*Run, error) {
	return e.resume(name, id, nil, by)
}

// ResumeWithParams resumes like Resume but with modified input parameters
// (hivecommons/hive#28787): overrides replace the previous run's values by
// name and the merged set is validated against the spec exactly as a start's
// is (unknown names, constraints and size refused). A succeeded step whose
// prompt reads a param the overrides changed is not reused — its result was
// produced under the old value — so it and everything downstream of it run
// again; succeeded steps that read no changed param keep their results.
func (e *Engine) ResumeWithParams(name, id string, overrides map[string]string, by string) (*Run, error) {
	return e.resume(name, id, overrides, by)
}

func (e *Engine) resume(name, id string, overrides map[string]string, by string) (*Run, error) {
	prev, err := e.Snapshot(name, id)
	if err != nil {
		return nil, err
	}
	if prev.Status != RunFailed && prev.Status != RunCancelled {
		return nil, ErrNotResumable
	}
	def, err := e.store.Definition(name)
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrNotEnabled
	}
	if def.Revision != prev.Revision || def.Hash != prev.SpecHash {
		return nil, ErrSpecChanged
	}
	w := prev.Spec
	if diags := Validate(&w, e.env()); HasErrors(diags) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, diags[0].Detail)
	}
	// Params start from what the previous run ran with, then the overrides
	// replace values by name; ResolveParams re-checks the merged set against
	// the spec the run is resumed under (it is the same spec, so this cannot
	// change untouched values).
	given := make(map[string]string, len(prev.Params)+len(overrides))
	for k, v := range prev.Params {
		given[k] = v
	}
	for k, v := range overrides {
		given[k] = v
	}
	resolved, err := w.Spec.ResolveParams(given)
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	for k, v := range resolved {
		if prev.Params[k] != v {
			changed[k] = true
		}
	}
	now := e.now()
	r := &Run{
		ID: NewRunID(now), Workflow: name, Revision: prev.Revision, SpecHash: prev.SpecHash, Spec: w,
		Params: resolved, Trigger: Trigger{Kind: TriggerResume, By: by, ResumedFrom: id}, Status: RunRunning,
		CreatedAt: now, StartedAt: timePtr(now), ResumedFrom: id,
	}
	reused := map[string]bool{}
	order, ok := w.TopoOrder()
	if !ok {
		return nil, fmt.Errorf("%w: dependency graph is not valid", ErrInvalid)
	}
	byID := map[string]StepRun{}
	for _, sr := range prev.Steps {
		byID[sr.ID] = sr
	}
	for _, sid := range order {
		st, old := w.Step(sid), byID[sid]
		// A step is reused only when it succeeded and everything it depends
		// on is reused too; an always step reports the outcome, so it runs
		// again. A step that reads a param the overrides changed also runs
		// again: its result was produced under the old value.
		keep := st != nil && old.Status == StepSucceeded && !st.RunsAlways() && !stepReadsParam(st, changed)
		for _, d := range st.DependsOn {
			keep = keep && reused[d]
		}
		if keep {
			reused[sid] = true
		}
	}
	for _, st := range w.Spec.Steps {
		if reused[st.ID] {
			old := byID[st.ID]
			r.Steps = append(r.Steps, StepRun{ID: st.ID, Status: StepSucceeded, Result: old.Result, ResultTruncated: old.ResultTruncated, Reused: true, Reason: "reused from run " + id})
			continue
		}
		sr := StepRun{ID: st.ID, Status: StepPending}
		// An always step reruns by definition; any other succeeded step that
		// is not reused is downstream of a changed input.
		if old := byID[st.ID]; old.Status == StepSucceeded && !st.RunsAlways() && len(changed) > 0 {
			sr.Reason = "runs again: an input it used changed since run " + id
		}
		r.Steps = append(r.Steps, sr)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.admitLocked(r, r.Trigger)
}

// stepReadsParam reports whether st's prompt substitutes one of names. A
// step that reads a changed param must run again on a resume with modified
// inputs; validation already guarantees a step reading another step's result
// depends on it, so the effect carries through depends_on.
func stepReadsParam(st *Step, names map[string]bool) bool {
	if len(names) == 0 {
		return false
	}
	refs, _ := templateRefs(st.Prompt)
	for _, ref := range refs {
		if ref.kind == refParam && names[ref.name] {
			return true
		}
	}
	return false
}

// ActiveRunCount is how many runs of name have not ended.
func (e *Engine) ActiveRunCount(name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, r := range e.runs {
		if r.Workflow == name {
			n++
		}
	}
	return n
}

// CompleteWait finishes a callback step on an authenticated external
// call. The first completion wins; repeating it with the same outcome
// returns replayed true and changes nothing, while a conflicting repeat is
// refused. A step that is not a callback step, or has not started waiting
// yet, is refused with ErrStepNotWaiting.
func (e *Engine) CompleteWait(name, runID, stepID string, succeeded bool, result, by string) (replayed bool, err error) {
	e.mu.Lock()
	r, ok := e.runs[runID]
	if !ok || r.Workflow != name {
		e.mu.Unlock()
		run, serr := e.store.Run(name, runID)
		if serr != nil {
			return false, serr
		}
		return e.replayWait(run, stepID, succeeded)
	}
	s, st := r.Step(stepID), r.Spec.Step(stepID)
	if s == nil || st == nil || !st.IsWait() {
		e.mu.Unlock()
		return false, ErrStepNotWaiting
	}
	if s.Status.Terminal() {
		cp := cloneRun(r)
		e.mu.Unlock()
		return e.replayWait(&cp, stepID, succeeded)
	}
	a := s.current()
	if s.Status != StepRunning || a == nil || !a.Status.Active() {
		e.mu.Unlock()
		return false, ErrStepNotWaiting
	}
	if succeeded && st != nil {
		if err := ValidateResult(st.ResultSchema, result); err != nil {
			e.mu.Unlock()
			return false, fmt.Errorf("%w: %v", ErrResultInvalid, err)
		}
	}
	now := e.now()
	res, trunc := truncateResult(result)
	a.Result, a.ResultTruncated = res, trunc
	var done *StepRun
	if succeeded {
		a.Status, a.FinishedAt = AttemptSucceeded, timePtr(now)
		s.Status, s.Result, s.ResultTruncated, s.Reason = StepSucceeded, res, trunc, ""
		done = s
	} else {
		done = e.failAttemptLocked(r, s, a, ReasonReportedFailed, now)
	}
	e.auditf(AuditStepAttemptFinished, by, "", "workflow=%s run=%s step=%s attempt=%d status=%s", r.Workflow, r.ID, s.ID, a.N, a.Status)
	err = e.store.SaveRun(r)
	var event stepEvent
	if done != nil {
		event = newStepEvent(r, done)
	}
	e.mu.Unlock()
	if done != nil {
		e.notifyStep(event.run, event.step)
	}
	return false, err
}

// replayWait answers a completion for a step that already ended: the same
// outcome is an idempotent replay, anything else a conflict.
func (e *Engine) replayWait(r *Run, stepID string, succeeded bool) (bool, error) {
	s, st := r.Step(stepID), r.Spec.Step(stepID)
	if s == nil || st == nil || !st.IsWait() {
		return false, ErrStepNotWaiting
	}
	switch {
	case s.Status == StepSucceeded && succeeded, s.Status == StepFailed && !succeeded && s.Reason == ReasonReportedFailed:
		return true, nil
	case s.Status.Terminal():
		return false, fmt.Errorf("%w: step already ended %s", ErrStepNotWaiting, s.Status)
	}
	return false, ErrStepNotWaiting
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
	var cancelled []string
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.Status.Terminal() {
			continue
		}
		if a := s.current(); a != nil && a.Status.Active() {
			a.Status, a.Reason, a.FinishedAt = AttemptCancelled, ReasonCancelled, timePtr(now)
		}
		s.Status, s.Reason = StepCancelled, "run cancelled"
		cancelled = append(cancelled, s.ID)
	}
	r.Reason = "cancelled by " + by
	finished := e.finishLocked(r, RunCancelled, now)
	e.auditf(AuditRunCancelled, by, "", "workflow=%s run=%s", name, id)
	e.mu.Unlock()
	for _, id := range cancelled {
		e.notifyStep(finished, *finished.Step(id))
	}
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
	if rep.Succeeded {
		if st := r.Spec.Step(rep.StepID); st != nil {
			if err := ValidateResult(st.ResultSchema, rep.Result); err != nil {
				e.mu.Unlock()
				return fmt.Errorf("%w: %v", ErrResultInvalid, err)
			}
		}
	}
	now := e.now()
	if a.KickedAt == nil {
		// The report proves delivery even if the runner has not seen it yet.
		a.KickedAt = timePtr(now)
	}
	res, trunc := truncateResult(rep.Result)
	a.Result, a.ResultTruncated = res, trunc
	var stepDone *StepRun
	if rep.Succeeded {
		a.Status, a.FinishedAt = AttemptSucceeded, timePtr(now)
		s.Status, s.Result, s.ResultTruncated, s.Reason = StepSucceeded, res, trunc, ""
		stepDone = s
	} else {
		stepDone = e.failAttemptLocked(r, s, a, ReasonReportedFailed, now)
	}
	e.auditf(AuditStepAttemptFinished, "", rep.Agent, "workflow=%s run=%s step=%s attempt=%d status=%s", r.Workflow, r.ID, s.ID, a.N, a.Status)
	err := e.store.SaveRun(r)
	var event stepEvent
	if stepDone != nil {
		event = newStepEvent(r, stepDone)
	}
	e.mu.Unlock()
	if stepDone != nil {
		e.notifyStep(event.run, event.step)
	}
	return err
}

// Progress limits.
const (
	// MaxProgressMessageBytes caps a progress message.
	MaxProgressMessageBytes = 500
	// MaxProgressURLBytes caps a progress log link.
	MaxProgressURLBytes = 2048
	// MinProgressInterval is the least time between two progress reports of
	// one attempt; a faster report is refused with ErrProgressRateLimited.
	MinProgressInterval = 2 * time.Second
)

// ProgressReport is a hive-step-progress report; Agent is attributed the
// same way as a Report's.
type ProgressReport struct {
	Agent   string
	RunID   string
	StepID  string
	Attempt int
	Message string
	// Percent is 0 to 100, or nil.
	Percent *int
	LogURL  string
}

// ApplyProgress stores the latest progress on the step's running attempt.
// It is accepted under the same conditions as a report. It never changes
// the step's status or its timeout.
func (e *Engine) ApplyProgress(p ProgressReport) error {
	msg := strings.TrimSpace(p.Message)
	switch {
	case msg == "" && p.Percent == nil && p.LogURL == "":
		return fmt.Errorf("%w: give a message, a percent or a log url", ErrProgressInvalid)
	case len(msg) > MaxProgressMessageBytes:
		return fmt.Errorf("%w: message is longer than %d bytes", ErrProgressInvalid, MaxProgressMessageBytes)
	case !utf8.ValidString(msg) || strings.ContainsFunc(msg, func(r rune) bool { return unicode.IsControl(r) }):
		return fmt.Errorf("%w: message must be printable text on one line", ErrProgressInvalid)
	case p.Percent != nil && (*p.Percent < 0 || *p.Percent > 100):
		return fmt.Errorf("%w: percent must be between 0 and 100", ErrProgressInvalid)
	}
	if p.LogURL != "" {
		u, err := url.Parse(p.LogURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(p.LogURL) > MaxProgressURLBytes {
			return fmt.Errorf("%w: log url must be an http or https link of at most %d bytes", ErrProgressInvalid, MaxProgressURLBytes)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	refuse := func(reason string) error {
		return fmt.Errorf("%w: %s", ErrReportNoAttempt, reason)
	}
	r, ok := e.runs[p.RunID]
	if !ok {
		return refuse("run is not active")
	}
	s := r.Step(p.StepID)
	if s == nil {
		return refuse("unknown step")
	}
	a := s.current()
	switch {
	case a == nil || a.N != p.Attempt:
		return refuse("attempt is not the step's current attempt")
	case !a.Status.Active():
		return refuse("attempt has already finished")
	case a.Agent != p.Agent:
		return refuse(fmt.Sprintf("attempt was kicked on %s, not %s", a.Agent, p.Agent))
	}
	now := e.now()
	if a.Progress != nil && now.Sub(a.Progress.At) < MinProgressInterval {
		return fmt.Errorf("%w: at most one report every %s", ErrProgressRateLimited, MinProgressInterval)
	}
	if a.KickedAt == nil {
		a.KickedAt = timePtr(now)
	}
	// A report that omits a field keeps the previous value, so a step can
	// send a bare percent after a message.
	next := Progress{Message: msg, Percent: p.Percent, LogURL: p.LogURL, At: now}
	if a.Progress != nil {
		if next.Message == "" {
			next.Message = a.Progress.Message
		}
		if next.Percent == nil {
			next.Percent = a.Progress.Percent
		}
		if next.LogURL == "" {
			next.LogURL = a.Progress.LogURL
		}
	}
	a.Progress = &next
	return e.store.SaveRun(r)
}

// failAttemptLocked ends an attempt as failed and moves its step to
// retry-wait or failed. It returns the step when the step itself finished.
func (e *Engine) failAttemptLocked(r *Run, s *StepRun, a *Attempt, reason string, now time.Time) *StepRun {
	a.Status, a.Reason, a.FinishedAt = AttemptFailed, reason, timePtr(now)
	st := r.Spec.Step(s.ID)
	if st != nil && a.N < st.MaxAttempts() && (!r.Stopping || st.RunsAlways()) {
		s.Status, s.Reason = StepRetryWait, reason
		s.NextAttemptAt = timePtr(now.Add(st.BackoffBefore(a.N + 1)))
		return nil
	}
	s.Status, s.Reason = StepFailed, reason
	if st == nil || st.EffectiveOnFailure() == OnFailureStop {
		r.Stopping = true
	}
	return s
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
		if t := r.Spec.Spec.RunTimeout(); t > 0 && r.StartedAt != nil && now.Sub(*r.StartedAt) > t {
			finishedSteps = append(finishedSteps, e.endUnfinishedLocked(r, ReasonRunTimeout, now)...)
			r.Reason = "run timeout"
		}
		finishedSteps = append(finishedSteps, e.observeLocked(r, view, cfg, now)...)
		finishedSteps = append(finishedSteps, e.advanceLocked(r, now)...)
		if done, status := runOutcome(r); done {
			finishedRuns = append(finishedRuns, e.finishLocked(r, status, now))
			continue
		}
		if runFingerprint(r) != before {
			e.saveLocked(r)
		}
	}

	// 5: kick queued steps, oldest ready first, under both caps.
	finishedSteps = append(finishedSteps, e.dispatchLocked(view, cfg, now)...)
	e.mu.Unlock()

	for _, ev := range finishedSteps {
		e.notifyStep(ev.run, ev.step)
	}
	for _, r := range finishedRuns {
		e.notifyRun(r)
		e.prune(r.Workflow, cfg, now)
	}
}

type stepEvent struct {
	run  Run
	step StepRun
}

func newStepEvent(r *Run, s *StepRun) stepEvent {
	copy := cloneRun(r)
	return stepEvent{run: copy, step: *copy.Step(s.ID)}
}

// observeLocked checks every active attempt of r against its agent.
func (e *Engine) observeLocked(r *Run, view func(string) AgentView, cfg Settings, now time.Time) []stepEvent {
	var out []stepEvent
	for i := range r.Steps {
		s := &r.Steps[i]
		a := s.current()
		if a == nil || !a.Status.Active() {
			continue
		}
		if st := r.Spec.Step(s.ID); st != nil && st.IsWait() {
			if a.KickedAt != nil && now.Sub(*a.KickedAt) > st.StepTimeout(cfg.DefaultStepTimeout) {
				e.auditf(AuditStepAttemptFinished, "", "", "workflow=%s run=%s step=%s attempt=%d status=failed reason=%s", r.Workflow, r.ID, s.ID, a.N, ReasonTimeout)
				if done := e.failAttemptLocked(r, s, a, ReasonTimeout, now); done != nil {
					out = append(out, newStepEvent(r, done))
				}
			}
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
			if done := e.failAttemptLocked(r, s, a, reason, now); done != nil {
				out = append(out, newStepEvent(r, done))
			}
		}
	}
	return out
}

// advanceLocked moves steps between waiting states: retry backoff elapsed,
// dependencies met or broken, stop policy.
func (e *Engine) advanceLocked(r *Run, now time.Time) []stepEvent {
	order, ok := r.Spec.TopoOrder()
	if !ok {
		return nil
	}
	var out []stepEvent
	for _, id := range order {
		s := r.Step(id)
		st := r.Spec.Step(id)
		if s == nil || st == nil {
			continue
		}
		switch s.Status {
		case StepRetryWait:
			if r.Stopping && !st.RunsAlways() {
				s.Status = StepFailed
				out = append(out, newStepEvent(r, s))
				continue
			}
			if s.NextAttemptAt != nil && !now.Before(*s.NextAttemptAt) {
				s.Status, s.ReadyAt, s.NextAttemptAt = StepQueued, timePtr(now), nil
			}
		case StepQueued, StepAwaitingApproval:
			if r.Stopping && !st.RunsAlways() {
				s.Status, s.Reason = StepSkipped, "run stopping after a failed step"
				out = append(out, newStepEvent(r, s))
			}
		case StepPending:
			if r.Stopping && !st.RunsAlways() {
				s.Status, s.Reason = StepSkipped, "run stopping after a failed step"
				out = append(out, newStepEvent(r, s))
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
					if st.RunsAlways() {
						// An always step waits for the end, not the success.
						continue
					}
					s.Status, s.Reason = StepSkipped, fmt.Sprintf("dependency %s %s", d, ds.Status)
					out = append(out, newStepEvent(r, s))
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
			switch {
			case st.IsWait():
				// No agent to kick: the step waits from now, and its timeout
				// counts from now.
				s.Status, s.ReadyAt = StepRunning, nil
				s.Attempts = append(s.Attempts, Attempt{N: 1, Status: AttemptRunning, DispatchedAt: now, KickedAt: timePtr(now)})
			case st.NeedsApproval() && s.ApprovedBy == "":
				s.Status = StepAwaitingApproval
			default:
				s.Status, s.ReadyAt = StepQueued, timePtr(now)
			}
		}
	}
	return out
}

// endUnfinishedLocked fails every unfinished step of r with reason (run
// timeout).
func (e *Engine) endUnfinishedLocked(r *Run, reason string, now time.Time) []stepEvent {
	var out []stepEvent
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.Status.Terminal() {
			continue
		}
		if a := s.current(); a != nil && a.Status.Active() {
			a.Status, a.Reason, a.FinishedAt = AttemptFailed, reason, timePtr(now)
			s.Status, s.Reason = StepFailed, reason
		} else {
			s.Status, s.Reason = StepSkipped, reason
		}
		out = append(out, newStepEvent(r, s))
	}
	r.Stopping = true
	return out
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
func (e *Engine) dispatchLocked(view func(string) AgentView, cfg Settings, now time.Time) []stepEvent {
	var out []stepEvent
	held := map[string]bool{}
	total := 0
	perRun := map[string]int{}
	var queue []queuedStep
	for _, r := range e.runs {
		for i := range r.Steps {
			s := &r.Steps[i]
			if a := s.current(); a != nil && a.Status.Active() && a.Agent != "" {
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
		if q.spec == nil || q.run.Status.Terminal() || (q.run.Stopping && !q.spec.RunsAlways()) {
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
		} else if q.step.Status.Terminal() {
			out = append(out, newStepEvent(q.run, q.step))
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
	return out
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
	results, statuses, reasons := map[string]string{}, map[string]string{}, map[string]string{}
	for _, o := range r.Steps {
		if !o.Status.Terminal() {
			continue
		}
		statuses[o.ID], reasons[o.ID] = string(o.Status), o.Reason
		// Only an always step may read the result of a step that did not
		// succeed: it reports on them.
		switch {
		case o.Status == StepSucceeded:
			results[o.ID] = o.Result
		case st.RunsAlways():
			// A failed step keeps its report on its last attempt.
			results[o.ID] = o.Result
			if c := o.current(); o.Result == "" && c != nil {
				results[o.ID] = c.Result
			}
		}
	}
	a := Attempt{N: n, Agent: agent, Status: AttemptDispatching, DispatchedAt: now}
	s.Attempts = append(s.Attempts, a)
	s.Status, s.ReadyAt = StepRunning, nil
	cur := s.current()
	prompt, err := StepPrompt(&r.Spec, st, RenderContext{Workflow: r.Workflow, RunID: r.ID, StepID: s.ID, Attempt: n, Params: r.Params, Results: results, Statuses: statuses, Reasons: reasons})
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

func (e *Engine) notifyStep(r Run, s StepRun) {
	if e.OnStepFinished != nil {
		e.OnStepFinished(r, s)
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
