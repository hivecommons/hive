package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/scheduler"
)

func TestFileClassifierAdvisoryDedupesOpenBead(t *testing.T) {
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := scheduler.ClassifierAdvisory{
		Title: "Semantic prompt injection classifier block on org/repo#7", Detail: "score=0.95", Agent: "ioscan",
		Key: "k1", Action: "block", Rule: "semantic", Source: "org/repo#7", TextHash: "abc",
	}
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := fileClassifierAdvisory(store, a, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	all := store.List(beads.ListFilter{})
	if len(all) != 1 {
		t.Fatalf("want 1 bead for a repeated key, got %d", len(all))
	}
	b := all[0]
	if b.Meta(classifierOccurrencesMetaKey) != "3" || b.Meta(classifierLastSeenMetaKey) != "2026-12-04T10:02:00Z" ||
		b.Meta(classifierFirstSeenMetaKey) != "2026-12-04T10:00:00Z" {
		t.Fatalf("occurrence bookkeeping wrong: %+v", b.Metadata)
	}
	if b.ExternalRef != "org/repo#7" || b.Notes == "" || b.Meta(classifierDetailMetaKey) == "" {
		t.Fatalf("bead must carry ref, notes and detail: %+v", b)
	}

	other := a
	other.Key = "k2"
	if err := fileClassifierAdvisory(store, other, t0); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(b.ID, func(b *beads.Bead) { b.Status = beads.StatusClosed }); err != nil {
		t.Fatal(err)
	}
	if err := fileClassifierAdvisory(store, a, t0); err != nil {
		t.Fatal(err)
	}
	if n := len(store.List(beads.ListFilter{})); n != 3 {
		t.Fatalf("distinct key and recurrence after close must each open a bead, got %d beads", n)
	}
}
