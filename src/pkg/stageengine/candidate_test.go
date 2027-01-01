package stageengine_test

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// candidateProfile compiles the smallest model that declares release
// candidates, the same shape pkg/workflowmodel's candidates_test uses.
func candidateProfile(t *testing.T) *workflowmodel.Profile {
	t.Helper()
	m := &workflowmodel.Model{
		APIVersion: workflowmodel.APIVersion,
		Kind:       workflowmodel.KindWorkflowModel,
		Metadata:   workflowmodel.Metadata{Name: "candidates-test"},
		Spec: workflowmodel.Spec{
			Meta:    workflowmodel.Meta{Version: "1"},
			Scope:   workflowmodel.Scope{Repository: "*"},
			Initial: "open",
			Columns: []workflowmodel.Column{
				{ID: "open", Label: "Open", States: []string{"open"}},
				{ID: "release", Label: "Release", States: []string{"candidate-testing", "awaiting-promotion", "candidate-promoted", "candidate-replaced"}},
				{ID: "done", Label: "Done", Terminal: true, States: []string{"closed"}},
			},
			States: []workflowmodel.State{
				{ID: "open", Label: "Open", Owner: workflowmodel.OwnerExternalObservation, Lifecycle: workflowmodel.StateLifecycle{Column: "open"}},
				{ID: "closed", Label: "Closed", Owner: workflowmodel.OwnerExternalObservation, Type: workflowmodel.StateFinal, Lifecycle: workflowmodel.StateLifecycle{Column: "done"}},
				{ID: "candidate-testing", Label: "Candidate testing", Owner: workflowmodel.OwnerExternalService, Lifecycle: workflowmodel.StateLifecycle{Column: "release", Kinds: []workflowmodel.ItemKind{workflowmodel.KindCandidate}}},
				{ID: "awaiting-promotion", Label: "Awaiting promotion", Owner: workflowmodel.OwnerHuman, Lifecycle: workflowmodel.StateLifecycle{Column: "release", Kinds: []workflowmodel.ItemKind{workflowmodel.KindCandidate}}},
				{ID: "candidate-promoted", Label: "Candidate promoted", Owner: workflowmodel.OwnerHuman, Type: workflowmodel.StateFinal, Lifecycle: workflowmodel.StateLifecycle{Column: "release", Kinds: []workflowmodel.ItemKind{workflowmodel.KindCandidate}}},
				{ID: "candidate-replaced", Label: "Candidate replaced", Owner: workflowmodel.OwnerExternalObservation, Type: workflowmodel.StateFinal, Lifecycle: workflowmodel.StateLifecycle{Column: "release", Kinds: []workflowmodel.ItemKind{workflowmodel.KindCandidate}}},
			},
			Transitions: []workflowmodel.Transition{
				{From: "open", To: "closed"},
				{From: "candidate-testing", To: "awaiting-promotion"},
				{From: "candidate-testing", To: "candidate-replaced"},
				{From: "awaiting-promotion", To: "candidate-promoted", GateRef: "promote"},
				{From: "awaiting-promotion", To: "candidate-replaced"},
			},
			Derivation: workflowmodel.Derivation{Mode: workflowmodel.DerivationBuiltin},
			Gates:      []workflowmodel.Gate{{ID: "promote", ReleasedBy: "maintainer"}},
			Roles:      []workflowmodel.RoleDef{{ID: "maintainer", Kind: workflowmodel.RolePermission, Human: true}},
			Candidates: &workflowmodel.Candidates{
				Tags: []string{"sha256:*"},
				Rules: []workflowmodel.Rule{
					{ID: "promoted", State: "candidate-promoted", When: []workflowmodel.Predicate{{Fact: "candidate.promoted", Op: workflowmodel.OpTrue}}},
					{ID: "replaced", State: "candidate-replaced", When: []workflowmodel.Predicate{{Fact: "candidate.replaced", Op: workflowmodel.OpTrue}}},
					{ID: "tests-passed", State: "awaiting-promotion", When: []workflowmodel.Predicate{{Fact: "candidate.tests", Op: workflowmodel.OpIs, Value: "green"}}},
					{ID: "testing", State: "candidate-testing", When: []workflowmodel.Predicate{{Fact: "candidate.tests", Op: workflowmodel.OpNot, Value: "green"}}},
				},
				Promoted: "candidate-promoted",
			},
		},
	}
	p, diags, err := workflowmodel.Compile(m)
	if err != nil {
		t.Fatalf("%v %+v", err, diags)
	}
	return p
}

func candidateFacts(digest string, prs []int, tests string) stageengine.Facts {
	return stageengine.Facts{
		Ref:       stageengine.Ref{Owner: "acme", Repo: "widgets", Kind: stagelabels.CandidateItem, Digest: digest},
		Candidate: &stageengine.CandidateFacts{PRs: prs, Tests: tests},
	}
}

func newCandidateEngine(p *workflowmodel.Profile) *stageengine.CandidateEngine {
	return stageengine.NewCandidateEngine(stageengine.CandidateOptions{
		WorkflowFor: func(string, string) *workflowmodel.Profile { return p },
		Now:         func() time.Time { return time.Unix(0, 0).UTC() },
	})
}

// A candidate with three pull requests passes its tests and is promoted;
// the promotion comes only from the promoted fact, which is a person's
// evidence — the ACMM cap.
func TestCandidateEnginePromotes(t *testing.T) {
	eng := newCandidateEngine(candidateProfile(t))
	prs := []int{2, 3, 4}

	f := candidateFacts("sha256:1111", prs, "running")
	trs, err := eng.Observe(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(trs) != 1 || trs[0].To != "candidate-testing" || trs[0].From != "" {
		t.Fatalf("first observation: %+v", trs)
	}

	f = candidateFacts("sha256:1111", prs, "green")
	if trs, err = eng.Observe(f); err != nil {
		t.Fatal(err)
	}
	if len(trs) != 1 || trs[0].To != "awaiting-promotion" {
		t.Fatalf("tests passed: %+v", trs)
	}

	// Green tests alone never promote: the record waits for a person.
	f = candidateFacts("sha256:1111", prs, "green")
	f.Candidate.Promoted = true
	if trs, err = eng.Observe(f); err != nil {
		t.Fatal(err)
	}
	if len(trs) != 1 || trs[0].To != "candidate-promoted" || trs[0].Ended {
		t.Fatalf("promoted: %+v", trs)
	}
	recs := eng.Records()
	if len(recs) != 1 || !recs[0].Promoted || recs[0].Ended {
		t.Fatalf("records: %+v", recs)
	}
}

// A newer digest replaces a candidate that is still being tested; the
// older record ends, and the newer one starts again at testing — results
// for one digest never count for another, even the other's green.
func TestCandidateEngineReplaces(t *testing.T) {
	eng := newCandidateEngine(candidateProfile(t))
	if _, err := eng.Observe(candidateFacts("sha256:1111", []int{2, 3, 4}, "green")); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Observe(candidateFacts("sha256:2222", []int{6}, "running")); err != nil {
		t.Fatal(err)
	}
	trs, err := eng.Observe(candidateFacts("sha256:3333", []int{7, 8}, "unknown"))
	if err != nil {
		t.Fatal(err)
	}
	// sha256:1111 was awaiting promotion, not promoted, so sha256:2222
	// already ended it; sha256:2222 now ends while it is still being
	// tested, and sha256:3333 starts.
	if len(trs) != 2 {
		t.Fatalf("want the end and the new candidate, got %+v", trs)
	}
	if tr := trs[0]; !tr.Ended || tr.To != "candidate-replaced" || tr.Ref.Digest != "sha256:2222" {
		t.Fatalf("older candidate did not end in candidate-replaced: %+v", tr)
	}
	if last := trs[1]; last.Ended || last.To != "candidate-testing" || last.Ref.Digest != "sha256:3333" {
		t.Fatalf("new candidate: %+v", last)
	}
	// The new digest's own tests are unknown: it does not inherit
	// sha256:1111's or sha256:2222's green.
	recs := eng.Records()
	if len(recs) != 3 {
		t.Fatalf("records: %+v", recs)
	}
	for _, rec := range recs {
		if rec.Ref.Digest == "sha256:3333" && (rec.State != "candidate-testing" || rec.Tests != "unknown") {
			t.Fatalf("new digest inherited results: %+v", rec)
		}
	}
	// A promoted record is done, not replaced: a newer digest after it
	// changes nothing about it.
	promoted := candidateFacts("sha256:4444", []int{9}, "running")
	promoted.Candidate.Promoted = true
	if _, err := eng.Observe(promoted); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Observe(candidateFacts("sha256:5555", []int{10}, "running")); err != nil {
		t.Fatal(err)
	}
	for _, rec := range eng.Records() {
		if rec.Ref.Digest == "sha256:4444" && (rec.Ended || rec.State != "candidate-promoted") {
			t.Fatalf("promoted candidate was replaced: %+v", rec)
		}
	}
}

// A pull request that is in no candidate is in none: the engine records
// only the change requests an observation carried.
func TestCandidateEnginePRInNoCandidate(t *testing.T) {
	eng := newCandidateEngine(candidateProfile(t))
	if _, err := eng.Observe(candidateFacts("sha256:1111", []int{2, 3, 4}, "green")); err != nil {
		t.Fatal(err)
	}
	if got := eng.CandidatesForPR("acme", "widgets", 5); len(got) != 0 {
		t.Fatalf("pull request 5 is in %+v", got)
	}
	got := eng.CandidatesForPR("acme", "widgets", 3)
	if len(got) != 1 || got[0].Ref.Digest != "sha256:1111" {
		t.Fatalf("pull request 3: %+v", got)
	}
	// Another repository's candidates never answer for this one.
	if g := eng.CandidatesForPR("acme", "other", 3); len(g) != 0 {
		t.Fatalf("cross-repository membership: %+v", g)
	}
}

// A workflow that declares no candidates records nothing, and a digest
// the bundle does not count is not a candidate.
func TestCandidateEngineNotDeclared(t *testing.T) {
	p := candidateProfile(t)
	eng := stageengine.NewCandidateEngine(stageengine.CandidateOptions{
		WorkflowFor: func(string, string) *workflowmodel.Profile { return nil },
		Now:         func() time.Time { return time.Unix(0, 0).UTC() },
	})
	if trs, err := eng.Observe(candidateFacts("sha256:1111", []int{2}, "green")); err != nil || len(trs) != 0 {
		t.Fatalf("unbound repository: %+v %v", trs, err)
	}
	if got := eng.Records(); len(got) != 0 {
		t.Fatalf("recorded without a workflow: %+v", got)
	}
	eng = newCandidateEngine(p)
	// v1.0 matches neither the tags nor the releases the bundle declares.
	if trs, err := eng.Observe(candidateFacts("v1.0", []int{2}, "green")); err != nil || len(trs) != 0 {
		t.Fatalf("uncounted digest: %+v %v", trs, err)
	}
	if got := eng.Records(); len(got) != 0 {
		t.Fatalf("recorded an uncounted digest: %+v", got)
	}
}

// DeriveCandidate evaluates the model's candidate rules over the shared
// fact vocabulary, abstains when no rule covers the facts, and never
// writes a stage: a candidate is not a forge item.
func TestDeriveCandidate(t *testing.T) {
	p := candidateProfile(t)
	d := stageengine.DeriveFromModel(p, stagelabels.CandidateItem)

	dec := d.Derive(candidateFacts("sha256:1111", []int{2}, "running"))
	if dec.Abstain || dec.Stage != stagelabels.None || dec.ModelState != "candidate-testing" {
		t.Fatalf("running: %+v", dec)
	}
	f := candidateFacts("sha256:1111", []int{2}, "green")
	f.Candidate.Promoted = true
	if dec = d.Derive(f); dec.Abstain || dec.ModelState != "candidate-promoted" || !dec.Terminal {
		t.Fatalf("promoted: %+v", dec)
	}
	// Wrong kind: the deriver abstains.
	if dec = d.Derive(prFacts()); !dec.Abstain {
		t.Fatalf("pr facts derived a candidate: %+v", dec)
	}
	// A workflow without candidates covers no candidate.
	none := stageengine.DeriveFromModel(techdocsProfile(t), stagelabels.CandidateItem)
	if dec = none.Derive(candidateFacts("sha256:1111", nil, "green")); !dec.Abstain {
		t.Fatalf("techdocs derived a candidate: %+v", dec)
	}
}

// The candidate item kind carries no stage label, whatever stage is asked
// of it, and renders as "candidate".
func TestCandidateItemKind(t *testing.T) {
	if got := stagelabels.CandidateItem.String(); got != "candidate" {
		t.Fatalf("String() = %q", got)
	}
	for _, s := range []stagelabels.Stage{stagelabels.Actionable, stagelabels.MergeQueue, stagelabels.Excluded} {
		if s.Applies(stagelabels.CandidateItem) {
			t.Fatalf("%s applies to a candidate", s)
		}
		if got := s.For(stagelabels.CandidateItem); got != stagelabels.None {
			t.Fatalf("%s.For(candidate) = %s", s, got)
		}
	}
	if !stagelabels.None.Applies(stagelabels.CandidateItem) {
		t.Fatal("None must apply everywhere")
	}
}

// A candidate's Ref is keyed by its digest, so two candidates of one
// repository never collide with each other or with a forge item.
func TestCandidateRefKey(t *testing.T) {
	a := stageengine.Ref{Owner: "Acme", Repo: "Widgets", Kind: stagelabels.CandidateItem, Digest: "SHA256:AAA"}
	b := stageengine.Ref{Owner: "acme", Repo: "widgets", Kind: stagelabels.CandidateItem, Digest: "sha256:bbb"}
	pr := stageengine.Ref{Owner: "acme", Repo: "widgets", Number: 1, Kind: stagelabels.PRItem}
	if a.Key() != "acme/widgets@sha256:aaa" || b.Key() != "acme/widgets@sha256:bbb" || a.Key() == b.Key() {
		t.Fatalf("keys %q %q", a.Key(), b.Key())
	}
	if a.Key() == pr.Key() || a.String() != "Acme/Widgets@SHA256:AAA" {
		t.Fatalf("candidate key %q collides or String() is wrong: %q", a.Key(), a.String())
	}
}
