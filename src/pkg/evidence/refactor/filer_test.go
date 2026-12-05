package refactor

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

func filerCandidate(repo, function string, score int64) Candidate {
	return Candidate{Repo: repo, File: "pkg/example.go", Function: function, PreviousComplexity: 10, Complexity: 15, Regression: 5, Churn: 2, Score: score, EvidenceIDs: []string{"complexity/2026-10.json", "complexity/2026-11.json"}}
}

func TestFileDefaultOff(t *testing.T) {
	got, err := File(nil, FileOptions{}, []Candidate{filerCandidate("org/repo", "F", 1)})
	if err != nil || len(got) != 0 {
		t.Fatalf("disabled File = %v, %v; want no beads or error", got, err)
	}
}

func TestFileDedupeCapAndEvidencePersist(t *testing.T) {
	dir := t.TempDir()
	store, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	opts := FileOptions{Enabled: true, StoreDir: dir, Now: now}
	candidates := []Candidate{
		filerCandidate("org/repo", "low", 1),
		filerCandidate("org/repo", "high", 10),
		filerCandidate("org/repo", "middle", 5),
		filerCandidate("org/repo", "fourth", 2),
		filerCandidate("other/repo", "other", 1),
	}
	got, err := File(store, opts, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("filed %d beads, want 3 for first repo and 1 for second", len(got))
	}
	if !strings.Contains(got[0].Title, ":high") || !strings.Contains(got[1].Title, ":middle") || !strings.Contains(got[2].Title, ":fourth") {
		t.Fatalf("unexpected priority order: %q, %q, %q", got[0].Title, got[1].Title, got[2].Title)
	}
	first := got[0]
	if first.Actor != "quality" || first.Type != beads.TypeTask || !strings.Contains(first.Notes, "preserve observable behavior") || !strings.Contains(first.Notes, "complexity/2026-11.json") {
		t.Fatalf("missing quality lane or evidence contract: %+v", first)
	}
	f, ok := parseReference(first.ExternalRef)
	if !ok || f.Repo != "org/repo" || f.Function != "high" || len(f.EvidenceIDs) != 2 {
		t.Fatalf("invalid durable evidence reference: %+v, %v", f, ok)
	}

	// A new store instance must still see both open dedupe and the weekly cap.
	store, err = beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err = File(store, opts, candidates)
	if err != nil || len(got) != 0 {
		t.Fatalf("repeat File = %v, %v", got, err)
	}
	// Closing a bead must not refile the same evidence, even after the cap resets.
	if err := store.Close(first.ID); err != nil {
		t.Fatal(err)
	}
	opts.Now = now.AddDate(0, 0, 7)
	got, err = File(store, opts, []Candidate{filerCandidate("org/repo", "high", 10)})
	if err != nil || len(got) != 0 {
		t.Fatalf("closed bead must deduplicate evidence: %v, %v", got, err)
	}
	if err := store.Archive(first.ID); err != nil {
		t.Fatal(err)
	}
	got, err = File(store, opts, []Candidate{filerCandidate("org/repo", "high", 10)})
	if err != nil || len(got) != 0 {
		t.Fatalf("archived bead must deduplicate evidence: %v, %v", got, err)
	}
	newEvidence := filerCandidate("org/repo", "high", 10)
	newEvidence.EvidenceIDs = []string{"complexity/2026-11.json", "complexity/2026-12.json"}
	got, err = File(store, opts, []Candidate{newEvidence, filerCandidate("org/repo", "middle", 5)})
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Title, ":high") {
		t.Fatalf("new evidence should refile closed location, not open location: %v, %v", got, err)
	}
}

func TestFileConcurrentStoresRespectDedupeAndCap(t *testing.T) {
	dir := t.TempDir()
	const workers = 6
	stores := make([]*beads.Store, workers)
	for i := range stores {
		var err error
		stores[i], err = beads.NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
	}
	opts := FileOptions{Enabled: true, StoreDir: dir, WeeklyCap: 2, Now: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range stores {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := File(stores[i], opts, []Candidate{filerCandidate("org/repo", "shared", 10), filerCandidate("org/repo", fmt.Sprintf("f%d", i), 1)})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	store, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := store.List(beads.ListFilter{})
	if len(got) != 2 {
		t.Fatalf("concurrent filing created %d beads, want 2", len(got))
	}
	shared := 0
	for _, b := range got {
		if strings.Contains(b.Title, ":shared") {
			shared++
		}
	}
	if shared != 1 {
		t.Fatalf("created %d shared-location beads, want 1", shared)
	}
}
