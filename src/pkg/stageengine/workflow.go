package stageengine

import (
	"fmt"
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
// Under derivation mode builtin the built-in deriver for kind decides and
// the model only has to cover the stage it produced; a stage the model has
// no state for is "not covered" and the deriver abstains (fail closed,
// never a silent fall-through). Under mode rules the model's ordered rules
// are evaluated over Facts; the first rule whose predicates all hold names
// the state, and an item no rule matches is not covered.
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
	if f.Ref.Kind != d.kind {
		return abstain(reasonKindMismatch)
	}
	if why := d.p.Stopped(); why != "" {
		return abstain(fmt.Sprintf("workflow %s@%s is stopped: %s", d.p.Name, d.p.Version, why))
	}
	switch d.p.Mode {
	case workflowmodel.DerivationBuiltin:
		dec := d.inner.Derive(f)
		if d.p.Name != "hive-default" && f.Ref.Kind == stagelabels.IssueItem && f.Open && !dec.Abstain &&
			(dec.Stage == stagelabels.None || dec.Stage == stagelabels.Actionable || dec.Stage == stagelabels.TriageNeeded) {
			if state := intakeState(d.p, f); state != "" {
				dec.ModelState, dec.ModelProfile = state, d.p
				return dec
			}
		}
		if dec.Abstain || dec.Stage == stagelabels.None || dec.Stage == stagelabels.Excluded {
			// 005-excluded is bookkeeping, not a workflow state: no profile
			// maps it, and it must pass through (like None) so a held or
			// sidelined issue on a profile hive still sheds the stage the
			// hold caught it with and gains its explicit excluded stage.
			return dec
		}
		state, ok := d.p.StateForNumber(dec.Stage.Number())
		if !ok {
			return abstain(fmt.Sprintf("%s: %s@%s has no state for stage %s", ReasonNotCovered, d.p.Name, d.p.Version, dec.Stage))
		}
		if d.p.Name != "hive-default" {
			dec.ModelState, dec.ModelProfile = state, d.p
			dec.StageLabel = d.p.States[state].Lifecycle.StageLabel
		}
		return dec
	case workflowmodel.DerivationRules:
		return d.rules(f)
	}
	return abstain(fmt.Sprintf("%s: %s@%s has derivation mode %q", ReasonNotCovered, d.p.Name, d.p.Version, d.p.Mode))
}

// rules evaluates the profile's rules in order.
func (d modelDeriver) rules(f Facts) Decision {
	want := workflowmodel.KindIssue
	if d.kind == stagelabels.PRItem {
		want = workflowmodel.KindPR
	}
	for i, r := range d.p.Rules {
		if r.Kind != workflowmodel.KindAny && r.Kind != want {
			continue
		}
		if !holdsAll(f, r.When) {
			continue
		}
		id := r.ID
		if id == "" {
			id = fmt.Sprintf("rules[%d]", i)
		}
		reason := r.Reason
		if reason == "" {
			reason = fmt.Sprintf("workflow %s@%s: rule %s", d.p.Name, d.p.Version, id)
		}
		return d.decisionFor(r.State, reason, f)
	}
	return abstain(fmt.Sprintf("%s: %s@%s has no rule for this %s", ReasonNotCovered, d.p.Name, d.p.Version, want))
}

// decisionFor turns a model state into a Decision: its stage number maps
// to the stage label; an unnumbered state has Stage None whether terminal or not.
func (d modelDeriver) decisionFor(state, reason string, f Facts) Decision {
	st := d.p.States[state]
	if st == nil {
		return abstain(fmt.Sprintf("%s: state %q is not in %s@%s", ReasonNotCovered, state, d.p.Name, d.p.Version))
	}
	dec := Decision{Reason: reason, Kind: f.Author.Kind, Role: f.Author.Role}
	if d.p.Name != "hive-default" {
		dec.ModelState, dec.ModelProfile = state, d.p
	}
	if st.Lifecycle.Number == 0 {
		dec.Terminal = d.p.Terminal[state]
		return dec
	}
	stage, ok := stageByNumber(st.Lifecycle.Number)
	if !ok {
		return abstain(fmt.Sprintf("%s: state %q stage number %d is not in the stage table", ReasonNotCovered, state, st.Lifecycle.Number))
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

func stateApplies(st *workflowmodel.State, kind workflowmodel.ItemKind) bool {
	if len(st.Lifecycle.Kinds) == 0 {
		return true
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

func stageByNumber(n int) (stagelabels.Stage, bool) {
	for _, def := range stagelabels.Table {
		if def.Number == n {
			return def.Stage, true
		}
	}
	return stagelabels.None, false
}

func holdsAll(f Facts, preds []workflowmodel.Predicate) bool {
	for _, p := range preds {
		if !holds(f, p) {
			return false
		}
	}
	return true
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
	if md.p.Mode != workflowmodel.DerivationRules {
		tr := RuleTrace{Builtin: true, Evaluated: true, Matched: !dec.Abstain, Reason: dec.Reason}
		if !dec.Abstain && dec.Stage != stagelabels.None {
			tr.State, _ = md.p.StateForNumber(dec.Stage.Number())
		}
		return dec, []RuleTrace{tr}
	}
	want := workflowmodel.KindIssue
	if kind == stagelabels.PRItem {
		want = workflowmodel.KindPR
	}
	traces := make([]RuleTrace, 0, len(md.p.Rules))
	matched := false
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
				pt := explainPredicate(f, pr)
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
	return dec, traces
}

func explainPredicate(f Facts, p workflowmodel.Predicate) PredicateTrace {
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
