package stageengine_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// overridesBundle is a profile in derivation mode "overrides": it covers
// every built-in stage number (so the built-in fallback resolves) and adds
// one declared workflow state, number 200, that a matching rule moves an
// item to. It mirrors the shape pkg/workflowmodel/conformance compiles,
// without importing hivedefault.
func overridesBundle(t *testing.T) *workflowmodel.Profile {
	t.Helper()
	p := &workflowmodel.Profile{
		Name:          "overrides-bundle",
		Version:       "1",
		Mode:          workflowmodel.DerivationOverrides,
		States:        map[string]*workflowmodel.State{},
		StateOfNumber: map[int]string{},
		Terminal:      map[string]bool{},
	}
	for _, def := range stagelabels.Table {
		if def.Number == 0 {
			continue
		}
		id := def.Stage.String()
		p.StateOfNumber[def.Number] = id
		p.States[id] = &workflowmodel.State{
			ID:        id,
			Label:     def.Stage.Label(),
			Lifecycle: workflowmodel.StateLifecycle{Number: def.Number, StageLabel: def.Stage.Label()},
		}
	}
	p.States["follow-up"] = &workflowmodel.State{
		ID:    "follow-up",
		Label: "Follow-up",
		Lifecycle: workflowmodel.StateLifecycle{
			Number:     200,
			StageLabel: "stage/200-workflow-follow-up",
			Kinds:      []workflowmodel.ItemKind{workflowmodel.KindIssue, workflowmodel.KindPR},
		},
	}
	p.Terminal["follow-up"] = true
	p.Rules = []workflowmodel.Rule{
		{
			ID:    "follow-up",
			State: "follow-up",
			When:  []workflowmodel.Predicate{{Fact: "labels", Op: workflowmodel.OpHas, Value: "needs-follow-up"}},
		},
	}
	return p
}

// overrideRule rebuilds the overrides bundle with a single rule that sends a
// match to the declared follow-up state, so one predicate is under test.
func overrideRule(t *testing.T, pred workflowmodel.Predicate) *workflowmodel.Profile {
	t.Helper()
	p := overridesBundle(t)
	p.Rules = []workflowmodel.Rule{{ID: "under-test", State: "follow-up", When: []workflowmodel.Predicate{pred}}}
	return p
}

func evalIssueFacts(labels ...string) stageengine.EvalFacts {
	return stageengine.EvalFacts{
		Kind:   stagelabels.IssueItem,
		Open:   true,
		Labels: labels,
		Issue:  &stageengine.EvalIssueFacts{Bucket: stageengine.BucketActionable},
	}
}

func evalPRFacts() stageengine.EvalFacts {
	return stageengine.EvalFacts{
		Kind: stagelabels.PRItem,
		Open: true,
		PR: &stageengine.EvalPRFacts{
			Checks:      stageengine.ChecksPending,
			Conflicting: stageengine.TriNo,
			Mergeable:   stageengine.TriYes,
		},
	}
}

// TestEvaluateStageOverrides walks the forge-neutral evaluator through the
// overrides derivation mode: an unmatched item keeps the built-in verdict, a
// matching rule replaces only the stage (the cap's action and readiness are
// untouched), and holds, drafts and post-merge completion are never
// displaced.
func TestEvaluateStageOverrides(t *testing.T) {
	p := overridesBundle(t)
	cap6 := stageengine.Cap{Level: 6, Opener: stageengine.Opener{Class: stageengine.OpenerHive, Trusted: true}}

	fallback := stageengine.Evaluate(p, evalIssueFacts(), cap6)
	if fallback.Stage.Abstain || fallback.Stage.Stage != stagelabels.Actionable {
		t.Fatalf("unmatched issue did not keep the built-in actionable stage: %+v", fallback)
	}
	if fallback.Next.Kind != stageengine.ActionHandToWorker {
		t.Fatalf("unmatched issue action = %v, want %v", fallback.Next.Kind, stageengine.ActionHandToWorker)
	}

	matched := stageengine.Evaluate(p, evalIssueFacts("needs-follow-up"), cap6)
	if matched.Stage.Abstain || matched.Stage.Stage.Number() != 200 ||
		matched.Stage.State != "follow-up" || matched.Stage.Label != "stage/200-workflow-follow-up" {
		t.Fatalf("matched rule did not override the stage: %+v", matched)
	}
	if matched.Row.Stage != "200-workflow-follow-up" || !strings.Contains(matched.Row.Why, "follow-up") {
		t.Fatalf("row did not carry the override: %+v", matched.Row)
	}
	if matched.Next.Kind != fallback.Next.Kind || matched.Ready != fallback.Ready {
		t.Fatalf("override disturbed the cap verdict: %+v vs %+v", matched, fallback)
	}

	held := evalIssueFacts("needs-follow-up")
	held.HeldByPerson = true
	held.HoldLabel = "hold"
	if v := stageengine.Evaluate(p, held, cap6); v.Hold == nil || v.Stage.Stage != stagelabels.Excluded {
		t.Fatalf("override displaced a hold: %+v", v)
	}

	merged := stageengine.EvalFacts{
		Kind:   stagelabels.PRItem,
		Merged: true,
		Labels: []string{"needs-follow-up"},
	}
	if v := stageengine.Evaluate(p, merged, cap6); v.Stage.Stage.Number() != 200 || !v.Stage.Terminal ||
		v.Next.Kind != stageengine.ActionDone {
		t.Fatalf("post-merge override lost the completed action: %+v", v)
	}

	draft := stageengine.EvalFacts{
		Kind:   stagelabels.PRItem,
		Open:   true,
		Draft:  true,
		Labels: []string{"needs-follow-up"},
		PR:     &stageengine.EvalPRFacts{},
	}
	if v := stageengine.Evaluate(p, draft, cap6); v.Stage.Stage.Number() == 200 {
		t.Fatalf("override displaced the author's draft: %+v", v)
	}
}

// TestDeriveFromModelOverrides walks the engine-side deriver through the
// overrides derivation mode: the rule replaces the stage on an overridable
// built-in verdict, holds and closed items keep the built-in stage, and a
// rule state that does not apply to the item kind abstains rather than
// silently falling through.
func TestDeriveFromModelOverrides(t *testing.T) {
	p := overridesBundle(t)
	issues := stageengine.DeriveFromModel(p, stagelabels.IssueItem)

	base := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: "cncf", Repo: "techdocs", Number: 1, Kind: stagelabels.IssueItem},
		Open:   true,
		Issue:  &stageengine.IssueFacts{Bucket: stageengine.BucketActionable},
		Author: stageengine.AuthorFacts{Kind: authorkind.Human, Login: "nate"},
	}
	plain := issues.Derive(base)
	if plain.Abstain || plain.Stage != stagelabels.Actionable {
		t.Fatalf("unmatched issue did not keep the built-in stage: %+v", plain)
	}

	labeled := base
	labeled.Labels = []string{"needs-follow-up"}
	overridden := issues.Derive(labeled)
	if overridden.Abstain || overridden.Stage.Number() != 200 || overridden.ModelState != "follow-up" ||
		overridden.Label() != "stage/200-workflow-follow-up" {
		t.Fatalf("matching rule did not override the decision: %+v", overridden)
	}
	if !strings.Contains(overridden.Reason, "follow-up") {
		t.Fatalf("override lost the rule reason: %+v", overridden)
	}

	held := labeled
	held.Park.Holds = []string{"hold"}
	heldIssue := *labeled.Issue // copy: Issue is a pointer shared with labeled
	heldIssue.HoldLabel = "hold"
	held.Issue = &heldIssue
	if got := issues.Derive(held); got.Stage != stagelabels.Excluded {
		t.Fatalf("override displaced a hold: %+v", got)
	}

	closed := labeled
	closed.Open = false
	if got := issues.Derive(closed); got.Stage != stagelabels.None || !got.Terminal {
		t.Fatalf("override displaced a closed item: %+v", got)
	}

	prOnlyState := overridesBundle(t)
	prOnlyState.States["follow-up"].Lifecycle.Kinds = []workflowmodel.ItemKind{workflowmodel.KindPR}
	if got := stageengine.DeriveFromModel(prOnlyState, stagelabels.IssueItem).Derive(labeled); !got.Abstain ||
		!strings.Contains(got.Reason, "does not apply to issue items") {
		t.Fatalf("state that does not apply must abstain: %+v", got)
	}

	stopped := stageengine.DeriveFromModel(
		workflowmodel.StoppedProfile("w", "1", errors.New("unloaded")), stagelabels.IssueItem).Derive(labeled)
	if !stopped.Abstain || !strings.Contains(stopped.Reason, "is stopped") {
		t.Fatalf("stopped workflow must abstain: %+v", stopped)
	}
}

// TestExplainOverrides checks the trace the overrides mode reports: a match
// walks the rules, an unmatched item appends the built-in fallback entry,
// and a verdict the mode may not override reports the built-in trace alone.
func TestExplainOverrides(t *testing.T) {
	p := overridesBundle(t)
	p.Rules = append(p.Rules, workflowmodel.Rule{
		ID:    "merged-follow-up",
		Kind:  workflowmodel.KindPR,
		State: "follow-up",
		When:  []workflowmodel.Predicate{{Fact: "merged", Op: workflowmodel.OpTrue}},
	})

	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: "cncf", Repo: "techdocs", Number: 1, Kind: stagelabels.IssueItem},
		Open:   true,
		Labels: []string{"needs-follow-up"},
		Issue:  &stageengine.IssueFacts{Bucket: stageengine.BucketActionable},
		Author: stageengine.AuthorFacts{Kind: authorkind.Human, Login: "nate"},
	}
	dec, trace := stageengine.Explain(p, stagelabels.IssueItem, f)
	if dec.Abstain || dec.Stage.Number() != 200 {
		t.Fatalf("decision %+v", dec)
	}
	if len(trace) != 2 || !trace[0].Matched || trace[0].ID != "follow-up" || trace[0].State != "follow-up" {
		t.Fatalf("matched walk: %+v", trace)
	}
	if trace[1].Skipped != "" || trace[1].Evaluated || trace[1].Matched {
		t.Fatalf("a rule after the first match is listed unevaluated: %+v", trace[1])
	}
	for _, pr := range trace[0].Predicates {
		if !pr.Holds || !pr.Known {
			t.Fatalf("matched predicate does not hold: %+v", pr)
		}
	}

	dec, trace = stageengine.Explain(p, stagelabels.IssueItem, stageengine.Facts{
		Ref:    stageengine.Ref{Owner: "cncf", Repo: "techdocs", Number: 1, Kind: stagelabels.IssueItem},
		Open:   true,
		Issue:  &stageengine.IssueFacts{Bucket: stageengine.BucketActionable},
		Author: stageengine.AuthorFacts{Kind: authorkind.Human, Login: "nate"},
	})
	if dec.Abstain || dec.Stage != stagelabels.Actionable {
		t.Fatalf("unmatched decision %+v", dec)
	}
	if len(trace) != 3 || !trace[2].Builtin || !trace[2].Matched || trace[2].State != dec.ModelState {
		t.Fatalf("unmatched walk must end in the built-in fallback: %+v", trace)
	}
	if trace[1].Skipped == "" || trace[1].Evaluated {
		t.Fatalf("pr-only rule must be kind-skipped: %+v", trace[1])
	}

	held := f
	held.Park.Holds = []string{"hold"}
	heldIssue := *f.Issue
	heldIssue.HoldLabel = "hold"
	held.Issue = &heldIssue
	dec, trace = stageengine.Explain(p, stagelabels.IssueItem, held)
	if dec.Stage != stagelabels.Excluded {
		t.Fatalf("held decision %+v", dec)
	}
	if len(trace) != 1 || !trace[0].Builtin {
		t.Fatalf("a verdict the mode may not override reports the built-in trace alone: %+v", trace)
	}
}

// TestEvaluateOverridePredicateVocabulary exercises every fact the
// forge-neutral predicate evaluator knows, through the only entry point
// that uses it (Evaluate in overrides mode). Positive and negative forms
// must differ, and a fact nobody reported is unknown, never a quiet match.
func TestEvaluateOverridePredicateVocabulary(t *testing.T) {
	cap6 := stageengine.Cap{Level: 6, Opener: stageengine.Opener{Class: stageengine.OpenerHive, Trusted: true}}
	claimed := evalIssueFacts()
	claimed.Issue.Claimed = true
	covered := evalIssueFacts()
	covered.Issue.CoveredByPR = true
	children := evalIssueFacts()
	children.Issue.OpenChildren = 2
	stalled := evalIssueFacts()
	stalled.RuleFacts = map[string]string{"issue.stalled": "true"}
	dco := evalIssueFacts()
	dco.RuleFacts = map[string]string{"pr.dco": "yes"}
	headFresh := evalIssueFacts()
	headFresh.RuleFacts = map[string]string{"pr.head_fresh": "true"}
	pipeline := evalIssueFacts()
	pipeline.RuleFacts = map[string]string{"pipeline.status": "green"}
	conflicting := evalPRFacts()
	conflicting.PR.Conflicting = stageengine.TriYes
	changes := evalPRFacts()
	changes.PR.ChangesRequested = true
	red := evalPRFacts()
	red.PR.Checks = stageengine.ChecksFailed
	conflictUnknown := evalPRFacts()
	conflictUnknown.PR.Conflicting = stageengine.TriUnknown
	origin := evalIssueFacts()
	origin.Origin = "origin/scanner"

	cases := []struct {
		name    string
		pred    workflowmodel.Predicate
		facts   stageengine.EvalFacts
		cap     stageengine.Cap
		matched bool
	}{
		{"labels has", workflowmodel.Predicate{Fact: "labels", Op: workflowmodel.OpHas, Value: "needs-follow-up"}, evalIssueFacts("needs-follow-up"), cap6, true},
		{"labels absent", workflowmodel.Predicate{Fact: "labels", Op: workflowmodel.OpHas, Value: "needs-follow-up"}, evalIssueFacts(), cap6, false},
		{"labels not reported", workflowmodel.Predicate{Fact: "labels", Op: workflowmodel.OpLacks, Value: "needs-follow-up"}, evalIssueFacts(), cap6, false},
		{"open true", workflowmodel.Predicate{Fact: "open", Op: workflowmodel.OpTrue}, evalIssueFacts(), cap6, true},
		{"open false", workflowmodel.Predicate{Fact: "open", Op: workflowmodel.OpFalse}, evalIssueFacts(), cap6, false},
		{"merged true", workflowmodel.Predicate{Fact: "merged", Op: workflowmodel.OpTrue}, stageengine.EvalFacts{Kind: stagelabels.PRItem, Merged: true}, cap6, true},
		{"draft false", workflowmodel.Predicate{Fact: "draft", Op: workflowmodel.OpFalse}, evalPRFacts(), cap6, true},
		{"hold false", workflowmodel.Predicate{Fact: "hold", Op: workflowmodel.OpFalse}, evalIssueFacts(), cap6, true},
		{"park false", workflowmodel.Predicate{Fact: "park", Op: workflowmodel.OpFalse}, evalIssueFacts(), cap6, true},
		{"origin is", workflowmodel.Predicate{Fact: "origin", Op: workflowmodel.OpIs, Value: "origin/scanner"}, origin, cap6, true},
		{"origin not reported", workflowmodel.Predicate{Fact: "origin", Op: workflowmodel.OpIs, Value: "origin/scanner"}, evalIssueFacts(), cap6, false},
		{"author.kind hive", workflowmodel.Predicate{Fact: "author.kind", Op: workflowmodel.OpIs, Value: "hive"}, evalIssueFacts(), cap6, true},
		{"author.kind unknown opener", workflowmodel.Predicate{Fact: "author.kind", Op: workflowmodel.OpIs, Value: "hive"}, evalIssueFacts(), stageengine.Cap{Level: 6}, false},
		{"issue.bucket is", workflowmodel.Predicate{Fact: "issue.bucket", Op: workflowmodel.OpIs, Value: string(stageengine.BucketActionable)}, evalIssueFacts(), cap6, true},
		{"issue.bucket mismatch", workflowmodel.Predicate{Fact: "issue.bucket", Op: workflowmodel.OpIs, Value: "claimed"}, evalIssueFacts(), cap6, false},
		{"issue.claimed true", workflowmodel.Predicate{Fact: "issue.claimed", Op: workflowmodel.OpTrue}, claimed, cap6, true},
		{"issue.covered true", workflowmodel.Predicate{Fact: "issue.covered", Op: workflowmodel.OpTrue}, covered, cap6, true},
		{"issue.open_children true", workflowmodel.Predicate{Fact: "issue.open_children", Op: workflowmodel.OpTrue}, children, cap6, true},
		{"issue.stalled observed", workflowmodel.Predicate{Fact: "issue.stalled", Op: workflowmodel.OpTrue}, stalled, cap6, true},
		{"pr.conflicting true", workflowmodel.Predicate{Fact: "pr.conflicting", Op: workflowmodel.OpTrue}, conflicting, cap6, true},
		{"pr.conflicting unknown", workflowmodel.Predicate{Fact: "pr.conflicting", Op: workflowmodel.OpFalse}, conflictUnknown, cap6, false},
		{"pr.changes_requested true", workflowmodel.Predicate{Fact: "pr.changes_requested", Op: workflowmodel.OpTrue}, changes, cap6, true},
		{"pr.checks red", workflowmodel.Predicate{Fact: "pr.checks", Op: workflowmodel.OpIs, Value: "red"}, red, cap6, true},
		{"pr.review changes_requested", workflowmodel.Predicate{Fact: "pr.review", Op: workflowmodel.OpIs, Value: "changes_requested"}, changes, cap6, true},
		{"pr.dco observed", workflowmodel.Predicate{Fact: "pr.dco", Op: workflowmodel.OpIs, Value: "yes"}, dco, cap6, true},
		{"pr.head_fresh observed", workflowmodel.Predicate{Fact: "pr.head_fresh", Op: workflowmodel.OpTrue}, headFresh, cap6, true},
		{"pipeline.status observed", workflowmodel.Predicate{Fact: "pipeline.status", Op: workflowmodel.OpIs, Value: "green"}, pipeline, cap6, true},
		{"unknown fact never matches", workflowmodel.Predicate{Fact: "no.such.fact", Op: workflowmodel.OpIs, Value: "x"}, evalIssueFacts(), cap6, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := stageengine.Evaluate(overrideRule(t, tc.pred), tc.facts, tc.cap)
			if got := !v.Stage.Abstain && v.Stage.Stage.Number() == 200; got != tc.matched {
				t.Fatalf("predicate %+v: override=%v, want %v (verdict %+v)", tc.pred, got, tc.matched, v)
			}
		})
	}
}

// TestEvalFactsFromEngineCarriesRuleObservations pins the adapter: the
// labels and origin corpus is copied, and the observations no dedicated
// evaluator field carries (dco, head freshness, base, review, checks,
// pipeline status) reach the rules engine as reported facts.
func TestEvalFactsFromEngineCarriesRuleObservations(t *testing.T) {
	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: "cncf", Repo: "techdocs", Number: 2, Kind: stagelabels.PRItem},
		Open:   true,
		Labels: []string{"techdocs/request"},
		Origin: "origin/scanner",
		Author: stageengine.AuthorFacts{Kind: authorkind.Hive, Login: "scanner"},
		PR: &stageengine.PRFacts{
			DCO:       stagelabels.DCOYes,
			HeadFresh: true,
			BaseRef:   "main",
			Checks:    stagelabels.CheckSummary{Known: true, Total: 2, Green: 2},
			Review:    stageengine.ReviewFacts{State: stagelabels.VerdictApproved},
		},
	}
	ef, cap := stageengine.EvalFactsFromEngine(f, 6, nil)
	if ef.Kind != stagelabels.PRItem || ef.Origin != "origin/scanner" ||
		len(ef.Labels) != 1 || ef.Labels[0] != "techdocs/request" {
		t.Fatalf("adapter dropped the label/origin corpus: %+v", ef)
	}
	want := map[string]string{
		"pr.dco":          "yes",
		"pr.head_fresh":   "true",
		"pr.base":         "main",
		"pr.checks":       "green",
		"pr.review":       "approved",
		"pipeline.status": "unknown",
	}
	for k, v := range want {
		if ef.RuleFacts[k] != v {
			t.Fatalf("observation %q = %q, want %q", k, ef.RuleFacts[k], v)
		}
	}
	if cap.Level != 6 {
		t.Fatalf("cap level %d, want 6", cap.Level)
	}

	f.Issue = &stageengine.IssueFacts{Stalled: true}
	ef, _ = stageengine.EvalFactsFromEngine(f, 6, nil)
	if ef.RuleFacts["issue.stalled"] != "true" {
		t.Fatalf("issue.stalled not observed: %+v", ef.RuleFacts)
	}
}
