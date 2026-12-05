package main

import (
	"context"
	"log/slog"
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
)

func TestRefactorBeadsHookIsOffByDefaultAndFilesWhenOn(t *testing.T) {
	root := t.TempDir()
	prev := complexity.Snapshot{SchemaVersion: complexity.SchemaVersion, Repo: "o/a", Month: "2026-10", Threshold: 15,
		Hotspots: []complexity.Function{{File: "a.go", Name: "F", Cyclo: 20}}}
	cur := prev
	cur.Month = "2026-11"
	cur.Hotspots = []complexity.Function{{File: "a.go", Name: "F", Cyclo: 30}}
	for _, s := range []complexity.Snapshot{prev, cur} {
		if _, err := complexity.Write(root, s); err != nil {
			t.Fatal(err)
		}
	}
	st, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	hook := refactorBeadsHook(cfg, root, func() *beads.Store { return st }, nil, slog.Default())

	hook(context.Background(), cur)
	if n := len(st.List(beads.ListFilter{})); n != 0 {
		t.Fatalf("flag off filed %d beads, want 0", n)
	}

	cfg.Evidence.Complexity.RefactorBeads = true
	hook(context.Background(), cur)
	if n := len(st.List(beads.ListFilter{})); n != 1 {
		t.Fatalf("flag on filed %d beads, want 1", n)
	}

	// No quality lane store: nothing to file into, and no panic.
	refactorBeadsHook(cfg, root, func() *beads.Store { return nil }, nil, slog.Default())(context.Background(), cur)
}
