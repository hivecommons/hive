package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/planning"
)

// hivecommons/hive#25156: the eval cycle ingests an architect plan file for a
// pending epic with no `bd decompose` call, in whichever store holds the epic.
func TestIngestArchitectPlans_MaterializesPlanFileWithoutCLI(t *testing.T) {
	architect := newPlanTestStore(t)
	other := newPlanTestStore(t)
	stores := map[string]*beads.Store{planning.ArchitectAgentName: architect, "scanner": other}

	epic, err := planning.EpicFromIssue(architect, github.Issue{Repo: "hivecommons/hive", Number: 25162, Title: "plan-only issue"}, "")
	if err != nil {
		t.Fatal(err)
	}
	path := planning.PlanFilePath(architect, epic.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o770); err != nil {
		t.Fatal(err)
	}
	plan := "1. [T1] first [agent_suitable]\n2. [T2] second (depends: T1) [agent_suitable]\n3. [T3] third (depends: T2) [human_required]\n"
	if err := os.WriteFile(path, []byte(plan), 0o640); err != nil {
		t.Fatal(err)
	}
	// The architect finished writing a while ago (past the settle window).
	settled := time.Now().Add(-2 * planning.PlanFileSettleAfter)
	if err := os.Chtimes(path, settled, settled); err != nil {
		t.Fatal(err)
	}

	ingestArchitectPlans(stores, nil, restoreTestLogger())
	if n := planChildCount(architect, epic.ID); n != 3 {
		t.Fatalf("children = %d, want 3", n)
	}
	if _, err := os.Stat(path + ".ingested"); err != nil {
		t.Fatalf("plan file not moved aside after ingest: %v", err)
	}
	got, err := architect.Get(epic.ID)
	if err != nil {
		t.Fatal(err)
	}
	if planning.DecomposePending(got) {
		t.Fatal("decompose_pending not cleared by the daemon ingest")
	}
	if n := len(other.List(beads.ListFilter{})); n != 0 {
		t.Fatalf("other store gained %d beads", n)
	}

	// A second cycle is a no-op.
	ingestArchitectPlans(stores, nil, restoreTestLogger())
	if n := planChildCount(architect, epic.ID); n != 3 {
		t.Fatalf("children after second cycle = %d, want 3", n)
	}
}

func planChildCount(store *beads.Store, epicID string) int {
	n := 0
	for _, b := range store.List(beads.ListFilter{}) {
		if b.Meta(planning.MetaParentEpic) == epicID {
			n++
		}
	}
	return n
}
