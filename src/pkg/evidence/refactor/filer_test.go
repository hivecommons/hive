package refactor

import (
	"fmt"
	"os"
	"path/filepath"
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
	if !first.IsHiveFiled() {
		t.Fatalf("refactor bead is not stamped filed_by=hive: %+v", first.Metadata)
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

func TestFileRejectsInvalidSetup(t *testing.T) {
	dir := t.TempDir()
	store, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		store *beads.Store
		opts  FileOptions
		want  string
	}{
		{"nil store", nil, FileOptions{Enabled: true, StoreDir: dir}, "requires a store"},
		{"empty dir", store, FileOptions{Enabled: true}, "requires a store"},
		{"negative cap", store, FileOptions{Enabled: true, StoreDir: dir, WeeklyCap: -1}, "must not be negative"},
		{"missing dir", store, FileOptions{Enabled: true, StoreDir: filepath.Join(dir, "missing")}, "open refactor filing lock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := File(tc.store, tc.opts, []Candidate{filerCandidate("org/repo", "F", 1)})
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(got) != 0 {
				t.Fatalf("File = %v, %v; want error containing %q", got, err, tc.want)
			}
		})
	}
}

func TestFileSkipsIncompleteCandidatesAndDefaultsNow(t *testing.T) {
	dir := t.TempDir()
	store, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	noRepo := filerCandidate("", "F", 9)
	noFile := filerCandidate("org/repo", "F", 8)
	noFile.File = ""
	noEvidence := filerCandidate("org/repo", "F", 7)
	noEvidence.EvidenceIDs = nil
	fileLevel := filerCandidate("org/repo", "", 1)
	got, err := File(store, FileOptions{Enabled: true, StoreDir: dir}, []Candidate{noRepo, noFile, noEvidence, fileLevel})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.HasSuffix(got[0].Title, ": pkg/example.go") {
		t.Fatalf("want only the file-level candidate filed, got %+v", got)
	}
	f, ok := parseReference(got[0].ExternalRef)
	if !ok || f.FiledAt.IsZero() {
		t.Fatalf("zero Now must default to the current time: %+v, %v", f, ok)
	}
}

func TestFileRejectsCorruptReferences(t *testing.T) {
	dir := t.TempDir()
	store, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("unrelated", beads.TypeTask, beads.PriorityLow, "quality", "other:ref"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("corrupt", beads.TypeTask, beads.PriorityLow, "quality", referencePrefix+"!!"); err != nil {
		t.Fatal(err)
	}
	opts := FileOptions{Enabled: true, StoreDir: dir, Now: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	if _, err := File(store, opts, []Candidate{filerCandidate("org/repo", "F", 1)}); err == nil || !strings.Contains(err.Error(), "invalid refactor filing reference") {
		t.Fatalf("corrupt live reference: err = %v", err)
	}
}

func TestFileRejectsCorruptArchive(t *testing.T) {
	opts := FileOptions{Enabled: true, Now: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	for name, line := range map[string]string{
		"undecodable":       "not json\n",
		"invalid reference": `{"id":"a1","title":"t","external_ref":"` + referencePrefix + `!!"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			store, err := beads.NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "archive.jsonl"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			opts.StoreDir = dir
			if got, err := File(store, opts, []Candidate{filerCandidate("org/repo", "F", 1)}); err == nil || len(got) != 0 {
				t.Fatalf("corrupt archive: File = %v, %v; want error", got, err)
			}
		})
	}
}

func TestReferenceRoundTripAndRejectsGarbage(t *testing.T) {
	want := filing{Repo: "o/r", File: "a.go", Function: "F", EvidenceIDs: []string{"x"}, FiledAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Score: 3}
	got, ok := parseReference(reference(want))
	if !ok || got.Repo != want.Repo || got.Function != want.Function || !got.FiledAt.Equal(want.FiledAt) || got.Score != want.Score {
		t.Fatalf("round trip = %+v, %v", got, ok)
	}
	for _, s := range []string{"", "other:x", referencePrefix + "!!", referencePrefix + "bm90IGpzb24"} {
		if _, ok := parseReference(s); ok {
			t.Fatalf("parseReference(%q) accepted garbage", s)
		}
	}
}
