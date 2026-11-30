package taskworkflow

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreDefinitionsRoundTrip(t *testing.T) {
	s := OpenStore(t.TempDir())
	w := mustParse(t, regressionYAML)
	d := &Definition{Name: "regression", Enabled: true, Workflow: *w, SavedBy: "owner"}
	if err := s.SaveDefinition(d); err != nil {
		t.Fatal(err)
	}
	if d.Revision != 1 || d.Hash == "" || d.SchemaVersion != SchemaVersion {
		t.Fatalf("first save: %+v", d)
	}
	if err := s.SaveDefinition(d); err != nil || d.Revision != 2 {
		t.Fatalf("second save revision %d, %v", d.Revision, err)
	}
	got, err := s.Definition("regression")
	if err != nil || got.Revision != 2 || got.Workflow.Step("deploy") == nil {
		t.Fatalf("Definition = %+v, %v", got, err)
	}
	list, err := s.Definitions()
	if err != nil || len(list) != 1 {
		t.Fatalf("Definitions = %d, %v", len(list), err)
	}
	if err := s.DeleteDefinition("regression"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Definition("regression"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.DeleteDefinition("regression"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := s.Definition("../etc"); !errors.Is(err, ErrNotFound) {
		t.Fatal("path-like name must not resolve")
	}
}

func TestStoreRunsAndPrune(t *testing.T) {
	s := OpenStore(t.TempDir())
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < 5; i++ {
		now := base.Add(time.Duration(i) * time.Hour)
		r := &Run{ID: NewRunID(now), Workflow: "w", Status: RunSucceeded, CreatedAt: now, FinishedAt: timePtr(now)}
		if i == 4 {
			r.Status, r.FinishedAt = RunRunning, nil
		}
		if err := s.SaveRun(r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	runs, err := s.Runs("w")
	if err != nil || len(runs) != 5 || runs[0].ID != ids[4] {
		t.Fatalf("Runs newest first: %d %v", len(runs), err)
	}
	active, err := s.ActiveRuns()
	if err != nil || len(active) != 1 || active[0].ID != ids[4] {
		t.Fatalf("ActiveRuns = %d, %v", len(active), err)
	}
	// Keep the newest 2 finished runs; the active one never counts.
	removed, err := s.Prune("w", 2, 0, base.Add(10*time.Hour))
	if err != nil || removed != 2 {
		t.Fatalf("Prune keep: removed %d, %v", removed, err)
	}
	// Age-based: everything finished more than 2h before 10:00 goes.
	removed, err = s.Prune("w", 0, 2*time.Hour, base.Add(10*time.Hour))
	if err != nil || removed != 2 {
		t.Fatalf("Prune age: removed %d, %v", removed, err)
	}
	if _, err := s.Run("w", ids[4]); err != nil {
		t.Fatalf("active run pruned: %v", err)
	}
	if _, err := s.Run("w", "../x"); !errors.Is(err, ErrRunUnknown) {
		t.Fatal("bad run id must not resolve")
	}
}

func TestStoreAtomicWriteLeavesNoTemp(t *testing.T) {
	s := OpenStore(t.TempDir())
	r := &Run{ID: NewRunID(time.Now()), Workflow: "w", Status: RunRunning}
	if err := s.SaveRun(r); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Dir(), "runs", "w"))
	if len(entries) != 1 {
		t.Fatalf("want only the run file, got %d entries", len(entries))
	}
	if err := s.SaveRun(&Run{ID: "bad", Workflow: "w"}); !errors.Is(err, ErrBadRunID) {
		t.Fatalf("bad id saved: %v", err)
	}
}

func TestDataRoot(t *testing.T) {
	t.Setenv(EnvDataDir, "")
	if DataRoot("") != DefaultDataRoot || DataRoot("/x") != "/x" {
		t.Fatal("DataRoot defaults wrong")
	}
	t.Setenv(EnvDataDir, "/env")
	if DataRoot("/x") != "/env" {
		t.Fatal("env must win")
	}
}

func TestNewRunIDShape(t *testing.T) {
	id := NewRunID(time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC))
	if !ValidRunID(id) || id[:18] != "r-20261130-020000-" {
		t.Fatalf("id = %s", id)
	}
}
