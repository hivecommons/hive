package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hotspot"
)

func TestRefactorFilerSnapshotsAndChurn(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	quality, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	other, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Project.Org = "o"
	cfg.Project.Repos = []string{"managed"}
	cfg.Agents = map[string]config.AgentConfig{"quality": {Enabled: true, BeadsDir: dir}}
	cfg.Evidence.Refactor.WeeklyCap = 1
	stores := map[string]*beads.Store{"quality": quality, "scanner": other}
	for _, repo := range []string{"o/managed", "o/unmanaged"} {
		for _, s := range []complexity.Snapshot{
			{Repo: repo, Month: "2026-01", FunctionMeasurements: []complexity.Function{{File: "a.go", Name: "A", Cyclo: 16}, {File: "b.go", Name: "B", Cyclo: 16}}},
			{Repo: repo, Month: "2026-02", FunctionMeasurements: []complexity.Function{{File: "a.go", Name: "A", Cyclo: 20}, {File: "b.go", Name: "B", Cyclo: 20}}},
		} {
			if _, err := complexity.Write(root, s); err != nil {
				t.Fatal(err)
			}
		}
	}
	now := time.Date(2026, 2, 20, 12, 0, 0, 0, time.UTC)
	hs, err := hotspot.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	hs.SetClock(func() time.Time { return now })
	hs.ObservePR("o/managed", 1, []string{"b.go", "b.go"}, now)
	hs.ObservePR("o/managed", 2, []string{"b.go"}, now)
	hs.ObservePR("o/managed", 3, []string{"a.go"}, now)

	previousRoot := github.ReviewEvidenceRoot
	github.ReviewEvidenceRoot = root
	t.Cleanup(func() { github.ReviewEvidenceRoot = previousRoot })
	// The live entry point must do nothing with the zero-value opt-in flag.
	runRefactorFiler(context.Background(), cfg, stores, restoreTestLogger())
	if got := quality.List(beads.ListFilter{}); len(got) != 0 {
		t.Fatalf("disabled filer created beads: %v", got)
	}
	cfg.Evidence.Refactor.Enabled = true
	// With the complexity filer on, this filer must stand down.
	cfg.Evidence.Complexity.RefactorBeads = true
	fileRefactorSnapshots(context.Background(), cfg, stores, restoreTestLogger(), root, hs, now)
	if got := quality.List(beads.ListFilter{}); len(got) != 0 {
		t.Fatalf("filer ran alongside complexity.refactor_beads: %+v", got)
	}
	cfg.Evidence.Complexity.RefactorBeads = false
	fileRefactorSnapshots(context.Background(), cfg, stores, restoreTestLogger(), root, hs, now)
	got := quality.List(beads.ListFilter{})
	if len(got) != 1 || !strings.Contains(got[0].Title, "b.go:B") || !strings.Contains(got[0].Notes, "churn: 2") {
		t.Fatalf("quality beads = %+v, want the highest-churn managed regression", got)
	}
	if !strings.Contains(got[0].Notes, "2026-01.json") || !strings.Contains(got[0].Notes, "2026-02.json") {
		t.Fatalf("missing snapshot evidence: %s", got[0].Notes)
	}
	fileRefactorSnapshots(context.Background(), cfg, stores, restoreTestLogger(), root, hs, now)
	if got := quality.List(beads.ListFilter{}); len(got) != 1 {
		t.Fatalf("repeat sweep created more beads: %+v", got)
	}
	if got := other.List(beads.ListFilter{}); len(got) != 0 {
		t.Fatalf("non-quality store received beads: %+v", got)
	}
}
