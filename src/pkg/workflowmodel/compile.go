package workflowmodel

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/perspectives"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Diagnostic is one compiler finding. Errors refuse the model; warnings
// are shown in the editor and on the monitor but compile.
type Diagnostic struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Subject  string `json:"subject,omitempty"`
	Detail   string `json:"detail"`
}

// Diagnostic severities.
const (
	DiagError   = "error"
	DiagWarning = "warning"
)

// Diagnostic codes. Each is one of the refusals in hivecommons/hive#17620
// "Deterministic", or a structural check the engine needs.
const (
	CodeNoExit           = "state-no-exit"
	CodeGateNoOwner      = "gate-no-owner"
	CodeAgentNoHumanGate = "agent-no-human-gate"
	CodeDuplicateEvent   = "duplicate-event-fact"
	CodeNoColumn         = "state-no-column"
	CodeUnknownColumn    = "unknown-column"
	CodeUnknownState     = "unknown-state"
	CodeColumnEmpty      = "column-empty"
	CodeNoTerminalColumn = "no-terminal-column"
	CodeDuplicateNumber  = "duplicate-stage-number"
	CodeUnknownFact      = "unknown-fact"
	CodeBadOp            = "bad-op"
	CodeNoRules          = "no-rules"
	CodeBadMode          = "bad-derivation-mode"
	CodeUnknownRole      = "unknown-role"
	CodeUnknownGate      = "unknown-gate"
	CodeUnknownEvent     = "unknown-event"
	CodeNoVersion        = "no-version"
	CodeUnknownEngine    = "unknown-engine-contract"
	CodeInferred         = "inferred-element"
	// CodeGateNotEnforced warns that a gate declares merge rules the hive
	// does not enforce yet: merging follows the hive-wide auto_merge and
	// review settings (#28660).
	CodeGateNotEnforced = "gate-not-enforced"
	// CodeDuplicateDispatch refuses two profiles dispatched in one state;
	// CodeDispatchReply warns that a dispatch reply is not a state reply.
	CodeDuplicateDispatch = "duplicate-dispatch"
	CodeDispatchReply     = "dispatch-reply-undeclared"
	// CodeBadStageLabel refuses a state stageLabel outside its number
	// band, on an unnumbered state or in a retired spelling (#19611).
	CodeBadStageLabel = "bad-stage-label"
	// CodeBadReviewPerspective refuses an invalid or duplicate review
	// perspective in spec.review.perspectives (#28661).
	CodeBadReviewPerspective = "bad-review-perspective"
	// CodeBadTime is a spec.time declaration or time predicate the engine
	// cannot read.
	CodeBadTime = "bad-time"
	// Release-candidate refusals (hivecommons/hive#28730).
	// CodeCandidateNotDeclared refuses a state that says it is for
	// candidates while the model declares no spec.candidates.
	CodeCandidateNotDeclared = "candidate-not-declared"
	// CodeCandidateNoSources refuses a candidates section that names no
	// tag or release: no candidate would ever count.
	CodeCandidateNoSources = "candidate-no-sources"
	// CodeCandidateNoRules refuses a candidates section with no rules:
	// candidates would be recorded but never covered.
	CodeCandidateNoRules = "candidate-no-rules"
	// CodeCandidateState refuses a rule that puts a candidate in a state
	// that is not one of the candidate states.
	CodeCandidateState = "candidate-not-candidate-state"
	// CodeCandidateNumberedState refuses a stage number on a candidate
	// state: a candidate is not a forge item, no stage label can be
	// written to a digest.
	CodeCandidateNumberedState = "candidate-numbered-state"
	// CodeCandidatePromotion refuses an automatic promotion: the hive
	// promotes nothing by itself, at any ACMM level.
	CodeCandidatePromotion = "candidate-promotion-not-human"
)

// CurrentEngineContract changes when a shipped workflow needs a new
// golden transcript because the engine changes its facts or verdicts,
// including the application of the ACMM cap.
const CurrentEngineContract = "1"

// ErrCompile wraps a compile refused by error diagnostics.
var ErrCompile = errors.New("workflow model does not compile")

// Profile is a compiled model: what the engine and the monitor consume.
// It is derived, never edited; recompile from the Model instead.
type Profile struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Hash    string `json:"hash"`

	// Lineage is descriptive forge metadata for consumers of the compiled profile.
	Lineage *Lineage `json:"-"`
	// Engine is the effective contract. It is derived from the model.
	Engine string `json:"-"`
	// Mode is the derivation mode.
	Mode DerivationMode `json:"mode"`
	// HiveLifecycle is Model.RunsHiveLifecycle.
	HiveLifecycle bool `json:"-"`
	// BuiltIn is true for the workflow the binary ships, which declares
	// provenance built-in. Its states and labels are the engine's own, so the
	// engine names no model state and provisions no labels for it. A copy
	// declares another provenance, and the store never answers a saved model
	// as built in, whatever its file says.
	BuiltIn bool `json:"-"`
	// Initial is the model's initial state.
	Initial string `json:"initial,omitempty"`
	// InputLabels are label predicates, including patterns, that represent
	// external evidence and must not be removed as stale state labels.
	InputLabels []string `json:"-"`
	// GuardedLabels are human-gated event inputs; deriving a state must
	// never manufacture evidence that the gate was released.
	GuardedLabels []string `json:"-"`
	// Events and transitions retain the intake edges of ingested models.
	Events      []Event      `json:"-"`
	Transitions []Transition `json:"-"`
	// Columns in display order with their states resolved.
	Columns []Column `json:"columns"`
	// States by id, flattened (regions included).
	States map[string]*State `json:"-"`
	// ColumnOf maps a state id to its column id.
	ColumnOf map[string]string `json:"columnOf"`
	// StateOfNumber maps a stage number to the state id that carries it.
	StateOfNumber map[int]string `json:"stateOfNumber"`
	// Terminal is the set of states in a terminal column or of final type.
	Terminal map[string]bool `json:"terminal"`
	// Rules are the derivation rules, in evaluation order (rules mode).
	Rules []Rule `json:"rules,omitempty"`
	// Replies maps a state id to the human-gate verbs it offers.
	Replies map[string][]string `json:"replies,omitempty"`
	// Labels is the label set to reconcile.
	Labels LabelSet `json:"labels,omitzero"`
	// Agents are the model's agent grants, as declared.
	Agents []AgentGrant `json:"agents,omitempty"`
	// Dispatch maps a state id to the profile the hive hands items in that
	// state to (dispatch.go). Empty for hive-default and for a model with
	// no agent grants.
	Dispatch map[string]DispatchTarget `json:"dispatch,omitempty"`
	// Review holds the workflow's declared review perspectives and focus
	// text (#28661). Empty means the hive's own setting applies.
	Review Review `json:"review,omitzero"`
	// Candidates is the compiled release-candidate declaration
	// (hivecommons/hive#28730), nil when the model declares none.
	Candidates *Candidates `json:"candidates,omitempty"`
	// Diagnostics are the warnings left after a successful compile.
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
	// replyEffects maps state id → NormalizeReply(verb) → the transition
	// the verb releases (replies.go). Derived; never serialised.
	replyEffects map[string]map[string]ReplyEffect
	// Time is the compiled spec.time; nil when the workflow declares none.
	Time *Timing `json:"-"`
	// stopped is Stopped; set by StoppedProfile only.
	stopped string
}

// Compile validates m, then checks the lifecycle half and builds the
// Profile. Error diagnostics refuse the compile: the returned Profile is
// nil and err wraps ErrCompile; diagnostics are always returned so an
// editor can show them all at once.
func Compile(m *Model) (*Profile, []Diagnostic, error) {
	if err := m.Validate(); err != nil {
		return nil, []Diagnostic{{Code: "invalid", Severity: DiagError, Detail: err.Error()}}, err
	}
	c := &compiler{m: m}
	c.run()
	sort.SliceStable(c.diags, func(i, j int) bool {
		if c.diags[i].Severity != c.diags[j].Severity {
			return c.diags[i].Severity == DiagError
		}
		return false
	})
	for _, d := range c.diags {
		if d.Severity == DiagError {
			return nil, c.diags, fmt.Errorf("%w: %s", ErrCompile, summarize(c.diags))
		}
	}
	c.p.Diagnostics = c.diags
	return c.p, c.diags, nil
}

func summarize(diags []Diagnostic) string {
	var parts []string
	for _, d := range diags {
		if d.Severity != DiagError {
			continue
		}
		if d.Subject != "" {
			parts = append(parts, d.Code+" "+d.Subject)
		} else {
			parts = append(parts, d.Code)
		}
	}
	return strings.Join(parts, "; ")
}

type compiler struct {
	m     *Model
	p     *Profile
	diags []Diagnostic
}

func (c *compiler) errorf(code, subject, format string, a ...any) {
	c.diags = append(c.diags, Diagnostic{Code: code, Severity: DiagError, Subject: subject, Detail: fmt.Sprintf(format, a...)})
}

func (c *compiler) warnf(code, subject, format string, a ...any) {
	c.diags = append(c.diags, Diagnostic{Code: code, Severity: DiagWarning, Subject: subject, Detail: fmt.Sprintf(format, a...)})
}

func (c *compiler) run() {
	m := c.m
	c.p = &Profile{Lineage: m.Metadata.Lineage, Name: m.Metadata.Name, Version: m.Spec.Meta.Version, Hash: m.Hash(), Mode: m.Spec.Derivation.Mode, HiveLifecycle: m.RunsHiveLifecycle(), BuiltIn: m.Spec.Meta.Provenance == ProvenanceBuiltIn && m.Spec.Derivation.Mode != DerivationOverrides, Initial: m.Spec.Initial, Events: m.Spec.Events, Transitions: m.Spec.Transitions, States: map[string]*State{}, ColumnOf: map[string]string{}, StateOfNumber: map[int]string{}, Terminal: map[string]bool{}, Replies: map[string][]string{}, Labels: m.Spec.Labels}
	c.p.Engine = CurrentEngineContract
	switch m.Spec.Engine {
	case "", CurrentEngineContract:
	default:
		// Warn during the transition release so existing workflows keep running.
		c.warnf(CodeUnknownEngine, "spec.engine", "engine contract %q is unsupported; using contract %q (supported: %q)", m.Spec.Engine, c.p.Engine, CurrentEngineContract)
	}
	for _, e := range m.Spec.Events {
		if c.p.HiveLifecycle && e.Fact.Value == m.Spec.Labels.Prefix+"*" {
			continue // the engine's own stage labels are not outside evidence
		}
		if e.Fact.Fact == "labels" && e.Fact.Value != "" {
			c.p.InputLabels = append(c.p.InputLabels, e.Fact.Value)
			guarded := e.Actor != ""
			for _, edge := range m.Spec.Transitions {
				if edge.On == e.ID && edge.GateRef != "" {
					guarded = true
				}
			}
			if guarded && e.Fact.Op == OpHas {
				c.p.GuardedLabels = append(c.p.GuardedLabels, e.Fact.Value)
			}
		}
	}
	for _, r := range m.Spec.Derivation.Rules {
		for _, pred := range r.When {
			if pred.Fact == "labels" && pred.Value != "" {
				c.p.InputLabels = append(c.p.InputLabels, pred.Value)
			}
		}
	}
	if c.p.Version == "" {
		c.errorf(CodeNoVersion, "", "spec.meta.version is empty")
	}
	var flatten func(states []State)
	flatten = func(states []State) {
		for i := range states {
			s := &states[i]
			c.p.States[s.ID] = s
			flatten(s.Regions)
		}
	}
	flatten(m.Spec.States)

	c.columns()
	c.numbers()
	c.replies()
	c.exits()
	c.roles()
	c.events()
	c.timing()
	c.derivation()
	c.candidates()
	c.dispatch()
	c.review()
	c.inferred()
	c.gatesNotEnforced()
}

// ReviewPerspectives returns the workflow's declared perspective names and
// focus overrides, and reports whether the workflow declares any.
func (p *Profile) ReviewPerspectives() (names []string, focus map[string]string, ok bool) {
	if p == nil || len(p.Review.Perspectives) == 0 {
		return nil, nil, false
	}
	names = make([]string, 0, len(p.Review.Perspectives))
	focus = make(map[string]string, len(p.Review.Perspectives))
	for _, rp := range p.Review.Perspectives {
		names = append(names, rp.Name)
		if rp.Focus != "" {
			focus[rp.Name] = rp.Focus
		}
	}
	return names, focus, true
}

func (c *compiler) review() {
	ps := c.m.Spec.Review.Perspectives
	if len(ps) == 0 {
		return
	}
	names := make([]string, 0, len(ps))
	focus := make(map[string]string, len(ps))
	seen := make(map[string]bool, len(ps))
	out := make([]ReviewPerspective, 0, len(ps))
	for _, rp := range ps {
		name := strings.ToLower(strings.TrimSpace(rp.Name))
		if name == "" {
			c.errorf(CodeBadReviewPerspective, "", "spec.review.perspectives entry has an empty name")
			return
		}
		if seen[name] {
			c.errorf(CodeBadReviewPerspective, name, "duplicate review perspective %q", name)
			return
		}
		seen[name] = true
		names = append(names, name)
		if strings.TrimSpace(rp.Focus) != "" {
			focus[name] = rp.Focus
		}
		out = append(out, ReviewPerspective{Name: name, Focus: rp.Focus})
	}
	// The perspective rules live in pkg/perspectives (a leaf package) rather
	// than pkg/review: review imports pkg/config, config imports
	// pkg/stageengine and stageengine imports this package, so importing
	// review from here would close an import cycle.
	if _, err := perspectives.NewPerspectiveSet(names, focus); err != nil {
		c.errorf(CodeBadReviewPerspective, "", "spec.review.perspectives: %v", err)
		return
	}
	c.p.Review = Review{Perspectives: out}
}

// columns checks every top-level state sits in exactly one column and
// every column names real states; a terminal column must exist.
func (c *compiler) columns() {
	m := c.m
	cols := map[string]bool{}
	terminal := false
	for _, col := range m.Spec.Columns {
		cols[col.ID] = true
		if col.Terminal {
			terminal = true
		}
		if len(col.States) == 0 {
			c.errorf(CodeColumnEmpty, col.ID, "column %q collects no state", col.ID)
		}
		for _, sid := range col.States {
			s, ok := c.p.States[sid]
			if !ok {
				c.errorf(CodeUnknownState, col.ID, "column %q collects unknown state %q", col.ID, sid)
				continue
			}
			if prev, dup := c.p.ColumnOf[sid]; dup && prev != col.ID {
				c.errorf(CodeUnknownColumn, sid, "state %q is in columns %q and %q", sid, prev, col.ID)
			}
			c.p.ColumnOf[sid] = col.ID
			if col.Terminal || s.Type == StateFinal {
				c.p.Terminal[sid] = true
			}
		}
	}
	for _, s := range m.Spec.States {
		if s.Lifecycle.Column != "" && !cols[s.Lifecycle.Column] {
			c.errorf(CodeUnknownColumn, s.ID, "state %q names column %q, which does not exist", s.ID, s.Lifecycle.Column)
		}
		if s.Lifecycle.Column != "" && c.p.ColumnOf[s.ID] != "" && c.p.ColumnOf[s.ID] != s.Lifecycle.Column {
			c.errorf(CodeUnknownColumn, s.ID, "state %q says column %q but column %q collects it", s.ID, s.Lifecycle.Column, c.p.ColumnOf[s.ID])
		}
		if _, ok := c.p.ColumnOf[s.ID]; !ok {
			if s.Lifecycle.Column != "" && cols[s.Lifecycle.Column] {
				c.p.ColumnOf[s.ID] = s.Lifecycle.Column
				continue
			}
			c.errorf(CodeNoColumn, s.ID, "state %q is not in any column", s.ID)
		}
		if s.Type == StateFinal {
			c.p.Terminal[s.ID] = true
		}
	}
	if len(m.Spec.Columns) > 0 && !terminal {
		c.errorf(CodeNoTerminalColumn, "", "no column is terminal")
	}
	c.p.Columns = append([]Column(nil), m.Spec.Columns...)
}

// numbers checks stage numbers are unique per item kind and that a
// declared stageLabel stays in its number band.
func (c *compiler) numbers() {
	seen := map[string]string{}
	for _, s := range c.m.Spec.States {
		n := s.Lifecycle.Number
		if stagelabels.IsWorkflowStageNumber(n) && s.Lifecycle.StageLabel == "" {
			c.errorf(CodeBadStageLabel, s.ID, "state %q needs a stageLabel for workflow stage number %d", s.ID, n)
		}
		if label := s.Lifecycle.StageLabel; label != "" {
			if n == 0 {
				c.errorf(CodeBadStageLabel, s.ID, "state %q declares stageLabel %q but no stage number", s.ID, label)
			} else if err := stagelabels.ValidateModelLabel(n, label); err != nil {
				c.errorf(CodeBadStageLabel, s.ID, "state %q stageLabel: %v", s.ID, err)
			}
		}
		if n == 0 {
			continue
		}
		kinds := s.Lifecycle.Kinds
		if len(kinds) == 0 {
			kinds = []ItemKind{KindIssue, KindPR}
		}
		for _, k := range kinds {
			key := fmt.Sprintf("%s/%d", k, n)
			if prev, dup := seen[key]; dup {
				c.errorf(CodeDuplicateNumber, s.ID, "states %q and %q both carry stage number %d for %s", prev, s.ID, n, k)
			}
			seen[key] = s.ID
		}
		if _, ok := c.p.StateOfNumber[n]; !ok {
			c.p.StateOfNumber[n] = s.ID
		}
		if len(s.Lifecycle.Replies) > 0 {
			c.p.Replies[s.ID] = append([]string(nil), s.Lifecycle.Replies...)
		}
	}
}

// exits checks every non-terminal state has a way out.
func (c *compiler) exits() {
	out := map[string]bool{}
	for _, t := range c.m.Spec.Transitions {
		out[t.From] = true
	}
	for _, s := range c.m.Spec.States {
		if c.p.Terminal[s.ID] || out[s.ID] || s.Type == StateParallel {
			continue
		}
		c.errorf(CodeNoExit, s.ID, "state %q is not terminal and has no transition out", s.ID)
	}
}

// roles checks gates name a releasing role and that an agent-granted
// state is followed by a human-released gate on every path out.
func (c *compiler) roles() {
	m := c.m
	roles := map[string]RoleDef{}
	for _, r := range m.Spec.Roles {
		roles[r.ID] = r
	}
	gates := map[string]Gate{}
	for _, g := range m.Spec.Gates {
		gates[g.ID] = g
		if g.ReleasedBy == "" {
			c.errorf(CodeGateNoOwner, g.ID, "gate %q has no releasing role", g.ID)
			continue
		}
		if _, ok := roles[g.ReleasedBy]; !ok {
			c.errorf(CodeUnknownRole, g.ID, "gate %q is released by unknown role %q", g.ID, g.ReleasedBy)
		}
	}
	for _, t := range m.Spec.Transitions {
		if t.GateRef != "" {
			if _, ok := gates[t.GateRef]; !ok {
				c.errorf(CodeUnknownGate, t.From+"->"+t.To, "transition %s->%s needs unknown gate %q", t.From, t.To, t.GateRef)
			}
		}
	}
	for _, e := range m.Spec.Events {
		if e.Actor != "" {
			if _, ok := roles[e.Actor]; !ok {
				c.errorf(CodeUnknownRole, e.ID, "event %q actor %q is not a role", e.ID, e.Actor)
			}
		}
	}
	if len(m.Spec.Agents) == 0 {
		return
	}
	humanGate := func(t Transition) bool {
		g, ok := gates[t.GateRef]
		return ok && roles[g.ReleasedBy].Human
	}
	// A closure edge (item closed unmerged) is an observation, not an
	// outcome an agent can bring about, so it is not a path to inspect.
	events := map[string]Event{}
	for _, e := range m.Spec.Events {
		events[e.ID] = e
	}
	closure := func(t Transition) bool {
		e, ok := events[t.On]
		return ok && c.p.Terminal[t.To] && e.Fact.Fact == "open" && e.Fact.Op == OpFalse
	}
	// adjacency over transitions
	next := map[string][]Transition{}
	for _, t := range m.Spec.Transitions {
		next[t.From] = append(next[t.From], t)
	}
	for _, a := range m.Spec.Agents {
		for _, sid := range a.States {
			if _, ok := c.p.States[sid]; !ok {
				c.errorf(CodeUnknownState, a.Profile, "agent %q acts in unknown state %q", a.Profile, sid)
				continue
			}
			if !c.humanGateReachable(sid, next, humanGate, closure) {
				c.errorf(CodeAgentNoHumanGate, sid, "agent %q acts in %q but no human-released gate follows it before a terminal state", a.Profile, sid)
			}
		}
	}
}

// humanGateReachable is true when every path from start to a terminal
// state crosses a human-released gate (a path with no such gate is a
// refusal). Cycles without a gate do not count as a path; closure edges
// are skipped.
func (c *compiler) humanGateReachable(start string, next map[string][]Transition, human, skip func(Transition) bool) bool {
	var visit func(state string, seen map[string]bool) bool
	visit = func(state string, seen map[string]bool) bool {
		if c.p.Terminal[state] {
			return false // reached terminal without a gate
		}
		if seen[state] {
			return true // cycle: no gate-free path to terminal through here
		}
		seen[state] = true
		defer delete(seen, state)
		for _, t := range next[state] {
			if human(t) || skip(t) {
				continue
			}
			if !visit(t.To, seen) {
				return false
			}
		}
		return true
	}
	return visit(start, map[string]bool{})
}

// events checks no two events bind the same predicate and transitions
// name declared events.
func (c *compiler) events() {
	m := c.m
	ids := map[string]bool{}
	byFact := map[string]string{}
	for _, e := range m.Spec.Events {
		ids[e.ID] = true
		if IsTimeFact(e.Fact.Fact) {
			c.errorf(CodeBadTime, e.ID, "event %q tests %s; time facts are read by derivation rules only", e.ID, e.Fact.Fact)
		}
		c.predicate(e.ID, e.Fact)
		k := e.Fact.Fact + "|" + string(e.Fact.Op) + "|" + e.Fact.Value
		if prev, dup := byFact[k]; dup {
			c.errorf(CodeDuplicateEvent, e.ID, "events %q and %q both fire on %s %s %s", prev, e.ID, e.Fact.Fact, e.Fact.Op, e.Fact.Value)
		}
		byFact[k] = e.ID
	}
	if len(m.Spec.Events) == 0 {
		return
	}
	for _, t := range m.Spec.Transitions {
		if t.On != "" && !ids[t.On] {
			c.errorf(CodeUnknownEvent, t.From+"->"+t.To, "transition %s->%s fires on undeclared event %q", t.From, t.To, t.On)
		}
	}
	for _, b := range m.Spec.Bookkeeping {
		if !ids[b.On] {
			c.errorf(CodeUnknownEvent, b.Action, "bookkeeping %q fires on undeclared event %q", b.Action, b.On)
		}
	}
}

// predicate checks a predicate against the fact vocabulary.
func (c *compiler) predicate(subject string, p Predicate) {
	ft, ok := Facts[p.Fact]
	if !ok {
		c.errorf(CodeUnknownFact, subject, "fact %q is not in the vocabulary", p.Fact)
		return
	}
	valid := map[FactType][]Op{
		FactBool:     {OpTrue, OpFalse},
		FactScalar:   {OpIs, OpNot},
		FactSet:      {OpHas, OpLacks},
		FactDuration: {OpAtLeast, OpUnder},
		FactWindow:   {OpIn, OpOutside},
	}[ft]
	for _, op := range valid {
		if op == p.Op {
			if ft != FactBool && p.Value == "" {
				c.errorf(CodeBadOp, subject, "fact %q %s needs a value", p.Fact, p.Op)
				return
			}
			c.timePredicate(subject, ft, p)
			return
		}
	}
	c.errorf(CodeBadOp, subject, "fact %q is %s; operator %q does not apply", p.Fact, ft, p.Op)
}

// timing compiles spec.time.
func (c *compiler) timing() {
	t, errs := CompileTiming(c.m.Spec.Time)
	for _, e := range errs {
		c.errorf(CodeBadTime, "spec.time", "%s", e)
	}
	c.p.Time = t
}

// timePredicate checks a time predicate's value: a positive age, or a
// window spec.time declares.
func (c *compiler) timePredicate(subject string, ft FactType, p Predicate) {
	switch ft {
	case FactDuration:
		if _, err := ParseAge(p.Value); err != nil {
			c.errorf(CodeBadTime, subject, "fact %q %s %q: %v", p.Fact, p.Op, p.Value, err)
		}
	case FactWindow:
		if c.m.Spec.Time == nil || !windowDeclared(c.m.Spec.Time, p.Value) {
			c.errorf(CodeBadTime, subject, "fact %q %s names window %q, which spec.time.windows does not declare", p.Fact, p.Op, p.Value)
		}
	}
}

// derivation checks the mode and compiles the rules.
func (c *compiler) derivation() {
	d := c.m.Spec.Derivation
	switch d.Mode {
	case DerivationBuiltin:
		if len(d.Rules) > 0 {
			c.warnf(CodeBadMode, "", "derivation is builtin; %d rules are ignored", len(d.Rules))
		}
	case DerivationRules, DerivationOverrides:
		if len(d.Rules) == 0 {
			c.errorf(CodeNoRules, "", "spec.derivation.mode %q needs at least one rule", d.Mode)
		}
		for i, r := range d.Rules {
			subject := r.ID
			if subject == "" {
				subject = fmt.Sprintf("rules[%d]", i)
			}
			if _, ok := c.p.States[r.State]; !ok {
				c.errorf(CodeUnknownState, subject, "rule %s puts items in unknown state %q", subject, r.State)
			}
			if len(r.When) == 0 {
				c.warnf(CodeNoRules, subject, "rule %s has no predicates and matches everything after it is reached", subject)
			}
			for _, p := range r.When {
				if d.Mode == DerivationOverrides && p.Fact == "author.login" {
					c.errorf(CodeUnknownFact, subject, "rule %s must use author.kind instead of author.login in overrides mode", subject)
				}
				c.predicate(subject, p)
			}
		}
		c.p.Rules = append([]Rule(nil), d.Rules...)
	default:
		c.errorf(CodeBadMode, "", "spec.derivation.mode %q is not builtin, rules, or overrides", d.Mode)
	}
}

// candidates compiles spec.candidates, the release-candidate declaration
// (hivecommons/hive#28730). A model that declares none keeps behaving as
// before; a state that says it is for candidates without the declaration
// would be dead, so it is refused.
func (c *compiler) candidates() {
	m := c.m
	if m.Spec.Candidates == nil {
		for i := range m.Spec.States {
			s := &m.Spec.States[i]
			if candidateState(s) {
				c.errorf(CodeCandidateNotDeclared, s.ID, "state %q is for candidates but the model declares no spec.candidates", s.ID)
			}
		}
		return
	}
	cd := *m.Spec.Candidates
	cd.Tags = append([]string(nil), cd.Tags...)
	cd.Releases = append([]string(nil), cd.Releases...)
	cd.Rules = append([]Rule(nil), cd.Rules...)
	if len(cd.Tags) == 0 && len(cd.Releases) == 0 {
		c.errorf(CodeCandidateNoSources, "", "spec.candidates names no tag or release, so no candidate would ever count")
	}
	if len(cd.Rules) == 0 {
		c.errorf(CodeCandidateNoRules, "", "spec.candidates declares no rules, so no candidate would ever be covered")
	}
	for i := range cd.Rules {
		r := &cd.Rules[i]
		subject := r.ID
		if subject == "" {
			subject = fmt.Sprintf("candidates.rules[%d]", i)
		}
		if r.Kind != "" && r.Kind != KindCandidate {
			c.errorf(CodeCandidateState, subject, "candidate rule %s says kind %q; a rule under spec.candidates is a candidate rule", subject, r.Kind)
			continue
		}
		st, ok := c.p.States[r.State]
		if !ok {
			c.errorf(CodeUnknownState, subject, "candidate rule %s puts candidates in unknown state %q", subject, r.State)
			continue
		}
		if !candidateState(st) {
			c.errorf(CodeCandidateState, subject, "candidate rule %s puts candidates in %q, which is not a state for candidates", subject, r.State)
		}
		for _, pred := range r.When {
			c.predicate(subject, pred)
		}
		if r.State == cd.Promoted && !requiresPromotedEvidence(r.When) {
			c.errorf(CodeCandidatePromotion, subject, "candidate rule %s reaches the promoted state %q without the candidate.promoted fact; the hive promotes nothing by itself, at any ACMM level", subject, r.State)
		}
	}
	// A candidate is not a forge item: no stage label can be written to a
	// digest, so a candidate state carries no number.
	for i := range m.Spec.States {
		s := &m.Spec.States[i]
		if candidateState(s) && s.Lifecycle.Number != 0 {
			c.errorf(CodeCandidateNumberedState, s.ID, "state %q is for candidates and carries stage number %d; a candidate is not a forge item, so no stage label can be written to it", s.ID, s.Lifecycle.Number)
		}
	}
	if cd.Promoted == "" {
		c.p.Candidates = &cd
		return
	}
	st, ok := c.p.States[cd.Promoted]
	if !ok {
		c.errorf(CodeUnknownState, cd.Promoted, "spec.candidates.promoted %q is not a state", cd.Promoted)
	} else if !candidateState(st) {
		c.errorf(CodeCandidateState, cd.Promoted, "spec.candidates.promoted %q is not a state for candidates", cd.Promoted)
	}
	// The ACMM cap: a promotion waits for a person at every level. A
	// transition into the promoted state must be released by a gate a
	// human role holds, like the rule above must rest on the promoted
	// fact, which only a person's promotion sets.
	roles := map[string]RoleDef{}
	for _, r := range m.Spec.Roles {
		roles[r.ID] = r
	}
	for _, t := range m.Spec.Transitions {
		if t.To != cd.Promoted {
			continue
		}
		human := false
		if g, ok := gateByID(m, t.GateRef); ok {
			human = roles[g.ReleasedBy].Human
		}
		if !human {
			c.errorf(CodeCandidatePromotion, t.From+"->"+t.To, "transition %s->%s reaches the promoted state %q without a gate a human releases; the hive promotes nothing by itself, at any ACMM level", t.From, t.To, cd.Promoted)
		}
	}
	c.p.Candidates = &cd
}

// gateByID returns the gate with id, if the model declares it.
func gateByID(m *Model, id string) (Gate, bool) {
	if id == "" {
		return Gate{}, false
	}
	for _, g := range m.Spec.Gates {
		if g.ID == id {
			return g, true
		}
	}
	return Gate{}, false
}

// candidateState says whether a state is one of the candidate states: its
// lifecycle kinds name the candidate item kind.
func candidateState(s *State) bool {
	for _, k := range s.Lifecycle.Kinds {
		if k == KindCandidate {
			return true
		}
	}
	return false
}

// requiresPromotedEvidence says whether the predicates rest on the
// candidate.promoted fact, the observed evidence that a person promoted
// the digest.
func requiresPromotedEvidence(when []Predicate) bool {
	for _, p := range when {
		if p.Fact == "candidate.promoted" && p.Op == OpTrue {
			return true
		}
	}
	return false
}

// inferred warns about every element a human has not confirmed.
func (c *compiler) inferred() {
	for _, s := range c.m.Spec.States {
		if s.Lifecycle.Confidence == ConfidenceInferred {
			c.warnf(CodeInferred, s.ID, "state %q is inferred and unconfirmed", s.ID)
		}
	}
	for _, e := range c.m.Spec.Events {
		if e.Confidence == ConfidenceInferred {
			c.warnf(CodeInferred, e.ID, "event %q is inferred and unconfirmed", e.ID)
		}
	}
	for _, g := range c.m.Spec.Gates {
		if g.Confidence == ConfidenceInferred {
			c.warnf(CodeInferred, g.ID, "gate %q is inferred and unconfirmed", g.ID)
		}
	}
}

// gatesNotEnforced warns about every gate that asks for more than a single
// approval: nothing evaluates minApprovals yet, so merging follows the
// hive-wide settings and the gate's own count is ignored.
func (c *compiler) gatesNotEnforced() {
	for _, g := range c.m.Spec.Gates {
		if g.MinApprovals > 1 {
			c.warnf(CodeGateNotEnforced, g.ID, "gate %q requires %d approvals, which the hive does not enforce yet; merging follows the hive-wide auto_merge and review settings", g.ID, g.MinApprovals)
		}
	}
}

// StoppedProfile stands in for a bound workflow that is missing or does not
// compile. It derives nothing, dispatches nothing and owns its repository's
// items, so the repository waits for the workflow to be fixed instead of
// following one nobody chose for it.
func StoppedProfile(name, version string, cause error) *Profile {
	return &Profile{Name: name, Version: version, Mode: derivationStopped, stopped: cause.Error()}
}

// Stopped reports why the workflow cannot be used; "" when it can.
func (p *Profile) Stopped() string {
	if p == nil {
		return ""
	}
	return p.stopped
}

// StateForNumber returns the state carrying stage number n, if any.
func (p *Profile) StateForNumber(n int) (string, bool) {
	s, ok := p.StateOfNumber[n]
	return s, ok
}

// Column returns the column with id, or nil.
func (p *Profile) Column(id string) *Column {
	for i := range p.Columns {
		if p.Columns[i].ID == id {
			return &p.Columns[i]
		}
	}
	return nil
}
