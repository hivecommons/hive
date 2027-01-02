package workflowmodel

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCompileSafeBookkeeping(t *testing.T) {
	m := techdocs(t)
	m.Spec.Labels.Entries = []LabelEntry{{Name: "techdocs/owned"}}
	m.Spec.Bookkeeping = []Effect{
		{On: "accepted", Action: EffectAddLabel, Params: map[string]string{"label": "techdocs/owned", "source": "spec"}},
		{On: "accepted", Action: EffectRemoveLabel, Params: map[string]string{"label": "techdocs/owned"}},
		{On: "accepted", Action: EffectComment, Params: map[string]string{"body": "accepted"}},
		{On: "accepted", Action: EffectAssign, Params: map[string]string{"login": "alice"}},
		{On: "accepted", Action: EffectAssign, Params: map[string]string{"login": "hive-bot[bot]"}},
	}
	p, diags, err := Compile(m)
	if err != nil {
		t.Fatalf("compile: %v (%+v)", err, diags)
	}
	if len(p.Bookkeeping) != len(m.Spec.Bookkeeping) {
		t.Fatalf("profile bookkeeping = %+v", p.Bookkeeping)
	}
}

// A bookkeeping label that matches a GuardedLabels pattern is refused: the
// pattern marks a human-gated event input, and a workflow's own follow-up
// must not apply or lift it with the hive's credentials — the same guard
// the engine's writer applies to state-bound labels (modelDesired).
func TestCompileBookkeepingRefusesGuardedLabel(t *testing.T) {
	// The techdocs "accepted" event is labels has techdocs/accepted with an
	// actor, so that label is guarded even once the workflow owns it.
	for _, action := range []string{EffectAddLabel, EffectRemoveLabel} {
		m := techdocs(t)
		m.Spec.Labels.Entries = []LabelEntry{{Name: "techdocs/accepted"}}
		m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: action, Params: map[string]string{"label": "techdocs/accepted"}}}
		p, diags, err := Compile(m)
		if err == nil || p != nil {
			t.Fatalf("%s on a guarded label compiled; diags %+v", action, diags)
		}
		found := false
		for _, d := range diags {
			if d.Code == CodeBadAction && d.Severity == DiagError && strings.Contains(d.Detail, "human-gated") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: want a bad-action diagnostic naming the guard, got %+v", action, diags)
		}
	}

	// An owned label no guarded event names still compiles.
	m := techdocs(t)
	m.Spec.Labels.Entries = []LabelEntry{{Name: "techdocs/owned"}}
	m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: EffectAddLabel, Params: map[string]string{"label": "techdocs/owned"}}}
	if p, diags, err := Compile(m); err != nil {
		t.Fatalf("unguarded owned label: %v (%+v)", err, diags)
	} else if len(p.Bookkeeping) != 1 {
		t.Fatalf("profile bookkeeping = %+v", p.Bookkeeping)
	}
}

// A merge-control label is refused even when the workflow lists it as its own:
// a follow-up must not apply or lift a merge gate with the hive's credentials
// (hivecommons/hive#29564).
func TestCompileBookkeepingRefusesMergeControlLabel(t *testing.T) {
	for _, label := range []string{
		"lgtm", "approved", "approve", "hold", "on-hold", "hold/review",
		"do-not-merge", "do-not-merge/hold", "do-not-merge/work-in-progress",
		"needs-human", "needs-decision", "decision-needed", "ready-for-review",
		"needs-owner-merge", "hive-pause/some-hive", "merge-method/merge", "LGTM",
	} {
		for _, action := range []string{EffectAddLabel, EffectRemoveLabel} {
			t.Run(action+" "+label, func(t *testing.T) {
				m := techdocs(t)
				m.Spec.Labels.Entries = []LabelEntry{{Name: label}}
				m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: action, Params: map[string]string{"label": label}}}
				p, diags, err := Compile(m)
				if err == nil || p != nil {
					t.Fatalf("compiled; diags %+v", diags)
				}
				for _, d := range diags {
					if d.Code == CodeBadAction && d.Severity == DiagError && strings.Contains(d.Detail, "merge-control") {
						return
					}
				}
				t.Fatalf("want a bad-action diagnostic naming the merge-control label, got %+v", diags)
			})
		}
	}
}

// A bookkeeping label that is a stage label is refused on both sides: the
// forge adapter's add path already refuses stage labels (AddLabelsFresh),
// but the remove side had no guard, so a follow-up could strip an item's
// stage. An item's stage is the stage engine's to write, never a
// follow-up's (hivecommons/hive#28727).
func TestCompileBookkeepingRefusesStageLabel(t *testing.T) {
	for _, action := range []string{EffectAddLabel, EffectRemoveLabel} {
		m := techdocs(t)
		m.Spec.Labels.Entries = []LabelEntry{{Name: "stage/020-techdocs-analysis"}}
		m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: action, Params: map[string]string{"label": "stage/020-techdocs-analysis"}}}
		p, diags, err := Compile(m)
		if err == nil || p != nil {
			t.Fatalf("%s on a stage label compiled; diags %+v", action, diags)
		}
		found := false
		for _, d := range diags {
			if d.Code == CodeBadAction && d.Severity == DiagError && strings.Contains(d.Detail, "stage label") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: want a bad-action diagnostic naming the stage label, got %+v", action, diags)
		}
	}
}

func loadModel(t *testing.T, path string) *Model {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m Model
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func techdocs(t *testing.T) *Model { return loadModel(t, "testdata/models/techdocs.json") }

func TestCompileTechDocs(t *testing.T) {
	p, diags, err := Compile(techdocs(t))
	if err != nil {
		t.Fatalf("%v\n%+v", err, diags)
	}
	if p.Mode != DerivationRules || len(p.Rules) != 9 {
		t.Fatalf("mode %s rules %d", p.Mode, len(p.Rules))
	}
	if p.ColumnOf["draft-review"] != "writing" || !p.Terminal["published"] || p.Terminal["approved"] {
		t.Fatalf("columns %v terminal %v", p.ColumnOf, p.Terminal)
	}
	if id, ok := p.StateForNumber(45); !ok || id != "analysis-review" {
		t.Fatalf("StateForNumber(45) = %q %v", id, ok)
	}
	if got := p.Replies["draft-review"]; len(got) != 2 {
		t.Fatalf("replies %v", got)
	}
	if p.Hash == "" || p.Version != "1" {
		t.Fatalf("hash %q version %q", p.Hash, p.Version)
	}
	for _, d := range diags {
		if d.Severity == DiagError {
			t.Errorf("unexpected error diagnostic %+v", d)
		}
	}
}

// hivecommons/hive#19611: a numbered state may spell its own stage label in
// its number band; it compiles cleanly and is provisioned with the model's
// labels.
func TestCompileStageLabel(t *testing.T) {
	m := techdocs(t)
	m.Spec.States[1].Lifecycle.StageLabel = "stage/020-analysing"
	p, diags, err := Compile(m)
	if err != nil {
		t.Fatalf("%v\n%+v", err, diags)
	}
	if got := p.StageLabelStates(); len(got) != 1 || got[0] != "analysing" {
		t.Fatalf("StageLabelStates = %v", got)
	}
	var found *LabelDef
	defs := p.LabelDefs("ededed")
	for i := range defs {
		if defs[i].Name == "stage/020-analysing" {
			found = &defs[i]
		}
	}
	if found == nil || found.State != "analysing" || found.Color != "ededed" || found.Description != m.Spec.States[1].Label {
		t.Fatalf("stage label not provisioned: %+v in %+v", found, defs)
	}
	// A model without stage labels hashes as before: the field is omitted.
	if techdocs(t).Hash() == m.Hash() {
		t.Fatal("a declared stage label must change the model hash")
	}
	b, _ := json.Marshal(techdocs(t).Spec.States[1])
	if strings.Contains(string(b), "stageLabel") {
		t.Fatalf("empty stageLabel must be omitted: %s", b)
	}
}

// Each refusal from the RFC's "Deterministic" list, and the structural
// checks around them, produces its code and no Profile.
func TestCompileRefusals(t *testing.T) {
	cases := []struct {
		name string
		mut  func(m *Model)
		code string
	}{
		{"no version", func(m *Model) { m.Spec.Meta.Version = "" }, CodeNoVersion},
		{"state without exit", func(m *Model) {
			var tr []Transition
			for _, x := range m.Spec.Transitions {
				if x.From != "approved" {
					tr = append(tr, x)
				}
			}
			m.Spec.Transitions = tr
		}, CodeNoExit},
		{"gate without owner", func(m *Model) { m.Spec.Gates[0].ReleasedBy = "" }, CodeGateNoOwner},
		{"gate with unknown role", func(m *Model) { m.Spec.Gates[0].ReleasedBy = "nobody" }, CodeUnknownRole},
		{"agent with no human gate after it", func(m *Model) {
			for i := range m.Spec.Roles {
				m.Spec.Roles[i].Human = false
			}
		}, CodeAgentNoHumanGate},
		{"agent in unknown state", func(m *Model) { m.Spec.Agents[0].States = []string{"ghost"} }, CodeUnknownState},
		{"two events on one fact", func(m *Model) { m.Spec.Events[1].Fact = m.Spec.Events[0].Fact }, CodeDuplicateEvent},
		{"state in no column", func(m *Model) { m.Spec.Columns[0].States = []string{"analysing"} }, CodeNoColumn},
		{"state in two columns", func(m *Model) { m.Spec.Columns[0].States = []string{"requested", "analysing"} }, CodeUnknownColumn},
		{"state names a column that does not collect it", func(m *Model) { m.Spec.States[0].Lifecycle.Column = "done" }, CodeUnknownColumn},
		{"column collects unknown state", func(m *Model) { m.Spec.Columns[0].States = append(m.Spec.Columns[0].States, "ghost") }, CodeUnknownState},
		{"empty column", func(m *Model) { m.Spec.Columns = append(m.Spec.Columns, Column{ID: "x", Label: "x"}) }, CodeColumnEmpty},
		{"no terminal column", func(m *Model) { m.Spec.Columns[4].Terminal = false }, CodeNoTerminalColumn},
		{"duplicate stage number", func(m *Model) { m.Spec.States[1].Lifecycle.Number = 10 }, CodeDuplicateNumber},
		{"stage label outside its number band", func(m *Model) { m.Spec.States[1].Lifecycle.StageLabel = "stage/030-analysing" }, CodeBadStageLabel},
		{"stage label with a bad slug", func(m *Model) { m.Spec.States[1].Lifecycle.StageLabel = "stage/020-Analysing" }, CodeBadStageLabel},
		{"stage label on an unnumbered state", func(m *Model) { m.Spec.States[7].Lifecycle.StageLabel = "stage/100-published" }, CodeBadStageLabel},
		{"unknown fact", func(m *Model) { m.Spec.Derivation.Rules[0].When[0].Fact = "weather" }, CodeUnknownFact},
		{"bad operator", func(m *Model) { m.Spec.Derivation.Rules[0].When[0].Op = OpHas }, CodeBadOp},
		{"scalar op without value", func(m *Model) { m.Spec.Derivation.Rules[2].When[0].Value = "" }, CodeBadOp},
		{"rules mode with no rules", func(m *Model) { m.Spec.Derivation.Rules = nil }, CodeNoRules},
		{"rule names unknown state", func(m *Model) { m.Spec.Derivation.Rules[0].State = "ghost" }, CodeUnknownState},
		{"bad derivation mode", func(m *Model) { m.Spec.Derivation.Mode = "oracle" }, CodeBadMode},
		{"transition on undeclared event", func(m *Model) { m.Spec.Transitions[0].On = "thunder" }, CodeUnknownEvent},
		{"transition needs unknown gate", func(m *Model) { m.Spec.Transitions[0].GateRef = "ghost" }, CodeUnknownGate},
		{"event actor is not a role", func(m *Model) { m.Spec.Events[0].Actor = "ghost" }, CodeUnknownRole},
		{"bookkeeping on undeclared event", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "thunder", Action: "comment"}}
		}, CodeUnknownEvent},
		{"bookkeeping action outside safe list", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: "open-issue"}}
		}, CodeBadAction},
		{"bookkeeping comment needs a body", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: EffectComment}}
		}, CodeBadAction},
		{"bookkeeping comment body is bounded", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: EffectComment, Params: map[string]string{"body": strings.Repeat("x", maxFollowUpCommentBody+1)}}}
		}, CodeBadAction},
		{"bookkeeping comment body must not mention", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: EffectComment, Params: map[string]string{"body": "ping @everyone"}}}
		}, CodeBadAction},
		{"bookkeeping label is workflow owned", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: EffectAddLabel, Params: map[string]string{"label": "someone-elses-label"}}}
		}, CodeBadAction},
		{"bookkeeping assignment needs a login", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: EffectAssign}}
		}, CodeBadAction},
		{"bookkeeping assignment login is a GitHub login", func(m *Model) {
			m.Spec.Bookkeeping = []Effect{{On: "accepted", Action: EffectAssign, Params: map[string]string{"login": "not a login!"}}}
		}, CodeBadAction},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := techdocs(t)
			tc.mut(m)
			p, diags, err := Compile(m)
			if err == nil || p != nil {
				t.Fatalf("compiled; diags %+v", diags)
			}
			if !strings.Contains(err.Error(), ErrCompile.Error()) {
				t.Fatalf("err %v does not wrap ErrCompile", err)
			}
			found := false
			for _, d := range diags {
				if d.Code == tc.code && d.Severity == DiagError {
					found = true
				}
			}
			if !found {
				t.Fatalf("want %s in %+v", tc.code, diags)
			}
		})
	}
}

func TestCompileWarnings(t *testing.T) {
	m := techdocs(t)
	m.Spec.Gates[0].Confidence = ConfidenceInferred
	m.Spec.Events[0].Confidence = ConfidenceInferred
	p, diags, err := Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range diags {
		if d.Code == CodeInferred && d.Severity == DiagWarning {
			n++
		}
	}
	if n != 2 || len(p.Diagnostics) != len(diags) {
		t.Fatalf("inferred warnings %d; profile carries %d of %d", n, len(p.Diagnostics), len(diags))
	}

	m = techdocs(t)
	m.Spec.Derivation.Mode = DerivationBuiltin
	if _, diags, err = Compile(m); err != nil {
		t.Fatal(err)
	}
	if len(diags) != 1 || diags[0].Code != CodeBadMode || diags[0].Severity != DiagWarning {
		t.Fatalf("builtin with rules: %+v", diags)
	}
}

func TestCompileInvalidModel(t *testing.T) {
	m := techdocs(t)
	m.Spec.Initial = "ghost"
	p, diags, err := Compile(m)
	if err == nil || p != nil || len(diags) != 1 || diags[0].Code != "invalid" {
		t.Fatalf("%v %+v", err, diags)
	}
}

// A closure edge out of an agent state is an observation, not a way for
// the agent to reach an outcome unsupervised; a merge edge is.
func TestCompileClosureEdgesAreNotAgentPaths(t *testing.T) {
	m := techdocs(t)
	if _, _, err := Compile(m); err != nil {
		t.Fatal(err)
	}
	m.Spec.Transitions = append(m.Spec.Transitions, Transition{From: "drafting", To: "published", On: "merged"})
	_, diags, err := Compile(m)
	if err == nil {
		t.Fatal("agent merging its own draft must be refused")
	}
	if !strings.Contains(err.Error(), CodeAgentNoHumanGate+" drafting") {
		t.Fatalf("%v %+v", err, diags)
	}
}

func TestCompileGateNotEnforcedWarning(t *testing.T) {
	m := techdocs(t)
	m.Spec.Gates[0].MinApprovals = 2
	_, diags, err := Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range diags {
		if d.Code == CodeGateNotEnforced && d.Severity == DiagWarning {
			n++
			if d.Subject != m.Spec.Gates[0].ID {
				t.Fatalf("gate-not-enforced warning on unexpected gate %q", d.Subject)
			}
		}
	}
	if n != 1 {
		t.Fatalf("gate-not-enforced warnings %d: %+v", n, diags)
	}
}

// Zero and one approval are today's behaviour — one release suffices — so
// they compile silently; only a count above one is unenforced (#28660).
func TestCompileGateNotEnforcedSilentBelowTwo(t *testing.T) {
	for _, n := range []int{0, 1} {
		m := techdocs(t)
		m.Spec.Gates[0].MinApprovals = n
		m.Spec.Gates[1].MinApprovals = n
		_, diags, err := Compile(m)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range diags {
			if d.Code == CodeGateNotEnforced {
				t.Fatalf("minApprovals=%d: unexpected gate-not-enforced diagnostic: %+v", n, d)
			}
		}
	}
}

func TestCompileEngineContract(t *testing.T) {
	for _, tc := range []struct {
		name, engine string
		warn         bool
	}{
		{name: "implicit"},
		{name: "explicit", engine: "1"},
		{name: "unknown", engine: "999", warn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := techdocs(t)
			m.Spec.Engine = tc.engine
			profile, diags, err := Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			if profile.Engine != "1" {
				t.Fatalf("effective engine = %q, want 1", profile.Engine)
			}
			var warned bool
			for _, diag := range diags {
				if diag.Code != CodeUnknownEngine {
					continue
				}
				warned = true
				if diag.Severity != DiagWarning || diag.Subject != "spec.engine" ||
					!strings.Contains(diag.Detail, tc.engine) {
					t.Fatalf("unexpected engine diagnostic: %+v", diag)
				}
			}
			if warned != tc.warn {
				t.Fatalf("engine warning = %t, want %t (diagnostics: %+v)", warned, tc.warn, diags)
			}
		})
	}
}
