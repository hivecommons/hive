// Package taskworkflow is the executable DAG workflow kind behind
// hivecommons/hive#20642: a TaskWorkflow is a set of agent steps ordered by
// depends_on, each with a prompt template, retries, a timeout and a failure
// policy. Hive runs it: it kicks each step's agent, the agent reports with
// hive-step-done, and downstream steps start only when their dependencies
// succeeded.
//
// This file holds the document types and parsing; validate.go checks a
// document against the hive's agents and the limits; template.go renders
// step prompts. The design is src/docs/design/task-workflows.md.
package taskworkflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// APIVersion is the API group shared with the workflow model.
const APIVersion = "workflow.hivecommons.dev/v1alpha1"

// Kind is the Kind of a TaskWorkflow document.
const Kind = "TaskWorkflow"

// OnFailure policies.
const (
	// OnFailureStop starts no new step in the run once the step has
	// failed; running attempts finish and the run ends failed.
	OnFailureStop = "stop"
	// OnFailureContinue skips only the failed step's dependants.
	OnFailureContinue = "continue"
)

// RunAlways makes a step run after every dependency is terminal (the
// "finally" step): success, failure or skip.
const RunAlways = "always"

// WaitCallback makes a step wait for an external completion call.
const WaitCallback = "callback"

// ApprovalRequired holds a step for an owner before it is kicked.
const ApprovalRequired = "required"

// Notify events.
const (
	NotifyEventRun  = "run"
	NotifyEventStep = "step"
)

// TaskWorkflow is one executable workflow document.
type TaskWorkflow struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Spec       Spec     `json:"spec"`
}

// Metadata names the workflow.
type Metadata struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
}

// Spec is the workflow body.
type Spec struct {
	Params []Param `json:"params,omitempty"`
	// Pools are named agent pools; a step with pool: <name> runs on any
	// free member.
	Pools map[string][]string `json:"pools,omitempty"`
	// Concurrency caps the steps running at once in one run. Zero means
	// DefaultConcurrency.
	Concurrency int `json:"concurrency,omitempty"`
	// Timeout bounds a whole run, wall clock. Empty means no run timeout.
	Timeout string `json:"timeout,omitempty"`
	// MaxActiveRuns caps this workflow's runs active at once. Zero means
	// one: a second start is refused with ErrRunActive. The hive-wide cap
	// (workflow.tasks.max_active_runs) still applies.
	MaxActiveRuns int       `json:"max_active_runs,omitempty"`
	Schedule      *Schedule `json:"schedule,omitempty"`
	Notify        *Notify   `json:"notify,omitempty"`
	Steps         []Step    `json:"steps"`
}

// Param is one run input.
type Param struct {
	Name string `json:"name"`
	// DisplayName is the Run now form's label; empty shows Name. Templates,
	// the API and trigger tokens always use Name.
	DisplayName string `json:"display_name,omitempty"`
	// Group, when set, names the section the Run now form files this
	// param's input under, so a multi-stage workflow can present its
	// inputs stage by stage. Empty leaves the input unsectioned. It is
	// presentation only: a param is still entered once and substituted
	// wherever {{params.<name>}} appears.
	Group       string `json:"group,omitempty"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Default     string `json:"default,omitempty"`
	// Enum, when set, limits the value to one of these strings; the Run now
	// form renders it as a select.
	Enum []string `json:"enum,omitempty"`
	// Pattern, when set, is an RE2 expression the value must match. It is
	// not anchored: write ^...$ to constrain the whole value.
	Pattern string `json:"pattern,omitempty"`
}

// Schedule is the optional cron trigger. TZ is required, as it is for
// governor cron cadences.
type Schedule struct {
	Cron   string            `json:"cron"`
	TZ     string            `json:"tz"`
	Params map[string]string `json:"params,omitempty"`
}

// Notify is the optional outbound notification target.
type Notify struct {
	URL    string   `json:"url"`
	Events []string `json:"events,omitempty"`
}

// Step is one agent step.
type Step struct {
	ID        string   `json:"id"`
	Agent     string   `json:"agent,omitempty"`
	Pool      string   `json:"pool,omitempty"`
	Prompt    string   `json:"prompt"`
	DependsOn []string `json:"depends_on,omitempty"`
	Retry     *Retry   `json:"retry,omitempty"`
	Timeout   string   `json:"timeout,omitempty"`
	OnFailure string   `json:"on_failure,omitempty"`
	Approval  string   `json:"approval,omitempty"`
	// Run is "" (start once every dependency succeeded) or RunAlways
	// (start once every dependency is terminal, whatever its outcome).
	Run string `json:"run,omitempty"`
	// Wait is "" (an agent step) or WaitCallback: the step has no agent and
	// completes when an authenticated callback reports it, or fails at its
	// timeout.
	Wait string `json:"wait,omitempty"`
	// ResultSchema, when set, is a JSON Schema subset (see resultschema.go)
	// the step's succeeded result must satisfy. hive-step-done is refused
	// when it does not, so the agent can correct and report again.
	ResultSchema map[string]any `json:"result_schema,omitempty"`
}

// Retry is a step's retry policy.
type Retry struct {
	MaxAttempts int     `json:"max_attempts,omitempty"`
	Backoff     string  `json:"backoff,omitempty"`
	Factor      float64 `json:"factor,omitempty"`
	MaxBackoff  string  `json:"max_backoff,omitempty"`
}

// Defaults.
const (
	// DefaultConcurrency is the per-run cap when spec.concurrency is unset.
	DefaultConcurrency = 4
	// DefaultMaxAttempts is one attempt, no retry.
	DefaultMaxAttempts = 1
	// DefaultBackoff is the wait before the second attempt.
	DefaultBackoff = time.Minute
	// DefaultBackoffFactor multiplies the wait after each attempt.
	DefaultBackoffFactor = 2.0
	// DefaultMaxBackoff caps the wait.
	DefaultMaxBackoff = 30 * time.Minute
)

// Parse reads a TaskWorkflow from YAML or JSON (JSON is a YAML subset).
// Field names are the json tags; unknown fields are an error so a typo such
// as dependsOn is caught instead of silently dropping an edge.
func Parse(data []byte) (*TaskWorkflow, error) {
	var generic any
	if err := yaml.Unmarshal(data, &generic); err != nil {
		return nil, fmt.Errorf("parse task workflow: %w", err)
	}
	if generic == nil {
		return nil, fmt.Errorf("parse task workflow: empty document")
	}
	b, err := json.Marshal(toJSONValue(generic))
	if err != nil {
		return nil, fmt.Errorf("parse task workflow: %w", err)
	}
	var w TaskWorkflow
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("parse task workflow: %w", err)
	}
	return &w, nil
}

// toJSONValue turns yaml.v3 trees into JSON-marshalable values.
func toJSONValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = toJSONValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[fmt.Sprint(k)] = toJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = toJSONValue(val)
		}
		return out
	default:
		return v
	}
}

// Step returns the step with id, or nil.
func (w *TaskWorkflow) Step(id string) *Step {
	for i := range w.Spec.Steps {
		if w.Spec.Steps[i].ID == id {
			return &w.Spec.Steps[i]
		}
	}
	return nil
}

// EffectiveConcurrency is spec.concurrency or DefaultConcurrency.
func (s Spec) EffectiveConcurrency() int {
	if s.Concurrency > 0 {
		return s.Concurrency
	}
	return DefaultConcurrency
}

// Candidates lists the agents that may run the step, in preference order:
// the named agent, or the pool's members.
func (w *TaskWorkflow) Candidates(st *Step) []string {
	if st == nil {
		return nil
	}
	if st.Agent != "" {
		return []string{st.Agent}
	}
	return append([]string(nil), w.Spec.Pools[st.Pool]...)
}

// EffectiveOnFailure is the step's policy, OnFailureStop when unset.
func (s Step) EffectiveOnFailure() string {
	if strings.TrimSpace(s.OnFailure) == "" {
		return OnFailureStop
	}
	return s.OnFailure
}

// RunsAlways reports whether the step runs after its dependencies end,
// whatever their outcome.
func (s Step) RunsAlways() bool { return s.Run == RunAlways }

// IsWait reports whether the step waits for a callback instead of running
// on an agent.
func (s Step) IsWait() bool { return s.Wait == WaitCallback }

// EffectiveMaxActiveRuns is spec.max_active_runs, one when unset.
func (s Spec) EffectiveMaxActiveRuns() int {
	if s.MaxActiveRuns > 0 {
		return s.MaxActiveRuns
	}
	return 1
}

// NeedsApproval reports whether the step is held for an owner.
func (s Step) NeedsApproval() bool { return s.Approval == ApprovalRequired }

// MaxAttempts is the step's total attempts, at least one.
func (s Step) MaxAttempts() int {
	if s.Retry == nil || s.Retry.MaxAttempts < 1 {
		return DefaultMaxAttempts
	}
	return s.Retry.MaxAttempts
}

// StepTimeout is the step's per-attempt timeout, or def when unset or
// unparseable (validation reports the unparseable case).
func (s Step) StepTimeout(def time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(s.Timeout)); err == nil && d > 0 {
		return d
	}
	return def
}

// BackoffBefore is the wait before attempt n (n >= 2): backoff *
// factor^(n-2), capped at max_backoff.
func (s Step) BackoffBefore(n int) time.Duration {
	base, factor, ceiling := DefaultBackoff, DefaultBackoffFactor, DefaultMaxBackoff
	if r := s.Retry; r != nil {
		if d, err := time.ParseDuration(strings.TrimSpace(r.Backoff)); err == nil && d >= 0 && r.Backoff != "" {
			base = d
		}
		if r.Factor >= 1 {
			factor = r.Factor
		}
		if d, err := time.ParseDuration(strings.TrimSpace(r.MaxBackoff)); err == nil && d > 0 {
			ceiling = d
		}
	}
	wait := float64(base)
	for i := 2; i < n; i++ {
		wait *= factor
		if wait >= float64(ceiling) {
			return ceiling
		}
	}
	if time.Duration(wait) > ceiling {
		return ceiling
	}
	return time.Duration(wait)
}

// RunTimeout is the whole-run timeout, zero when unset.
func (s Spec) RunTimeout() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(s.Timeout)); err == nil && d > 0 {
		return d
	}
	return 0
}

// ResolveParams fills a run's params from the request: unknown names are an
// error, required params without a value are an error, defaults fill the
// rest. The result has exactly one entry per declared param.
func (s Spec) ResolveParams(given map[string]string) (map[string]string, error) {
	declared := make(map[string]Param, len(s.Params))
	for _, p := range s.Params {
		declared[p.Name] = p
	}
	for k := range given {
		if _, ok := declared[k]; !ok {
			return nil, fmt.Errorf("unknown param %q", k)
		}
	}
	out := make(map[string]string, len(s.Params))
	for _, p := range s.Params {
		v, ok := given[p.Name]
		switch {
		case ok:
			if err := checkParamValue(p.Name, v); err != nil {
				return nil, err
			}
			if err := p.checkConstraints(v); err != nil {
				return nil, err
			}
			out[p.Name] = v
		case p.Required && p.Default == "":
			return nil, fmt.Errorf("param %q is required", p.Name)
		default:
			out[p.Name] = p.Default
		}
	}
	return out, nil
}

// MaxParamValueLen caps one param value given to a run, in bytes. Values
// are substituted into prompts and stored on the run, and a run-trigger
// token holder supplies them.
const MaxParamValueLen = 4096

// checkParamValue refuses an oversized value or one with control
// characters other than newline and tab.
func checkParamValue(name, v string) error {
	if len(v) > MaxParamValueLen {
		return fmt.Errorf("param %q is longer than %d bytes", name, MaxParamValueLen)
	}
	if !utf8.ValidString(v) {
		return fmt.Errorf("param %q is not valid UTF-8", name)
	}
	for _, r := range v {
		if r == '\n' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("param %q contains a control or format character", name)
		}
	}
	return nil
}

// checkConstraints refuses a value outside the param's enum or pattern. The
// error names the param.
func (p Param) checkConstraints(v string) error {
	if len(p.Enum) > 0 {
		found := false
		for _, e := range p.Enum {
			if e == v {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("param %q must be one of %s, got %q", p.Name, strings.Join(p.Enum, ", "), v)
		}
	}
	if p.Pattern != "" {
		re, err := regexp.Compile(p.Pattern)
		if err != nil {
			return fmt.Errorf("param %q has an invalid pattern: %v", p.Name, err)
		}
		if !re.MatchString(v) {
			return fmt.Errorf("param %q must match pattern %s, got %q", p.Name, p.Pattern, v)
		}
	}
	return nil
}
