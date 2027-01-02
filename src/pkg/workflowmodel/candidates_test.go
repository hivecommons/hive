package workflowmodel

import (
	"testing"
)

// candidateModel is the smallest model that declares release candidates
// (hivecommons/hive#28730): a candidate column with the four states the
// Bluefin case uses, a human-released promotion gate, and the candidates
// section itself.
func candidateModel() *Model {
	return &Model{
		APIVersion: APIVersion,
		Kind:       KindWorkflowModel,
		Metadata:   Metadata{Name: "candidates-test"},
		Spec: Spec{
			Meta:    Meta{Version: "1"},
			Scope:   Scope{Repository: "*"},
			Initial: "open",
			Columns: []Column{
				{ID: "open", Label: "Open", States: []string{"open"}},
				{ID: "release", Label: "Release", States: []string{"candidate-testing", "awaiting-promotion", "candidate-promoted", "candidate-replaced"}},
				{ID: "done", Label: "Done", Terminal: true, States: []string{"closed"}},
			},
			States: []State{
				{ID: "open", Label: "Open", Owner: OwnerExternalObservation, Lifecycle: StateLifecycle{Column: "open"}},
				{ID: "closed", Label: "Closed", Owner: OwnerExternalObservation, Type: StateFinal, Lifecycle: StateLifecycle{Column: "done"}},
				{ID: "candidate-testing", Label: "Candidate testing", Owner: OwnerExternalService, Lifecycle: StateLifecycle{Column: "release", Kinds: []ItemKind{KindCandidate}}},
				{ID: "awaiting-promotion", Label: "Awaiting promotion", Owner: OwnerHuman, Lifecycle: StateLifecycle{Column: "release", Kinds: []ItemKind{KindCandidate}}},
				{ID: "candidate-promoted", Label: "Candidate promoted", Owner: OwnerHuman, Type: StateFinal, Lifecycle: StateLifecycle{Column: "release", Kinds: []ItemKind{KindCandidate}}},
				{ID: "candidate-replaced", Label: "Candidate replaced", Owner: OwnerExternalObservation, Type: StateFinal, Lifecycle: StateLifecycle{Column: "release", Kinds: []ItemKind{KindCandidate}}},
			},
			Transitions: []Transition{
				{From: "open", To: "closed"},
				{From: "candidate-testing", To: "awaiting-promotion"},
				{From: "candidate-testing", To: "candidate-replaced"},
				{From: "awaiting-promotion", To: "candidate-promoted", GateRef: "promote"},
				{From: "awaiting-promotion", To: "candidate-replaced"},
			},
			Derivation: Derivation{Mode: DerivationBuiltin},
			Gates:      []Gate{{ID: "promote", ReleasedBy: "maintainer"}},
			Roles:      []RoleDef{{ID: "maintainer", Kind: RolePermission, Human: true}},
			Candidates: &Candidates{
				Tags: []string{"sha256:*"},
				Rules: []Rule{
					{ID: "promoted", State: "candidate-promoted", When: []Predicate{{Fact: "candidate.promoted", Op: OpTrue}}},
					{ID: "replaced", State: "candidate-replaced", When: []Predicate{{Fact: "candidate.replaced", Op: OpTrue}}},
					{ID: "tests-passed", State: "awaiting-promotion", When: []Predicate{{Fact: "candidate.tests", Op: OpIs, Value: "green"}}},
					{ID: "testing", State: "candidate-testing", When: []Predicate{{Fact: "candidate.tests", Op: OpNot, Value: "green"}}},
				},
				Promoted: "candidate-promoted",
			},
		},
	}
}

// A valid candidates section compiles and lands on the Profile.
func TestCompileCandidates(t *testing.T) {
	p, diags, err := Compile(candidateModel())
	if err != nil {
		t.Fatalf("%v\n%+v", err, diags)
	}
	if p.Candidates == nil || p.Candidates.Promoted != "candidate-promoted" || len(p.Candidates.Rules) != 4 {
		t.Fatalf("profile candidates: %+v", p.Candidates)
	}
	for _, d := range diags {
		if d.Severity == DiagError {
			t.Errorf("unexpected error diagnostic %+v", d)
		}
	}
}

// Only the names the bundle declares count as candidates.
func TestCandidatesCounts(t *testing.T) {
	var none *Candidates
	if none.Counts("sha256:abc") {
		t.Fatal("a nil declaration counts nothing")
	}
	cd := &Candidates{Tags: []string{"sha256:*"}, Releases: []string{"stable-*"}}
	for _, id := range []string{"sha256:abc", "SHA256:ABC", "stable-2026.12"} {
		if !cd.Counts(id) {
			t.Errorf("%q must count", id)
		}
	}
	for _, id := range []string{"latest", "v1.0", "sha256"} {
		if cd.Counts(id) {
			t.Errorf("%q must not count", id)
		}
	}
}

// Each candidates refusal produces its code and no Profile.
func TestCompileCandidateRefusals(t *testing.T) {
	cases := []struct {
		name string
		mut  func(m *Model)
		code string
	}{
		{"candidate state without the declaration", func(m *Model) { m.Spec.Candidates = nil }, CodeCandidateNotDeclared},
		{"no tag or release counts", func(m *Model) { m.Spec.Candidates.Tags = nil }, CodeCandidateNoSources},
		{"no rules", func(m *Model) { m.Spec.Candidates.Rules = nil }, CodeCandidateNoRules},
		{"rule reaches a state that is not for candidates", func(m *Model) {
			m.Spec.Candidates.Rules[3].State = "open"
		}, CodeCandidateState},
		{"rule names another kind", func(m *Model) {
			m.Spec.Candidates.Rules[3].Kind = KindIssue
		}, CodeCandidateState},
		{"candidate state carries a stage number", func(m *Model) {
			m.Spec.States[2].Lifecycle.Number = 10
		}, CodeCandidateNumberedState},
		{"promotion without the promoted fact", func(m *Model) {
			m.Spec.Candidates.Rules[0].When = []Predicate{{Fact: "candidate.tests", Op: OpIs, Value: "green"}}
		}, CodeCandidatePromotion},
		{"promotion through a gate no human releases", func(m *Model) {
			m.Spec.Roles[0].Human = false
		}, CodeCandidatePromotion},
		{"promotion through no gate at all", func(m *Model) {
			m.Spec.Transitions[3].GateRef = ""
		}, CodeCandidatePromotion},
		{"promoted state is unknown", func(m *Model) {
			m.Spec.Candidates.Promoted = "ghost"
		}, CodeUnknownState},
		{"candidate fact outside the vocabulary", func(m *Model) {
			m.Spec.Candidates.Rules[3].When[0].Fact = "weather"
		}, CodeUnknownFact},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := candidateModel()
			tc.mut(m)
			p, diags, err := Compile(m)
			if err == nil || p != nil {
				t.Fatalf("compiled; diags %+v", diags)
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

// A model that declares no candidates compiles exactly as before: the
// section is nil on the Profile and no state of it says candidate.
func TestCompileNoCandidates(t *testing.T) {
	m := candidateModel()
	m.Spec.Candidates = nil
	for i := range m.Spec.States {
		m.Spec.States[i].Lifecycle.Kinds = nil
	}
	p, _, err := Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	if p.Candidates != nil {
		t.Fatalf("profile carries candidates: %+v", p.Candidates)
	}
	if (*Candidates)(nil).Counts("sha256:abc") {
		t.Fatal("nil candidates must count nothing")
	}
}
