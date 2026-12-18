package complexity

import (
	"context"
	"testing"
	"time"
)

func fullHotspots(floor int) []Function {
	var fs []Function
	for i := 0; i < maxHotspots; i++ {
		fs = append(fs, Function{File: "pkg/filler.go", Name: string(rune('a' + i)), Cyclo: floor + i})
	}
	return fs
}

func TestDiffFunctionRegressions(t *testing.T) {
	prev := Snapshot{Threshold: 15, Hotspots: append(fullHotspots(18), Function{File: "a.go", Name: "Rose", Cyclo: 20}, Function{File: "a.go", Name: "Fell", Cyclo: 30})}
	cur := Snapshot{Threshold: 15, Hotspots: []Function{
		{File: "a.go", Name: "Rose", Cyclo: 25},    // listed before, rose
		{File: "a.go", Name: "Fell", Cyclo: 22},    // listed before, fell
		{File: "b.go", Name: "Entered", Cyclo: 21}, // unlisted before, above the old floor
		{File: "c.go", Name: "Below", Cyclo: 18},   // unlisted before, at the old floor
		{File: "d.go", Name: "Small", Cyclo: 12},   // under the threshold
	}}
	got := Diff(prev, cur)
	if len(got) != 2 {
		t.Fatalf("Diff = %+v, want Rose and Entered", got)
	}
	if got[0].Name != "Rose" || got[0].Before != 20 || got[0].After != 25 || got[0].BeforeBound {
		t.Errorf("Rose = %+v", got[0])
	}
	if got[1].Name != "Entered" || got[1].Before != 18 || !got[1].BeforeBound || got[1].Key() != "file:b.go" {
		t.Errorf("Entered = %+v", got[1])
	}
}

func TestDiffShortPreviousListMeansNewFunction(t *testing.T) {
	prev := Snapshot{Threshold: 15, Hotspots: []Function{{File: "a.go", Name: "Old", Cyclo: 30}}}
	cur := Snapshot{Threshold: 15, Hotspots: []Function{{File: "a.go", Name: "Old", Cyclo: 30}, {File: "a.go", Name: "New", Cyclo: 16}}}
	got := Diff(prev, cur)
	if len(got) != 1 || got[0].Name != "New" || got[0].Before != 0 || got[0].BeforeBound {
		t.Fatalf("Diff = %+v, want only New from 0", got)
	}
}

func TestDiffWarningRegressions(t *testing.T) {
	prev := Snapshot{WarningsByTool: map[string]int{"go vet": 3, "staticcheck": 9}}
	cur := Snapshot{WarningsByTool: map[string]int{"go vet": 5, "staticcheck": 9, "newtool": 40}}
	got := Diff(prev, cur)
	if len(got) != 1 {
		t.Fatalf("Diff = %+v, want only go vet (a tool new to the snapshot is not a regression)", got)
	}
	r := got[0]
	if r.Kind != RegressionWarnings || r.Name != "go vet" || r.Before != 3 || r.After != 5 || r.Key() != "warnings:go vet" {
		t.Errorf("warning regression = %+v", r)
	}
}

func TestRegressionScore(t *testing.T) {
	r := Regression{Before: 10, After: 20}
	if got := r.Score(3); got != 20*3*10 {
		t.Errorf("Score(3) = %v", got)
	}
	if got := r.Score(0); got != 20*1*10 {
		t.Errorf("Score(0) = %v, churn below 1 must count as 1", got)
	}
}

func TestPrevious(t *testing.T) {
	root := t.TempDir()
	if _, ok, err := Previous(root, "o/r", "2026-03"); err != nil || ok {
		t.Fatalf("empty root: ok=%v err=%v", ok, err)
	}
	for _, m := range []string{"2026-01", "2026-02", "2026-03"} {
		if _, err := Write(root, Snapshot{SchemaVersion: SchemaVersion, Repo: "o/r", Month: m}); err != nil {
			t.Fatal(err)
		}
	}
	s, ok, err := Previous(root, "o/r", "2026-03")
	if err != nil || !ok || s.Month != "2026-02" {
		t.Fatalf("Previous(2026-03) = %q ok=%v err=%v, want 2026-02", s.Month, ok, err)
	}
	if _, ok, _ := Previous(root, "o/r", "2026-01"); ok {
		t.Error("no snapshot precedes the first month")
	}
}

func TestRunnerOnWrittenSeesEachNewSnapshot(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	r, _, _ := newRunner(t, []string{"o/a"}, now)
	var got []Snapshot
	r.OnWritten = func(_ context.Context, s Snapshot) { got = append(got, s) }
	r.RunOnce(context.Background())
	if len(got) != 1 || got[0].Repo != "o/a" || got[0].Month != "2026-10" || got[0].Functions == 0 {
		t.Fatalf("OnWritten got %+v, want the written o/a snapshot", got)
	}
	r.RunOnce(context.Background())
	if len(got) != 1 {
		t.Fatalf("a skipped repo must not call OnWritten again, got %d calls", len(got))
	}
}

func TestDiffBoundaries(t *testing.T) {
	// A function exactly at the threshold is not over it.
	prev := Snapshot{Threshold: 15, Hotspots: []Function{{File: "a.go", Name: "At", Cyclo: 14}}}
	cur := Snapshot{Threshold: 15, Hotspots: []Function{{File: "a.go", Name: "At", Cyclo: 15}}}
	if got := Diff(prev, cur); len(got) != 0 {
		t.Errorf("at threshold = %+v, want none", got)
	}

	// An unset threshold means DefaultThreshold, not 0.
	prev = Snapshot{Hotspots: []Function{{File: "a.go", Name: "Low", Cyclo: 5}}}
	cur = Snapshot{Hotspots: []Function{{File: "a.go", Name: "Low", Cyclo: 10}}}
	if got := Diff(prev, cur); len(got) != 0 {
		t.Errorf("threshold 0 = %+v, want none under DefaultThreshold", got)
	}

	// A previous list of exactly maxHotspots entries is full, so an unlisted
	// function's Before is the floor bound, not 0.
	prev = Snapshot{Threshold: 15, Hotspots: fullHotspots(18)}
	cur = Snapshot{Threshold: 15, Hotspots: []Function{{File: "b.go", Name: "Entered", Cyclo: 20}}}
	got := Diff(prev, cur)
	if len(got) != 1 || got[0].Before != 18 || !got[0].BeforeBound {
		t.Errorf("full list of %d = %+v, want Entered bounded by floor 18", maxHotspots, got)
	}
}

func TestRegressionDeltaIsAtLeastOne(t *testing.T) {
	if d := (Regression{Before: 7, After: 7}).Delta(); d != 1 {
		t.Errorf("Delta with no rise = %d, want 1", d)
	}
}

func TestDiffSortsByKindFileName(t *testing.T) {
	prev := Snapshot{Threshold: 15,
		Hotspots: []Function{
			{File: "b.go", Name: "Z", Cyclo: 16}, {File: "b.go", Name: "A", Cyclo: 16}, {File: "a.go", Name: "M", Cyclo: 16},
		},
		WarningsByTool: map[string]int{"vet": 1}}
	cur := Snapshot{Threshold: 15,
		Hotspots: []Function{
			{File: "b.go", Name: "Z", Cyclo: 20}, {File: "b.go", Name: "A", Cyclo: 20}, {File: "a.go", Name: "M", Cyclo: 20},
		},
		WarningsByTool: map[string]int{"vet": 2}}
	var got []string
	for _, r := range Diff(prev, cur) {
		got = append(got, r.Kind+" "+r.File+" "+r.Name)
	}
	want := []string{"function a.go M", "function b.go A", "function b.go Z", "warnings  vet"}
	if len(got) != len(want) {
		t.Fatalf("Diff order = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Diff order = %q, want %q", got, want)
		}
	}
}
