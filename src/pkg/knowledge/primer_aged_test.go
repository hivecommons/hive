package knowledge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agedVault seeds a vault with a fresh fact, a fact whose verified_at: is
// past the default max age, and a fact with no provenance key whose file is
// past it, all matching the query "deploy".
func agedVault(t *testing.T) *FileStore {
	t.Helper()
	dir := t.TempDir()
	old := time.Now().Add(-400 * 24 * time.Hour).UTC()
	recent := time.Now().Add(-10 * 24 * time.Hour).UTC()
	writeLifecycleFact(t, dir, "fresh", "title: Fresh deploy flow\nverified_at: "+recent.Format(time.RFC3339)+"\n", "Fresh deploy fact.")
	writeLifecycleFact(t, dir, "stale-verified", "title: Stale deploy flow\nverified_at: "+old.Format(time.RFC3339)+"\n", "Stale deploy fact.")
	writeLifecycleFact(t, dir, "stale-file", "title: Old file deploy flow\n", "Old file deploy fact.")
	if err := os.Chtimes(filepath.Join(dir, "stale-file.md"), old, old); err != nil {
		t.Fatal(err)
	}
	store, err := NewFileStore(dir, "vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// A fact whose provenance is older than the max age is not injected into a
// kick, the count is reported in the render marker, and it stays searchable
// (#23961).
func TestPrimer_WithholdsAgedFactsFromKick(t *testing.T) {
	store := agedVault(t)

	p := NewPrimer(nil, PrimerConfig{MaxFacts: 50}, fileStoreTestLogger())
	p.AddFileStore("vault", store, LayerProject)
	primed := p.Prime(context.Background(), nil, []string{"deploy"})
	got := slugStates(primed.Facts)
	if _, ok := got["fresh"]; !ok {
		t.Fatalf("fresh fact missing from primer: %v", got)
	}
	for _, slug := range []string{"stale-verified", "stale-file"} {
		if _, ok := got[slug]; ok {
			t.Errorf("aged fact %s was injected into the kick", slug)
		}
	}
	if primed.Aged != 2 {
		t.Fatalf("Aged = %d, want 2", primed.Aged)
	}
	if prompt := primed.FormatForPrompt(); !strings.Contains(prompt, "2 aged entries withheld pending re-verification") {
		t.Errorf("render marker does not report aged entries:\n%s", prompt)
	}

	searched := slugStates(store.Search("deploy", 50))
	for _, slug := range []string{"fresh", "stale-verified", "stale-file"} {
		if _, ok := searched[slug]; !ok {
			t.Errorf("%s must stay searchable, got %v", slug, searched)
		}
	}
}

// A negative max age turns the gate off; a larger one admits older facts.
func TestPrimer_MaxAgeDaysConfigurable(t *testing.T) {
	store := agedVault(t)

	off := NewPrimer(nil, PrimerConfig{MaxFacts: 50, MaxAgeDays: -1}, fileStoreTestLogger())
	off.AddFileStore("vault", store, LayerProject)
	if primed := off.Prime(context.Background(), nil, []string{"deploy"}); len(primed.Facts) != 3 || primed.Aged != 0 {
		t.Fatalf("gate off: facts=%s aged=%d, want all 3 and 0", slugsOf(primed.Facts), primed.Aged)
	}

	wide := NewPrimer(nil, PrimerConfig{MaxFacts: 50, MaxAgeDays: 500}, fileStoreTestLogger())
	wide.AddFileStore("vault", store, LayerProject)
	if primed := wide.Prime(context.Background(), nil, []string{"deploy"}); len(primed.Facts) != 3 {
		t.Fatalf("max_age_days 500: facts=%s, want all 3", slugsOf(primed.Facts))
	}

	narrow := NewPrimer(nil, PrimerConfig{MaxFacts: 50, MaxAgeDays: 5}, fileStoreTestLogger())
	narrow.AddFileStore("vault", store, LayerProject)
	if primed := narrow.Prime(context.Background(), nil, []string{"deploy"}); len(primed.Facts) != 0 || primed.Aged != 3 {
		t.Fatalf("max_age_days 5: facts=%s aged=%d, want none and 3", slugsOf(primed.Facts), primed.Aged)
	}
}

func TestPrimerTruncLine_ReportsAgedAlongsideOtherOmissions(t *testing.T) {
	got := primerTruncLine(PrimerOmitted{Facts: 1, Bytes: 10, Collapsed: 2, Aged: 3})
	want := "1 facts / 10 bytes omitted (size cap); 2 near-duplicates collapsed; 3 aged entries withheld pending re-verification."
	if !strings.Contains(got, want) {
		t.Fatalf("marker = %q, want it to contain %q", got, want)
	}
}
