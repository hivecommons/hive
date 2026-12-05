package refactor

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/evidence/complexity"
	"github.com/hivecommons/hive/pkg/hotspot"
)

func TestDiffFullMeasurementsAndChurn(t *testing.T) {
	old := complexity.Snapshot{Repo: "org/repo", Month: "2026-01", FunctionMeasurements: []complexity.Function{
		{File: "a.go", Name: "A", Cyclo: 16}, {File: "b.go", Name: "B", Cyclo: 18}, {File: "c.go", Name: "C", Cyclo: 5},
	}}
	current := complexity.Snapshot{Repo: "org/repo", Month: "2026-02", Threshold: 15, FunctionMeasurements: []complexity.Function{
		{File: "a.go", Name: "A", Cyclo: 18}, {File: "b.go", Name: "B", Cyclo: 20}, {File: "c.go", Name: "C", Cyclo: 6}, {File: "d.go", Name: "New", Cyclo: 30},
	}}
	got := Diff(old, current, []hotspot.Hotspot{{Repo: "org/repo", File: "a.go", PRs: 4}, {Repo: "org/repo", File: "b.go", PRs: 1}, {Repo: "other/repo", File: "b.go", PRs: 100}})
	ids := []string{"complexity/2026-01.json", "complexity/2026-02.json"}
	want := []Candidate{
		{Repo: "org/repo", File: "a.go", Function: "A", PreviousComplexity: 16, Complexity: 18, Regression: 2, Churn: 4, Score: 144, EvidenceIDs: ids},
		{Repo: "org/repo", File: "b.go", Function: "B", PreviousComplexity: 18, Complexity: 20, Regression: 2, Churn: 1, Score: 40, EvidenceIDs: ids},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestDiffOldSnapshotsAndAmbiguousFunctions(t *testing.T) {
	old := complexity.Snapshot{Repo: "org/repo", Month: "2026-01", Hotspots: []complexity.Function{
		{File: "a.go", Name: "A", Cyclo: 16}, {File: "dup.go", Name: "D", Cyclo: 16}, {File: "dup.go", Name: "D", Cyclo: 17},
	}}
	current := complexity.Snapshot{Repo: "org/repo", Month: "2026-02", Hotspots: []complexity.Function{
		{File: "a.go", Name: "A", Cyclo: 20}, {File: "dup.go", Name: "D", Cyclo: 21}, {File: "new.go", Name: "N", Cyclo: 30},
	}}
	got := Diff(old, current, nil)
	if len(got) != 1 || got[0].Function != "A" || got[0].Score != 0 {
		t.Fatalf("unexpected candidates: %+v", got)
	}
	current.Month = old.Month
	if got := Diff(old, current, nil); len(got) != 0 {
		t.Fatalf("same snapshot yielded %+v", got)
	}
	current.Month, current.Repo = "2026-02", "other/repo"
	if got := Diff(old, current, nil); len(got) != 0 {
		t.Fatalf("different repos yielded %+v", got)
	}
}

func TestDiffUsesCompleteMeasurementsAndStableTies(t *testing.T) {
	old := complexity.Snapshot{Repo: "o/r", Month: "2026-01",
		Hotspots: []complexity.Function{{File: "stale.go", Name: "Stale", Cyclo: 16}},
		FunctionMeasurements: []complexity.Function{
			{File: "b.go", Name: "B", Cyclo: 16},
			{File: "a.go", Name: "A", Cyclo: 16},
			{File: "dup.go", Name: "D", Cyclo: 16},
			{File: "dup.go", Name: "D", Cyclo: 17},
			{File: "dup.go", Name: "D", Cyclo: 18},
		}}
	current := complexity.Snapshot{Repo: "o/r", Month: "2026-02",
		Hotspots: []complexity.Function{{File: "stale.go", Name: "Stale", Cyclo: 20}},
		FunctionMeasurements: []complexity.Function{
			{File: "b.go", Name: "B", Cyclo: 20},
			{File: "a.go", Name: "A", Cyclo: 20},
			{File: "dup.go", Name: "D", Cyclo: 25},
		}}
	got := Diff(old, current, nil)
	if len(got) != 2 || got[0].File != "a.go" || got[1].File != "b.go" {
		t.Fatalf("unexpected candidates: %+v", got)
	}
	current.FunctionMeasurements = []complexity.Function{}
	if got := Diff(old, current, nil); len(got) != 0 {
		t.Fatalf("empty complete measurements fell back to hotspots: %+v", got)
	}
}

func TestDiffRejectsUnusableSnapshotPairs(t *testing.T) {
	fs := []complexity.Function{{File: "a.go", Name: "A", Cyclo: 16}}
	grown := []complexity.Function{{File: "a.go", Name: "A", Cyclo: 30}}
	valid := func() (complexity.Snapshot, complexity.Snapshot) {
		return complexity.Snapshot{Repo: "o/r", Month: "2026-01", FunctionMeasurements: fs},
			complexity.Snapshot{Repo: "o/r", Month: "2026-02", FunctionMeasurements: grown}
	}
	if old, cur := valid(); len(Diff(old, cur, nil)) != 1 {
		t.Fatal("valid pair produced no candidate")
	}
	for name, mutate := range map[string]func(old, cur *complexity.Snapshot){
		"empty repo":         func(old, cur *complexity.Snapshot) { old.Repo, cur.Repo = "", "" },
		"bad previous month": func(old, _ *complexity.Snapshot) { old.Month = "January" },
		"bad current month":  func(_, cur *complexity.Snapshot) { cur.Month = "2026-13" },
		"current not newer":  func(old, cur *complexity.Snapshot) { old.Month, cur.Month = "2026-03", "2026-02" },
		"unnamed function": func(old, cur *complexity.Snapshot) {
			cur.FunctionMeasurements = []complexity.Function{{File: "a.go", Cyclo: 30}}
		},
		"below set threshold": func(_, cur *complexity.Snapshot) { cur.Threshold = 40 },
	} {
		old, cur := valid()
		mutate(&old, &cur)
		if got := Diff(old, cur, nil); len(got) != 0 {
			t.Fatalf("%s: got %+v, want none", name, got)
		}
	}
}
