package stageengine

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// DeriveForRepo returns a Deriver of fallback's kind that derives through
// the model lookup returns for the item's repository, or through fallback
// when lookup returns nil. Derivers are cached by the profile's name,
// version and hash (the hash leaves the name out), so a rebinding takes
// effect on the next derivation.
func DeriveForRepo(lookup func(owner, repo string) *workflowmodel.Profile, fallback Deriver) Deriver {
	if lookup == nil || fallback == nil {
		return fallback
	}
	kind := fallback.Kind()
	var mu sync.Mutex
	cache := map[string]Deriver{}
	return DeriverFunc(kind, func(f Facts) Decision {
		p := lookup(f.Ref.Owner, f.Ref.Repo)
		if p == nil {
			return fallback.Derive(f)
		}
		mu.Lock()
		key := p.Name + "@" + p.Version + "|" + p.Hash
		d, ok := cache[key]
		if !ok {
			d = DeriveFromModel(p, kind)
			cache[key] = d
		}
		mu.Unlock()
		return d.Derive(f)
	})
}

// DeriveFromModel is the third Deriver (hivecommons/hive#17620 "One
// engine, one writer"): it derives an item's stage under a compiled
// workflow model and produces the same Decision the built-in derivers do,
// so the Reconciler stays the only label writer.
//
// Builtin maps the stage from the Go deriver to a model state. Rules
// selects the first matching rule and abstains when no rule matches.
// Overrides selects the first matching rule for an overridable stage
// and uses builtin coverage for unmatched items.
func DeriveFromModel(p *workflowmodel.Profile, kind stagelabels.Item) Deriver {
	if p == nil {
		return builtinDeriver(kind)
	}
	if kind == stagelabels.CandidateItem {
		// A candidate is derived by the model's own candidate rules
		// (spec.candidates) whatever the derivation mode is: there is no
		// built-in candidate behaviour to delegate to, so a copy of
		// hive-default in builtin mode can still declare candidates
		// (hivecommons/hive#28730).
		return DeriverFunc(kind, func(f Facts) Decision { return DeriveCandidate(p, f) })
	}
	return modelDeriver{p: p, kind: kind, inner: builtinDeriver(kind)}
}

func builtinDeriver(kind stagelabels.Item) Deriver {
	if kind == stagelabels.PRItem {
		return prDeriverF
	}
	if kind == stagelabels.CandidateItem {
		// hive-default declares no release candidates, so its built-in
		// candidate deriver has nothing to say.
		return DeriverFunc(kind, func(Facts) Decision {
			return abstain(ReasonNotCovered + ": hive-default declares no release candidates")
		})
	}
	return issueDeriverF
}

type modelDeriver struct {
	p     *workflowmodel.Profile
	kind  stagelabels.Item
	inner Deriver
}

func (d modelDeriver) Kind() stagelabels.Item { return d.kind }

// ReasonNotCovered prefixes every abstention the model forces.
const ReasonNotCovered = "workflow: not covered"

func (d modelDeriver) Derive(f Facts) Decision {
	return d.freeze(d.derive(f), f)
}

// freeze keeps an item where it is while a freeze window the workflow
// declares is open (hivecommons/hive#28728). It holds back only what the
// hive would move on its own: a closed or merged item, a hold, triage and
// a hand-off to a person still show, and an item with no stage yet may
// take its first one.
func (d modelDeriver) freeze(dec Decision, f Facts) Decision {
	if dec.Abstain || !f.Open || f.Merged || dec.Human != nil || len(f.Park.Holds) > 0 || !canOverrideStage(dec.Stage) {
		return dec
	}
	window := d.p.Frozen(f.clock().Now)
	if window == "" {
		return dec
	}
	current := stagelabels.Current(f.Labels)
	if current == stagelabels.None || current.Number() == dec.Stage.Number() {
		return dec
	}
	return abstain(frozenReason(d.p, window, current))
}

func frozenReason(p *workflowmodel.Profile, window string, at stagelabels.Stage) string {
	return fmt.Sprintf("workflow %s@%s: freeze window %s is open; the item stays at %s", p.Name, p.Version, window, at)
}

func (d modelDeriver) derive(f Facts) Decision {
	if f.Ref.Kind != d.kind {
		return abstain(reasonKindMismatch)
	}
	if why := d.p.Stopped(); why != "" {
		return abstain(fmt.Sprintf("workflow %s@%s is stopped: %s", d.p.Name, d.p.Version, why))
	}
	if d.p.Mode == workflowmodel.DerivationRules {
		if r, reason := d.match(f); r != nil {
			return d.decisionFor(r.State, reason, f)
		}
		return abstain(fmt.Sprintf("%s: %s@%s has no rule for this %s", ReasonNotCovered, d.p.Name, d.p.Version, d.kind))
	}
	if d.p.Mode != workflowmodel.DerivationBuiltin && d.p.Mode != workflowmodel.DerivationOverrides {
		return abstain(fmt.Sprintf("%s: %s@%s has derivation mode %q", ReasonNotCovered, d.p.Name, d.p.Version, d.p.Mode))
	}
	dec := d.inner.Derive(f)
	if d.p.Mode == workflowmodel.DerivationOverrides && canOverrideStage(dec.Stage) && overrideAllowed(dec, f) {
		if r, reason := d.match(f); r != nil {
			override := d.decisionFor(r.State, reason, f)
			if override.Abstain {
				return override
			}
			dec.Stage, dec.StageLabel = override.Stage, override.StageLabel
			dec.ModelState, dec.ModelProfile = override.ModelState, override.ModelProfile
			dec.Reason, dec.Abstain = override.Reason, false
			dec.Stalled, dec.Covered = false, false
			return dec
		}
		if keep, ok := d.keptStage(f); ok {
			return keep
		}
	}
	return d.resolveBuiltin(dec, f)
}

// keptStage is the decision that leaves an item in a workflow-declared
// stage no rule moves it out of (hivecommons/hive#28728). Overrides mode
// covers unmatched items with the built-in deriver, but a stage in the
// workflow's own 200 band is not the built-in's to derive: a rule whose
// time is not yet satisfied — an unknown age, a window not open yet, a
// push that restarted the soak — would otherwise drop the item back to a
// built-in stage and its soak with it. The item keeps the stage a rule
// moved it to until a rule moves it on. The keep sits behind the same
// guards as the override, so a person's act (a close, a hold, a hand-off)
// still shows, and a stage this profile does not declare is left to the
// built-in coverage that rebinds a workflow's stale labels.
func (d modelDeriver) keptStage(f Facts) (Decision, bool) {
	if f.Merged { // a merge is a person's act; it shows, not the kept stage
		return Decision{}, false
	}
	current := stagelabels.Current(f.Labels)
	if !stagelabels.IsWorkflowStageNumber(current.Number()) {
		return Decision{}, false
	}
	state, ok := d.p.StateForNumber(current.Number())
	if !ok {
		return Decision{}, false
	}
	dec := d.decisionFor(state, fmt.Sprintf("workflow %s@%s: no rule moves the item from %s; it keeps its stage", d.p.Name, d.p.Version, current), f)
	if dec.Abstain {
		return Decision{}, false
	}
	return dec, true
}

func overrideAllowed(dec Decision, f Facts) bool {
	return dec.Human == nil && len(f.Park.Holds) == 0 && !f.Park.NeedsHuman &&
		f.Park.DecisionLabel == "" && !f.Park.Sentinel &&
		(!dec.Terminal || f.Merged) && (!f.Draft || f.Merged)
}

// canOverrideStage keeps built-in holds, triage and human handoffs visible.
func canOverrideStage(stage stagelabels.Stage) bool {
	switch stage {
	case stagelabels.Excluded, stagelabels.TriageNeeded, stagelabels.PossiblyExisting,
		stagelabels.IssueNeedsDecision, stagelabels.NeedsDecision, stagelabels.ReadyForHumanMerge:
		return false
	}
	return true
}

func (d modelDeriver) resolveBuiltin(dec Decision, f Facts) Decision {
	if f.Ref.Kind == stagelabels.IssueItem && f.Open && !dec.Abstain &&
		(dec.Stage == stagelabels.None || dec.Stage == stagelabels.Actionable || dec.Stage == stagelabels.TriageNeeded) {
		if state := intakeState(d.p, f); state != "" {
			dec.ModelState, dec.ModelProfile = state, d.p
			return dec
		}
	}
	if dec.Abstain || dec.Stage == stagelabels.None || dec.Stage == stagelabels.Excluded {
		return dec
	}
	state, ok := d.p.StateForNumber(dec.Stage.Number())
	if !ok {
		return abstain(fmt.Sprintf("%s: %s@%s has no state for stage %s", ReasonNotCovered, d.p.Name, d.p.Version, dec.Stage))
	}
	if !d.p.BuiltIn {
		dec.ModelState, dec.ModelProfile = state, d.p
		dec.StageLabel = d.p.States[state].Lifecycle.StageLabel
	}
	return dec
}

func (d modelDeriver) match(f Facts) (*workflowmodel.Rule, string) {
	return matchRule(d.p, d.kind, func(p workflowmodel.Predicate) bool { return holdsIn(d.p, f, p) })
}

func matchRule(p *workflowmodel.Profile, kind stagelabels.Item, holds func(workflowmodel.Predicate) bool) (*workflowmodel.Rule, string) {
	want := wantItemKind(kind)
	for i := range p.Rules {
		r := &p.Rules[i]
		if r.Kind != workflowmodel.KindAny && r.Kind != want {
			continue
		}
		if slices.ContainsFunc(r.When, func(pred workflowmodel.Predicate) bool { return !holds(pred) }) {
			continue
		}
		id := r.ID
		if id == "" {
			id = fmt.Sprintf("rules[%d]", i)
		}
		reason := r.Reason
		if reason == "" {
			reason = fmt.Sprintf("workflow %s@%s: rule %s", p.Name, p.Version, id)
		}
		return r, reason
	}
	return nil, ""
}

// decisionFor turns a model state into a Decision: its stage number maps
// to the stage label; an unnumbered state has Stage None whether terminal or not.
func (d modelDeriver) decisionFor(state, reason string, f Facts) Decision {
	st := d.p.States[state]
	if st == nil {
		return abstain(fmt.Sprintf("%s: state %q is not in %s@%s", ReasonNotCovered, state, d.p.Name, d.p.Version))
	}
	dec := Decision{Reason: reason, Kind: f.Author.Kind, Role: f.Author.Role, ModelState: state, ModelProfile: d.p}
	if st.Lifecycle.Number == 0 {
		dec.Terminal = d.p.Terminal[state]
		return dec
	}
	stage, ok := stagelabels.StageAtNumber(st.Lifecycle.Number)
	if !ok {
		return abstain(fmt.Sprintf("%s: state %q stage number %d is not in the stage table", ReasonNotCovered, state, st.Lifecycle.Number))
	}
	if stagelabels.IsWorkflowStageNumber(stage.Number()) && !stateApplies(st, wantItemKind(d.kind)) {
		return abstain(fmt.Sprintf("%s: state %q does not apply to %s items", ReasonNotCovered, state, d.kind))
	}
	if !stage.Applies(d.kind) {
		return abstain(fmt.Sprintf("%s: state %q stage number %d is not a %s stage", ReasonNotCovered, state, st.Lifecycle.Number, d.kind))
	}
	dec.Stage, dec.StageLabel = stage, st.Lifecycle.StageLabel
	if f.PR != nil {
		dec.DCO = f.PR.DCO
	}
	return dec
}

func wantItemKind(kind stagelabels.Item) workflowmodel.ItemKind {
	if kind == stagelabels.PRItem {
		return workflowmodel.KindPR
	}
	if kind == stagelabels.CandidateItem {
		return workflowmodel.KindCandidate
	}
	return workflowmodel.KindIssue
}

func stateApplies(st *workflowmodel.State, kind workflowmodel.ItemKind) bool {
	if len(st.Lifecycle.Kinds) == 0 {
		return kind == workflowmodel.KindIssue || kind == workflowmodel.KindPR
	}
	for _, k := range st.Lifecycle.Kinds {
		if k == kind || k == workflowmodel.KindAny {
			return true
		}
	}
	return false
}

// intakeState follows the ingester's observed initial edges, not inferred
// human gates: a triage decision or a later stage takes precedence.
func intakeState(p *workflowmodel.Profile, f Facts) string {
	events := make(map[string]workflowmodel.Predicate, len(p.Events))
	for _, event := range p.Events {
		events[event.ID] = event.Fact
	}
	if accepted, ok := events["triage-accepted"]; ok && accepted.Op == workflowmodel.OpHas && holds(f, accepted) {
		return ""
	}
	if declined, ok := events["triage-declined"]; ok && holds(f, declined) {
		return ""
	}
	var intake string
	for _, edge := range p.Transitions {
		if edge.From != p.Initial || edge.GateRef != "" || edge.GuardRef != "" {
			continue
		}
		state := p.States[edge.To]
		pred, ok := events[edge.On]
		if !ok || state == nil || !stateApplies(state, workflowmodel.KindIssue) || !holds(f, pred) {
			continue
		}
		switch p.ColumnOf[edge.To] {
		case "triage":
			return edge.To
		case "intake":
			if intake == "" {
				intake = edge.To
			}
		}
	}
	return intake
}

// holdsIn evaluates a rule predicate under profile p: time facts read
// p's windows and the item's clock, every other fact goes to holds.
func holdsIn(p *workflowmodel.Profile, f Facts, pred workflowmodel.Predicate) bool {
	if workflowmodel.IsTimeFact(pred.Fact) {
		return p.HoldsTime(pred, f.clock())
	}
	return holds(f, pred)
}

// holds evaluates one predicate from the workflowmodel.Facts vocabulary.
// An unknown fact or a mismatched operator is false: the compiler has
// already refused such a model, so this is defence in depth.
func holds(f Facts, p workflowmodel.Predicate) bool {
	switch workflowmodel.Facts[p.Fact] {
	case workflowmodel.FactBool:
		v, ok := boolFact(f, p.Fact)
		if !ok {
			return false
		}
		return (p.Op == workflowmodel.OpTrue) == v
	case workflowmodel.FactScalar:
		v, ok := scalarFact(f, p.Fact)
		if !ok {
			return false
		}
		eq := strings.EqualFold(v, p.Value)
		return (p.Op == workflowmodel.OpIs) == eq
	case workflowmodel.FactSet:
		set, ok := setFact(f, p.Fact)
		if !ok {
			return false
		}
		has := false
		for _, s := range set {
			if matchGlob(p.Value, s) {
				has = true
				break
			}
		}
		return (p.Op == workflowmodel.OpHas) == has
	}
	return false
}

// matchGlob matches value against pattern, where a trailing `*` matches
// any suffix. Comparison is case-insensitive, as labels are.
func matchGlob(pattern, value string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(strings.ToLower(value), strings.ToLower(strings.TrimSuffix(pattern, "*")))
	}
	return strings.EqualFold(pattern, value)
}

func boolFact(f Facts, name string) (bool, bool) {
	switch name {
	case "open":
		return f.Open, true
	case "merged":
		return f.Merged, true
	case "draft":
		return f.Draft, true
	case "hold":
		return len(f.Park.Holds) > 0, true
	case "park":
		return f.Park.NeedsHuman || f.Park.DecisionLabel != "" || f.Park.PossiblyExists, true
	case "issue.claimed":
		return f.Issue != nil && f.Issue.Claim != nil, true
	case "issue.covered":
		return f.Issue != nil && f.Issue.CoveringPR != nil, true
	case "issue.stalled":
		return f.Issue != nil && f.Issue.Stalled, true
	case "issue.open_children":
		return f.Issue != nil && f.Issue.OpenChildren > 0, true
	case "pr.changes_requested":
		return f.PR != nil && f.PR.ChangesRequested, true
	case "pr.conflicting":
		return f.PR != nil && f.PR.Conflicting, true
	case "pr.head_fresh":
		return f.PR != nil && f.PR.HeadFresh, true
	case "candidate.replaced":
		return f.Candidate != nil && f.Candidate.Replaced, true
	case "candidate.promoted":
		return f.Candidate != nil && f.Candidate.Promoted, true
	}
	return false, false
}

// Scalar fact values. pr.checks: green | red | pending | missing | unknown.
// pr.review: pending | approved | changes_requested | unavailable.
// pr.dco: yes | no | unknown. author.kind: human | hive | clanker | unknown.
// pr.backport_of: the origin item (owner/repo#number), "" when no backport.
func scalarFact(f Facts, name string) (string, bool) {
	switch name {
	case "origin":
		return f.Origin, true
	case "author.kind":
		return authorKindName(f.Author.Kind), true
	case "author.login":
		return f.Author.Login, true
	case "issue.bucket":
		if f.Issue == nil {
			return "", true
		}
		return string(f.Issue.Bucket), true
	case "pr.checks":
		if f.PR == nil {
			return "", true
		}
		return checksName(f.PR.Checks), true
	case "pr.review":
		if f.PR == nil {
			return "", true
		}
		return reviewName(f.PR.Review.State), true
	case "pr.dco":
		if f.PR == nil {
			return "", true
		}
		return dcoName(f.PR.DCO), true
	case "pr.base":
		if f.PR == nil {
			return "", true
		}
		return f.PR.BaseRef, true
	case "pr.backport_of":
		if f.PR == nil {
			return "", true
		}
		return f.PR.BackportOf, true
	case "pipeline.status":
		return pipelineStatus(f), true
	case "candidate.tests":
		return candidateTests(f), true
	}
	return "", false
}

func setFact(f Facts, name string) ([]string, bool) {
	if name == "labels" {
		return f.Labels, true
	}
	return nil, false
}

func authorKindName(k authorkind.Kind) string {
	switch k {
	case authorkind.Human:
		return "human"
	case authorkind.Hive:
		return "hive"
	case authorkind.Clanker:
		return "clanker"
	}
	return "unknown"
}

func checksName(c stagelabels.CheckSummary) string {
	switch {
	case !c.Known:
		return "unknown"
	case len(c.Red) > 0:
		return "red"
	case len(c.Missing) > 0:
		return "missing"
	case c.Pending > 0:
		return "pending"
	}
	return "green"
}

func reviewName(s stagelabels.VerdictState) string {
	switch s {
	case stagelabels.VerdictApproved:
		return "approved"
	case stagelabels.VerdictChangesRequested:
		return "changes_requested"
	case stagelabels.VerdictUnavailable:
		return "unavailable"
	}
	return "pending"
}

func dcoName(d stagelabels.DCOState) string {
	switch d {
	case stagelabels.DCOYes:
		return "yes"
	case stagelabels.DCONo:
		return "no"
	}
	return "unknown"
}

// RuleTrace is one rule's evaluation in an Explain run, in rule order.
// Rules after the first match are listed with Evaluated false so the
// operator sees the whole model, not just the part that fired. A builtin
// derivation yields a single trace with Builtin set.
type RuleTrace struct {
	ID         string           `json:"id"`
	State      string           `json:"state"`
	Kind       string           `json:"kind,omitempty"`
	Evaluated  bool             `json:"evaluated"`
	Matched    bool             `json:"matched"`
	Skipped    string           `json:"skipped,omitempty"`
	Builtin    bool             `json:"builtin,omitempty"`
	Reason     string           `json:"reason,omitempty"`
	Predicates []PredicateTrace `json:"predicates,omitempty"`
}

// PredicateTrace is one predicate's verdict: Holds is the evaluator's
// answer, Known is false when the fact is outside the vocabulary (the
// compiler refuses such a model, so this is defence in depth), and Actual
// is the fact's value as the evaluator saw it (scalar and bool facts).
type PredicateTrace struct {
	Fact   string `json:"fact"`
	Op     string `json:"op"`
	Value  string `json:"value,omitempty"`
	Holds  bool   `json:"holds"`
	Known  bool   `json:"known"`
	Actual string `json:"actual,omitempty"`
}

// Explain derives f under p exactly as DeriveFromModel does and also
// returns the rule-by-rule trace of how it got there (RFC #17620 phase 3c
// "simulate"). The Decision is identical to DeriveFromModel(p, kind).Derive(f).
func Explain(p *workflowmodel.Profile, kind stagelabels.Item, f Facts) (Decision, []RuleTrace) {
	d := DeriveFromModel(p, kind)
	dec := d.Derive(f)
	md, ok := d.(modelDeriver)
	if !ok || f.Ref.Kind != kind {
		return dec, nil
	}
	if md.p.Mode != workflowmodel.DerivationRules && md.p.Mode != workflowmodel.DerivationOverrides {
		tr := RuleTrace{Builtin: true, Evaluated: true, Matched: !dec.Abstain, Reason: dec.Reason}
		if !dec.Abstain && dec.Stage != stagelabels.None {
			tr.State, _ = md.p.StateForNumber(dec.Stage.Number())
		}
		return dec, []RuleTrace{tr}
	}
	want := wantItemKind(kind)
	traces := make([]RuleTrace, 0, len(md.p.Rules))
	matched := false
	builtin := md.p.Mode == workflowmodel.DerivationOverrides
	if builtin {
		base := md.inner.Derive(f)
		if !canOverrideStage(base.Stage) || !overrideAllowed(base, f) {
			return dec, []RuleTrace{{Builtin: true, Evaluated: true, Matched: !dec.Abstain, Reason: dec.Reason}}
		}
	}
	for i, r := range md.p.Rules {
		id := r.ID
		if id == "" {
			id = fmt.Sprintf("rules[%d]", i)
		}
		tr := RuleTrace{ID: id, State: r.State, Kind: string(r.Kind), Reason: r.Reason}
		switch {
		case matched:
		case r.Kind != workflowmodel.KindAny && r.Kind != want:
			tr.Skipped = fmt.Sprintf("rule is for %s items", r.Kind)
		default:
			tr.Evaluated = true
			tr.Matched = true
			for _, pr := range r.When {
				pt := explainPredicateIn(md.p, f, pr)
				if !pt.Holds {
					tr.Matched = false
				}
				tr.Predicates = append(tr.Predicates, pt)
			}
			if tr.Matched {
				matched = true
			}
		}
		traces = append(traces, tr)
	}
	if builtin && !matched {
		traces = append(traces, RuleTrace{Builtin: true, Evaluated: true, Matched: !dec.Abstain, State: dec.ModelState, Reason: dec.Reason})
	}
	return dec, traces
}

func explainPredicate(f Facts, p workflowmodel.Predicate) PredicateTrace {
	return explainPredicateIn(nil, f, p)
}

func explainPredicateIn(prof *workflowmodel.Profile, f Facts, p workflowmodel.Predicate) PredicateTrace {
	if workflowmodel.IsTimeFact(p.Fact) {
		pt := PredicateTrace{Fact: p.Fact, Op: string(p.Op), Value: p.Value, Holds: prof.HoldsTime(p, f.clock())}
		pt.Actual, pt.Known = prof.DescribeTime(p, f.clock())
		return pt
	}
	pt := PredicateTrace{Fact: p.Fact, Op: string(p.Op), Value: p.Value, Holds: holds(f, p)}
	switch workflowmodel.Facts[p.Fact] {
	case workflowmodel.FactBool:
		if v, ok := boolFact(f, p.Fact); ok {
			pt.Known, pt.Actual = true, strconv.FormatBool(v)
		}
	case workflowmodel.FactScalar:
		if v, ok := scalarFact(f, p.Fact); ok {
			pt.Known, pt.Actual = true, v
		}
	case workflowmodel.FactSet:
		if v, ok := setFact(f, p.Fact); ok {
			pt.Known, pt.Actual = true, strings.Join(v, " ")
		}
	}
	return pt
}

// AuthorKindName, ChecksName, ReviewName and DCOName are the scalar fact
// spellings the rules vocabulary uses (author.kind, pr.checks, pr.review,
// pr.dco); the Parse* helpers invert them for callers that build Facts from
// text, such as the simulate API.
func AuthorKindName(k authorkind.Kind) string      { return authorKindName(k) }
func ChecksName(c stagelabels.CheckSummary) string { return checksName(c) }
func ReviewName(s stagelabels.VerdictState) string { return reviewName(s) }
func DCOName(d stagelabels.DCOState) string        { return dcoName(d) }

// ScalarFact reads one scalar fact from f by its vocabulary name
// (pr.backport_of, pr.base, …) for callers outside the package, such as the
// conformance scenarios; ok is false for a fact outside the vocabulary.
func ScalarFact(f Facts, name string) (string, bool) { return scalarFact(f, name) }

// ParseAuthorKind inverts AuthorKindName; anything else is Unknown.
func ParseAuthorKind(s string) authorkind.Kind {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "human":
		return authorkind.Human
	case "hive":
		return authorkind.Hive
	case "clanker":
		return authorkind.Clanker
	}
	return authorkind.Unknown
}

// ParseChecks inverts ChecksName into a minimal CheckSummary: green is one
// passing check, red one failing check named "ci", pending one queued
// check, missing one required check named "ci" that never reported, none a
// known head with no checks (green), unknown (or "") an unread head.
func ParseChecks(s string) stagelabels.CheckSummary {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "green":
		return stagelabels.CheckSummary{Known: true, Total: 1, Green: 1}
	case "red":
		return stagelabels.CheckSummary{Known: true, Total: 1, Red: []string{"ci"}}
	case "pending":
		return stagelabels.CheckSummary{Known: true, Total: 1, Pending: 1}
	case "none":
		return stagelabels.CheckSummary{Known: true}
	case "missing":
		return stagelabels.CheckSummary{Known: true, Missing: []string{"ci"}}
	}
	return stagelabels.CheckSummary{}
}

// ParseReview inverts ReviewName; anything else is pending.
func ParseReview(s string) stagelabels.VerdictState {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "approved":
		return stagelabels.VerdictApproved
	case "changes_requested":
		return stagelabels.VerdictChangesRequested
	case "unavailable":
		return stagelabels.VerdictUnavailable
	case "requires_human":
		return stagelabels.VerdictRequiresHuman
	}
	return stagelabels.VerdictPending
}

// ParseDCO inverts DCOName; anything else is unknown.
func ParseDCO(s string) stagelabels.DCOState {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "yes":
		return stagelabels.DCOYes
	case "no":
		return stagelabels.DCONo
	}
	return stagelabels.DCOUnknown
}
