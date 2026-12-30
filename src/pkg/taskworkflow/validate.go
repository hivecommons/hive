package taskworkflow

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/robfig/cron/v3"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Diagnostic codes. They share workflowmodel.Diagnostic's shape so the
// editor shows them the same way as a model's Compile diagnostics.
const (
	CodeInvalid           = "task-invalid"
	CodeBadName           = "task-bad-name"
	CodeDuplicateStep     = "task-duplicate-step"
	CodeUnknownDep        = "task-unknown-dep"
	CodeCycle             = "task-cycle"
	CodeNoAgent           = "task-no-agent"
	CodeUnknownAgent      = "task-unknown-agent"
	CodeUnknownPool       = "task-unknown-pool"
	CodeBadTemplate       = "task-bad-template"
	CodeMissingParam      = "task-missing-param"
	CodeBadSchedule       = "task-bad-schedule"
	CodeLimit             = "task-limit"
	CodeBadDuration       = "task-bad-duration"
	CodeBadNotify         = "task-bad-notify"
	CodeBadField          = "task-bad-field"
	CodeAgentHasCadence   = "task-agent-has-cadence"
	CodeSandboxAgent      = "task-sandbox-agent"
	CodeDuplicateParam    = "task-duplicate-param"
	CodeEmptyPool         = "task-empty-pool"
	CodeDuplicatePoolItem = "task-duplicate-pool-member"
)

// Limits (src/docs/design/task-workflows.md, "Limits").
const (
	MaxSteps         = 50
	MaxParams        = 32
	MaxDependsOn     = 50
	MaxPromptLen     = 8000
	MaxAttemptsLimit = 10
	MinStepTimeout   = time.Minute
	MaxStepTimeout   = 24 * time.Hour
	MaxRunTimeout    = 7 * 24 * time.Hour
	MaxPoolMembers   = 16
	MaxConcurrency   = 50
	// MaxActiveRunsPerWorkflow matches the hive-wide cap's ceiling
	// (config.MaxWorkflowTasksMaxActiveRuns); the engine applies the
	// configured hive cap on top.
	MaxActiveRunsPerWorkflow = 256
	MaxResultBytes           = 16 * 1024
	MaxNameLen               = 63
	MaxDescriptionLen        = 1000
	MaxBackoffLimit          = 24 * time.Hour
	MaxBackoffFactor         = 10.0
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// reservedNames are route segments under /api/task-workflows. A workflow
// named "hooks" would put its owner routes under the token-only public
// prefix, so these names are refused.
var reservedNames = map[string]bool{"hooks": true, "validate": true, "settings": true, "import": true}

// ReservedName reports whether name cannot be a workflow name.
func ReservedName(name string) bool { return reservedNames[name] }

// paramNameRe allows the identifiers a template can reference.
var paramNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)

// cronParser is the five-field parser governor cadences use
// (pkg/config/cadence.go).
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// Env is what validation needs to know about the hive. Every func may be
// nil, which skips that check (a draft validated without a hive).
type Env struct {
	// AgentExists reports whether a configured agent has this name.
	AgentExists func(name string) bool
	// AgentHasCadence reports whether the agent also runs on an active
	// governor cadence, so ordinary work competes with workflow steps.
	AgentHasCadence func(name string) bool
	// AgentSandboxed reports whether the agent runs sandboxed kicks.
	AgentSandboxed func(name string) bool
}

// Validate checks a workflow and returns its diagnostics, errors first. A
// workflow with any error must not be enabled.
func Validate(w *TaskWorkflow, env Env) []workflowmodel.Diagnostic {
	v := &validator{w: w, env: env}
	v.run()
	sort.SliceStable(v.diags, func(i, j int) bool {
		return v.diags[i].Severity == workflowmodel.DiagError && v.diags[j].Severity != workflowmodel.DiagError
	})
	return v.diags
}

// HasErrors reports whether diags holds an error.
func HasErrors(diags []workflowmodel.Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == workflowmodel.DiagError {
			return true
		}
	}
	return false
}

type validator struct {
	w     *TaskWorkflow
	env   Env
	diags []workflowmodel.Diagnostic
}

func (v *validator) errorf(code, subject, format string, args ...any) {
	v.diags = append(v.diags, workflowmodel.Diagnostic{Code: code, Severity: workflowmodel.DiagError, Subject: subject, Detail: fmt.Sprintf(format, args...)})
}

func (v *validator) warnf(code, subject, format string, args ...any) {
	v.diags = append(v.diags, workflowmodel.Diagnostic{Code: code, Severity: workflowmodel.DiagWarning, Subject: subject, Detail: fmt.Sprintf(format, args...)})
}

func (v *validator) run() {
	w := v.w
	if w == nil {
		v.errorf(CodeInvalid, "", "no workflow")
		return
	}
	if w.APIVersion != APIVersion {
		v.errorf(CodeInvalid, "apiVersion", "apiVersion must be %q, got %q", APIVersion, w.APIVersion)
	}
	if w.Kind != Kind {
		v.errorf(CodeInvalid, "kind", "kind must be %q, got %q", Kind, w.Kind)
	}
	if !idRe.MatchString(w.Metadata.Name) {
		v.errorf(CodeBadName, "metadata.name", "name %q must be lower-case letters, digits and hyphens, at most %d characters", w.Metadata.Name, MaxNameLen)
	} else if ReservedName(w.Metadata.Name) {
		v.errorf(CodeBadName, "metadata.name", "name %q is reserved by the task workflow API", w.Metadata.Name)
	}
	if utf8.RuneCountInString(w.Metadata.Description) > MaxDescriptionLen {
		v.errorf(CodeLimit, "metadata.description", "description is longer than %d characters", MaxDescriptionLen)
	}
	params := v.checkParams()
	v.checkPools()
	v.checkSpecFields()
	steps := v.checkSteps()
	v.checkGraph(steps)
	v.checkTemplates(params, steps)
	v.checkSchedule(params)
	v.checkNotify()
}

func (v *validator) checkParams() map[string]Param {
	ps := v.w.Spec.Params
	if len(ps) > MaxParams {
		v.errorf(CodeLimit, "spec.params", "%d params, at most %d", len(ps), MaxParams)
	}
	out := make(map[string]Param, len(ps))
	for _, p := range ps {
		if !paramNameRe.MatchString(p.Name) {
			v.errorf(CodeBadField, "params."+p.Name, "param name %q must start with a letter or underscore and use letters, digits, _ or -", p.Name)
			continue
		}
		if _, dup := out[p.Name]; dup {
			v.errorf(CodeDuplicateParam, "params."+p.Name, "param %q is declared twice", p.Name)
			continue
		}
		if utf8.RuneCountInString(p.DisplayName) > MaxNameLen {
			v.errorf(CodeLimit, "params."+p.Name, "param %q display_name is longer than %d characters", p.Name, MaxNameLen)
		}
		if utf8.RuneCountInString(p.Group) > MaxNameLen {
			v.errorf(CodeLimit, "params."+p.Name, "param %q group is longer than %d characters", p.Name, MaxNameLen)
		}
		v.checkParamConstraints(p)
		out[p.Name] = p
	}
	return out
}

// MaxParamEnum and MaxParamPatternLen bound a param's constraints.
const (
	MaxParamEnum       = 64
	MaxParamPatternLen = 512
)

func (v *validator) checkParamConstraints(p Param) {
	subject := "params." + p.Name
	if len(p.Enum) > MaxParamEnum {
		v.errorf(CodeLimit, subject, "param %q has %d enum values, at most %d", p.Name, len(p.Enum), MaxParamEnum)
	}
	seen := map[string]bool{}
	for _, e := range p.Enum {
		if seen[e] {
			v.errorf(CodeBadField, subject, "param %q lists enum value %q twice", p.Name, e)
		}
		seen[e] = true
	}
	if len(p.Pattern) > MaxParamPatternLen {
		v.errorf(CodeLimit, subject, "param %q pattern is longer than %d characters", p.Name, MaxParamPatternLen)
		return
	}
	if p.Pattern != "" {
		if _, err := regexp.Compile(p.Pattern); err != nil {
			v.errorf(CodeBadField, subject, "param %q pattern is not a valid expression: %v", p.Name, err)
			return
		}
	}
	if p.Default != "" {
		if err := p.checkConstraints(p.Default); err != nil {
			v.errorf(CodeBadField, subject, "default does not satisfy the constraints: %v", err)
		}
	}
}

func (v *validator) checkPools() {
	names := make([]string, 0, len(v.w.Spec.Pools))
	for n := range v.w.Spec.Pools {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		members := v.w.Spec.Pools[n]
		subject := "pools." + n
		if !idRe.MatchString(n) {
			v.errorf(CodeBadName, subject, "pool name %q must be lower-case letters, digits and hyphens", n)
		}
		if len(members) == 0 {
			v.errorf(CodeEmptyPool, subject, "pool %q has no members", n)
		}
		if len(members) > MaxPoolMembers {
			v.errorf(CodeLimit, subject, "pool %q has %d members, at most %d", n, len(members), MaxPoolMembers)
		}
		seen := map[string]bool{}
		for _, m := range members {
			if seen[m] {
				v.errorf(CodeDuplicatePoolItem, subject, "agent %q is listed twice in pool %q", m, n)
				continue
			}
			seen[m] = true
			v.checkAgent(subject, m)
		}
	}
}

func (v *validator) checkAgent(subject, name string) {
	if v.env.AgentExists != nil && !v.env.AgentExists(name) {
		v.errorf(CodeUnknownAgent, subject, "agent %q is not configured on this hive", name)
		return
	}
	if v.env.AgentHasCadence != nil && v.env.AgentHasCadence(name) {
		v.warnf(CodeAgentHasCadence, subject, "agent %q also runs on a governor cadence, so its ordinary work competes with workflow steps; a dedicated agent with its cadence paused is recommended", name)
	}
	if v.env.AgentSandboxed != nil && v.env.AgentSandboxed(name) {
		v.warnf(CodeSandboxAgent, subject, "agent %q runs sandboxed kicks; its steps report through the sandbox request spool", name)
	}
}

func (v *validator) checkSpecFields() {
	s := v.w.Spec
	if s.Concurrency < 0 || s.Concurrency > MaxConcurrency {
		v.errorf(CodeLimit, "spec.concurrency", "concurrency must be between 1 and %d (0 means %d)", MaxConcurrency, DefaultConcurrency)
	}
	if s.MaxActiveRuns < 0 || s.MaxActiveRuns > MaxActiveRunsPerWorkflow {
		v.errorf(CodeLimit, "spec.max_active_runs", "max_active_runs must be between 1 and %d (0 means 1)", MaxActiveRunsPerWorkflow)
	}
	if strings.TrimSpace(s.Timeout) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(s.Timeout))
		switch {
		case err != nil || d <= 0:
			v.errorf(CodeBadDuration, "spec.timeout", "run timeout %q is not a positive duration", s.Timeout)
		case d > MaxRunTimeout:
			v.errorf(CodeLimit, "spec.timeout", "run timeout %s is over the limit of %s", d, MaxRunTimeout)
		}
	}
}

// checkSteps checks each step on its own and returns the steps by id (first
// declaration wins for duplicates).
func (v *validator) checkSteps() map[string]*Step {
	steps := v.w.Spec.Steps
	if len(steps) == 0 {
		v.errorf(CodeInvalid, "spec.steps", "a task workflow needs at least one step")
	}
	if len(steps) > MaxSteps {
		v.errorf(CodeLimit, "spec.steps", "%d steps, at most %d", len(steps), MaxSteps)
	}
	byID := make(map[string]*Step, len(steps))
	for i := range steps {
		st := &steps[i]
		subject := "steps." + st.ID
		if !idRe.MatchString(st.ID) {
			v.errorf(CodeBadName, subject, "step id %q must be lower-case letters, digits and hyphens, at most %d characters", st.ID, MaxNameLen)
		}
		if _, dup := byID[st.ID]; dup {
			v.errorf(CodeDuplicateStep, subject, "step id %q is used twice", st.ID)
			continue
		}
		byID[st.ID] = st
		switch st.Run {
		case "":
		case RunAlways:
			if len(st.DependsOn) == 0 {
				v.errorf(CodeBadField, subject, "step %q sets run: %s but has no depends_on; an always step needs dependencies to wait for", st.ID, RunAlways)
			}
		default:
			v.errorf(CodeBadField, subject, "step %q run %q must be empty or %q", st.ID, st.Run, RunAlways)
		}
		switch st.Wait {
		case "":
			v.checkAgentSteps(subject, st)
		case WaitCallback:
			v.checkWaitStep(subject, st)
		default:
			v.errorf(CodeBadField, subject, "step %q wait %q must be empty or %q", st.ID, st.Wait, WaitCallback)
		}
		if len(st.ResultSchema) > 0 {
			if why := checkSchema(st.ResultSchema, 0); why != "" {
				v.errorf(CodeBadField, subject, "step %q result_schema is not usable: %s", st.ID, why)
			}
		}
		if utf8.RuneCountInString(st.Prompt) > MaxPromptLen {
			v.errorf(CodeLimit, subject, "step %q prompt is longer than %d characters", st.ID, MaxPromptLen)
		}
		if len(st.DependsOn) > MaxDependsOn {
			v.errorf(CodeLimit, subject, "step %q depends on %d steps, at most %d", st.ID, len(st.DependsOn), MaxDependsOn)
		}
		if strings.TrimSpace(st.Timeout) != "" {
			d, err := time.ParseDuration(strings.TrimSpace(st.Timeout))
			switch {
			case err != nil:
				v.errorf(CodeBadDuration, subject, "step %q timeout %q is not a duration", st.ID, st.Timeout)
			case d < MinStepTimeout || d > MaxStepTimeout:
				v.errorf(CodeLimit, subject, "step %q timeout %s must be between %s and %s", st.ID, d, MinStepTimeout, MaxStepTimeout)
			}
		}
		switch st.OnFailure {
		case "", OnFailureStop, OnFailureContinue:
		default:
			v.errorf(CodeBadField, subject, "step %q on_failure %q must be %q or %q", st.ID, st.OnFailure, OnFailureStop, OnFailureContinue)
		}
		switch st.Approval {
		case "", ApprovalRequired:
		default:
			v.errorf(CodeBadField, subject, "step %q approval %q must be empty or %q", st.ID, st.Approval, ApprovalRequired)
		}
		v.checkRetry(subject, st)
	}
	return byID
}

// checkAgentSteps checks the agent, pool and prompt of an agent step.
func (v *validator) checkAgentSteps(subject string, st *Step) {
	switch {
	case st.Agent == "" && st.Pool == "":
		v.errorf(CodeNoAgent, subject, "step %q needs an agent or a pool", st.ID)
	case st.Agent != "" && st.Pool != "":
		v.errorf(CodeNoAgent, subject, "step %q sets both agent and pool; set one", st.ID)
	case st.Agent != "":
		v.checkAgent(subject, st.Agent)
	default:
		if _, ok := v.w.Spec.Pools[st.Pool]; !ok {
			v.errorf(CodeUnknownPool, subject, "step %q uses pool %q, which spec.pools does not declare", st.ID, st.Pool)
		}
	}
	if strings.TrimSpace(st.Prompt) == "" {
		v.errorf(CodeInvalid, subject, "step %q has no prompt", st.ID)
	}
}

// checkWaitStep refuses the fields a callback step cannot use: it runs on
// no agent, so it has no prompt, approval or retry.
func (v *validator) checkWaitStep(subject string, st *Step) {
	if st.Agent != "" || st.Pool != "" || strings.TrimSpace(st.Prompt) != "" {
		v.errorf(CodeBadField, subject, "step %q waits for a callback, so it takes no agent, pool or prompt", st.ID)
	}
	if st.Approval != "" || st.Retry != nil {
		v.errorf(CodeBadField, subject, "step %q waits for a callback, so it takes no approval or retry", st.ID)
	}
}

func (v *validator) checkRetry(subject string, st *Step) {
	r := st.Retry
	if r == nil {
		return
	}
	if r.MaxAttempts < 0 || r.MaxAttempts > MaxAttemptsLimit {
		v.errorf(CodeLimit, subject, "step %q retry.max_attempts %d must be between 1 and %d", st.ID, r.MaxAttempts, MaxAttemptsLimit)
	}
	for _, f := range []struct{ field, val string }{{"backoff", r.Backoff}, {"max_backoff", r.MaxBackoff}} {
		field, val := f.field, f.val
		if strings.TrimSpace(val) == "" {
			continue
		}
		d, err := time.ParseDuration(strings.TrimSpace(val))
		switch {
		case err != nil || d < 0:
			v.errorf(CodeBadDuration, subject, "step %q retry.%s %q is not a duration", st.ID, field, val)
		case d > MaxBackoffLimit:
			v.errorf(CodeLimit, subject, "step %q retry.%s %s is over %s", st.ID, field, d, MaxBackoffLimit)
		}
	}
	if r.Factor != 0 && (r.Factor < 1 || r.Factor > MaxBackoffFactor) {
		v.errorf(CodeLimit, subject, "step %q retry.factor %g must be between 1 and %g", st.ID, r.Factor, MaxBackoffFactor)
	}
}

// checkGraph reports unknown dependencies and cycles.
func (v *validator) checkGraph(byID map[string]*Step) {
	for _, st := range v.w.Spec.Steps {
		seen := map[string]bool{}
		for _, d := range st.DependsOn {
			if seen[d] {
				v.errorf(CodeBadField, "steps."+st.ID, "step %q lists dependency %q twice", st.ID, d)
				continue
			}
			seen[d] = true
			if d == st.ID {
				v.errorf(CodeCycle, "steps."+st.ID, "step %q depends on itself", st.ID)
				continue
			}
			if _, ok := byID[d]; !ok {
				v.errorf(CodeUnknownDep, "steps."+st.ID, "step %q depends on unknown step %q", st.ID, d)
			}
		}
	}
	if cyc := findCycle(v.w.Spec.Steps, byID); len(cyc) > 0 {
		v.errorf(CodeCycle, "steps."+cyc[0], "dependency cycle: %s", strings.Join(cyc, " -> "))
	}
}

// findCycle returns one cycle (first node repeated at the end), or nil. Self
// loops and unknown dependencies are reported elsewhere and ignored here.
func findCycle(steps []Step, byID map[string]*Step) []string {
	const (
		white = iota
		grey
		black
	)
	color := make(map[string]int, len(byID))
	var stack []string
	var cycle []string
	var visit func(id string) bool
	visit = func(id string) bool {
		color[id] = grey
		stack = append(stack, id)
		for _, d := range byID[id].DependsOn {
			if d == id {
				continue
			}
			if _, ok := byID[d]; !ok {
				continue
			}
			switch color[d] {
			case grey:
				for i, s := range stack {
					if s == d {
						cycle = append(append([]string(nil), stack[i:]...), d)
						return true
					}
				}
			case white:
				if visit(d) {
					return true
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[id] = black
		return false
	}
	for _, st := range steps {
		if byID[st.ID] == nil {
			continue
		}
		if color[st.ID] == white && visit(st.ID) {
			return cycle
		}
	}
	return nil
}

// Ancestors returns every step id st depends on, directly or transitively.
// Unknown ids and cycles are tolerated (validation reports them).
func (w *TaskWorkflow) Ancestors(id string) map[string]bool {
	byID := make(map[string]*Step, len(w.Spec.Steps))
	for i := range w.Spec.Steps {
		if _, dup := byID[w.Spec.Steps[i].ID]; !dup {
			byID[w.Spec.Steps[i].ID] = &w.Spec.Steps[i]
		}
	}
	out := map[string]bool{}
	var walk func(string)
	walk = func(s string) {
		st, ok := byID[s]
		if !ok {
			return
		}
		for _, d := range st.DependsOn {
			if out[d] {
				continue
			}
			out[d] = true
			walk(d)
		}
	}
	walk(id)
	delete(out, id)
	return out
}

func (v *validator) checkTemplates(params map[string]Param, byID map[string]*Step) {
	for _, st := range v.w.Spec.Steps {
		subject := "steps." + st.ID
		refs, bad := templateRefs(st.Prompt)
		for _, b := range bad {
			v.errorf(CodeBadTemplate, subject, "step %q prompt has an unknown reference %s", st.ID, b)
		}
		var anc map[string]bool
		for _, r := range refs {
			switch r.kind {
			case refParam:
				if _, ok := params[r.name]; !ok {
					v.errorf(CodeBadTemplate, subject, "step %q prompt references undeclared param %q", st.ID, r.name)
				}
			case refStep:
				if _, ok := byID[r.name]; !ok {
					v.errorf(CodeBadTemplate, subject, "step %q prompt references unknown step %q", st.ID, r.name)
					continue
				}
				if anc == nil {
					anc = v.w.Ancestors(st.ID)
				}
				if !anc[r.name] {
					v.errorf(CodeBadTemplate, subject, "step %q prompt uses the result of step %q, which it does not depend on, so the result could not exist yet", st.ID, r.name)
				}
			}
		}
	}
}

func (v *validator) checkSchedule(params map[string]Param) {
	s := v.w.Spec.Schedule
	if s == nil {
		return
	}
	if strings.TrimSpace(s.Cron) == "" {
		v.errorf(CodeBadSchedule, "spec.schedule", "schedule needs a cron expression")
	} else if _, err := cronParser.Parse(strings.TrimSpace(s.Cron)); err != nil {
		v.errorf(CodeBadSchedule, "spec.schedule", "cron %q does not parse: %v", s.Cron, err)
	}
	if strings.TrimSpace(s.TZ) == "" {
		v.errorf(CodeBadSchedule, "spec.schedule", "schedule needs a tz (for example UTC or Europe/Rome)")
	} else if _, err := time.LoadLocation(strings.TrimSpace(s.TZ)); err != nil {
		v.errorf(CodeBadSchedule, "spec.schedule", "tz %q is not a known time zone", s.TZ)
	}
	for k := range s.Params {
		if _, ok := params[k]; !ok {
			v.errorf(CodeBadSchedule, "spec.schedule", "schedule sets undeclared param %q", k)
		}
	}
	for _, p := range v.w.Spec.Params {
		if _, ok := s.Params[p.Name]; !ok && p.Required && p.Default == "" {
			v.errorf(CodeMissingParam, "spec.schedule", "schedule does not set required param %q, which has no default", p.Name)
		}
	}
}

func (v *validator) checkNotify() {
	n := v.w.Spec.Notify
	if n == nil {
		return
	}
	u, err := url.Parse(strings.TrimSpace(n.URL))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		v.errorf(CodeBadNotify, "spec.notify", "notify url %q must be an absolute https URL", n.URL)
	} else if u.User != nil {
		v.errorf(CodeBadNotify, "spec.notify", "notify url must not carry credentials; hive signs the payload instead")
	} else if err := notifyURLScheme(u); err != nil {
		v.errorf(CodeBadNotify, "spec.notify", "notify url refused: %v", err)
	}
	for _, e := range n.Events {
		if e != NotifyEventRun && e != NotifyEventStep {
			v.errorf(CodeBadNotify, "spec.notify", "notify event %q must be %q or %q", e, NotifyEventRun, NotifyEventStep)
		}
	}
}

// TopoOrder returns step ids in an order where every step follows its
// dependencies, ties broken by declaration order. ok is false when the
// graph has a cycle or an unknown dependency.
func (w *TaskWorkflow) TopoOrder() (order []string, ok bool) {
	byID := make(map[string]*Step, len(w.Spec.Steps))
	for i := range w.Spec.Steps {
		byID[w.Spec.Steps[i].ID] = &w.Spec.Steps[i]
	}
	done := map[string]bool{}
	for len(order) < len(w.Spec.Steps) {
		progressed := false
		for _, st := range w.Spec.Steps {
			if done[st.ID] {
				continue
			}
			ready := true
			for _, d := range st.DependsOn {
				if _, known := byID[d]; !known {
					return nil, false
				}
				if !done[d] {
					ready = false
					break
				}
			}
			if ready {
				done[st.ID] = true
				order = append(order, st.ID)
				progressed = true
			}
		}
		if !progressed {
			return nil, false
		}
	}
	return order, true
}
