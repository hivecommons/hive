package knowledge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agingTestVault seeds a vault with one approved fact per aging situation,
// all matching the query "deploy", plus a registry page whose retires list
// names one of them (#23961).
func agingTestVault(t *testing.T) (string, *FileStore) {
	t.Helper()
	dir := t.TempDir()
	now := time.Now().UTC()
	stale := now.AddDate(0, 0, -200).Format(time.RFC3339)
	fresh := now.AddDate(0, 0, -10).Format(time.RFC3339)
	writeLifecycleFact(t, dir, "deploy-verified-old", "title: Verified deploy flow long ago\ntype: gotcha\nverified_at: "+stale+"\n", "Deploy fact verified long ago.")
	writeLifecycleFact(t, dir, "deploy-verified-recent", "title: Verified deploy flow recently\ntype: gotcha\nverified_at: "+fresh+"\n", "Deploy fact verified recently.")
	writeLifecycleFact(t, dir, "deploy-legacy", "title: Legacy deploy flow\ntype: gotcha\nverified_at: "+fresh+"\n", "Deploy fact named by the retirement registry.")
	writeLifecycleFact(t, dir, "registry", "title: Retirement registry\ntype: reference\nretires: [deploy-legacy]\n", "Registry page that does not match the deploy query.")
	store, err := NewFileStore(dir, "aging-vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	return dir, store
}

func agingTestPrimer(t *testing.T) *Primer {
	t.Helper()
	_, store := agingTestVault(t)
	p := NewPrimer(nil, PrimerConfig{MaxFacts: 25}, fileStoreTestLogger())
	p.AddFileStore("aging-vault", store, LayerProject)
	return p
}

func TestFactFreshnessTimePrecedence(t *testing.T) {
	verified := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	source := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	updated := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	if got := (Fact{VerifiedAt: verified, Updated: updated}).FreshnessTime(); !got.Equal(verified) {
		t.Fatalf("verified_at should win, got %v", got)
	}
	if got := (Fact{Sources: []Source{{Date: source}}, Updated: updated}).FreshnessTime(); !got.Equal(source) {
		t.Fatalf("source date should beat updated, got %v", got)
	}
	if got := (Fact{Updated: updated}).FreshnessTime(); !got.Equal(updated) {
		t.Fatalf("updated should be the fallback, got %v", got)
	}
	if got := (Fact{}).FreshnessTime(); !got.IsZero() {
		t.Fatalf("no provenance should stay zero, got %v", got)
	}
}

func TestPrimerEffectiveMaxAgeDays(t *testing.T) {
	if got := (PrimerConfig{}).EffectiveMaxAgeDays(); got != DefaultPrimerMaxAgeDays {
		t.Fatalf("default max age days = %d, want %d", got, DefaultPrimerMaxAgeDays)
	}
	if got := (PrimerConfig{MaxAgeDays: 30}).EffectiveMaxAgeDays(); got != 30 {
		t.Fatalf("configured max age days = %d, want 30", got)
	}
	t.Setenv(primerMaxAgeDaysEnv, "42")
	if got := (PrimerConfig{MaxAgeDays: 30}).EffectiveMaxAgeDays(); got != 42 {
		t.Fatalf("env override max age days = %d, want 42", got)
	}
	t.Setenv(primerMaxAgeDaysEnv, "-3")
	if got := (PrimerConfig{MaxAgeDays: 30}).EffectiveMaxAgeDays(); got != 30 {
		t.Fatalf("negative env override should be ignored, got %d, want 30", got)
	}
	t.Setenv(primerMaxAgeDaysEnv, "not-a-number")
	if got := (PrimerConfig{}).EffectiveMaxAgeDays(); got != DefaultPrimerMaxAgeDays {
		t.Fatalf("unparsable env override should fall back, got %d, want %d", got, DefaultPrimerMaxAgeDays)
	}
}

func TestAgingGateBoundaryAtThreshold(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	const days = 180
	gate := &agingGate{cutoff: now.AddDate(0, 0, -days)}

	// An entry verified exactly at the cut-off is not stale: the gate marks
	// entries strictly older than the threshold.
	at := gate.markOne(Fact{Slug: "at", VerifiedAt: now.AddDate(0, 0, -days)})
	if at.Stale {
		t.Fatal("entry exactly at the threshold must not be stale")
	}
	if gate.stale != 0 {
		t.Fatalf("stale count = %d, want 0", gate.stale)
	}

	// One second older crosses the line.
	before := gate.markOne(Fact{Slug: "before", VerifiedAt: now.AddDate(0, 0, -days).Add(-time.Second)})
	if !before.Stale {
		t.Fatal("entry one second past the threshold must be stale")
	}
	if gate.stale != 1 {
		t.Fatalf("stale count = %d, want 1", gate.stale)
	}

	// Unknown provenance is never aged.
	unknown := gate.markOne(Fact{Slug: "unknown"})
	if unknown.Stale {
		t.Fatal("entry without provenance must not be stale")
	}
}

func TestPrimerAgingGateMarksDemotesAndCounts(t *testing.T) {
	p := agingTestPrimer(t)
	primed := p.PrimeForKick(context.Background(), nil, KickContext{}, []string{"deploy"})

	if primed.Stale != 1 {
		t.Fatalf("stale count = %d, want 1 (the 200-day-old entry)", primed.Stale)
	}
	if len(primed.Facts) < 2 {
		t.Fatalf("expected the fresh and the stale deploy fact, got %d facts", len(primed.Facts))
	}
	var staleFacts, freshFacts []Fact
	for _, f := range primed.Facts {
		if f.Stale {
			staleFacts = append(staleFacts, f)
		} else {
			freshFacts = append(freshFacts, f)
		}
	}
	if len(staleFacts) != 1 || staleFacts[0].Slug != "deploy-verified-old" {
		t.Fatalf("stale facts = %+v, want deploy-verified-old only", slugsOf(staleFacts))
	}
	if len(freshFacts) == 0 {
		t.Fatal("the recent deploy fact must stay fresh")
	}
	// Demotion: every fresh fact ranks ahead of every stale one, so the
	// max_facts budget is spent on fresh knowledge first.
	lastFresh := -1
	firstStale := len(primed.Facts)
	for i, f := range primed.Facts {
		if !f.Stale {
			lastFresh = i
		}
	}
	for i, f := range primed.Facts {
		if f.Stale && i < firstStale {
			firstStale = i
		}
	}
	if lastFresh > firstStale {
		t.Fatalf("stale fact at %d ranks ahead of a fresh fact at %d", firstStale, lastFresh)
	}

	out, omitted := primed.Render()
	if !strings.Contains(out, "(stale, last verified ") {
		t.Fatalf("render must mark the stale entry with its date, got:\n%s", out)
	}
	if !strings.Contains(out, "Verified deploy flow long ago") {
		// The stale entry is still carried, only marked.
		t.Fatal("the stale entry must still be carried in the kick")
	}
	if omitted.Stale != 1 {
		t.Fatalf("render omitted.Stale = %d, want 1", omitted.Stale)
	}
	if !strings.Contains(out, "stale entries ranked last") {
		t.Fatalf("render must say stale entries were ranked last, got:\n%s", out)
	}
}

func TestPrimerAgingGateTakesDefaultThreshold(t *testing.T) {
	// MaxAgeDays zero takes the 180-day default, so a 200-day-old entry is
	// stale with no explicit configuration.
	p := agingTestPrimer(t)
	primed := p.PrimeForKick(context.Background(), nil, KickContext{}, []string{"deploy"})
	if primed.Stale != 1 {
		t.Fatalf("default threshold must age the 200-day-old entry, stale = %d", primed.Stale)
	}
}

func TestPrimerRetiresRegistryWithholdsListedIds(t *testing.T) {
	_, store := agingTestVault(t)
	p := NewPrimer(nil, PrimerConfig{MaxFacts: 25}, fileStoreTestLogger())
	p.AddFileStore("aging-vault", store, LayerProject)

	primed := p.PrimeForKick(context.Background(), nil, KickContext{}, []string{"deploy"})
	for _, f := range primed.Facts {
		if f.Slug == "deploy-legacy" {
			t.Fatal("the registry page retires deploy-legacy; it must not reach the kick")
		}
	}
	if primed.Retired != 1 {
		t.Fatalf("retired count = %d, want 1", primed.Retired)
	}
	out, omitted := primed.Render()
	if !strings.Contains(out, "retired entries withheld") {
		t.Fatalf("render must report the withheld entry, got:\n%s", out)
	}
	if omitted.Retired != 1 {
		t.Fatalf("omitted.Retired = %d, want 1", omitted.Retired)
	}

	// Aging never silently deletes: the retired entry stays in the store,
	// searchable, for re-verification.
	hits := store.Search("deploy", 10)
	found := false
	for _, f := range hits {
		if f.Slug == "deploy-legacy" {
			found = true
		}
	}
	if !found {
		t.Fatal("the retired entry must stay searchable in its store")
	}
}

func TestFileStoreParsesVerifiedAtAndRetires(t *testing.T) {
	when := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	writeLifecycleFact(t, dir, "provenance", "title: Provenance fact\ntype: gotcha\nverified_at: "+when.Format(time.RFC3339)+"\n", "Body.")
	writeLifecycleFact(t, dir, "registry", "title: Registry page\ntype: reference\nretires: [one, two]\n", "Body.")
	store, err := NewFileStore(dir, "parse-vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	f, err := store.ReadPage("provenance")
	if err != nil {
		t.Fatal(err)
	}
	if !f.VerifiedAt.Equal(when) {
		t.Fatalf("VerifiedAt = %v, want %v", f.VerifiedAt, when)
	}
	if got := f.FreshnessTime(); !got.Equal(when) {
		t.Fatalf("FreshnessTime = %v, want %v", got, when)
	}
	retired := store.RetiredSlugs()
	if !retired["one"] || !retired["two"] || len(retired) != 2 {
		t.Fatalf("RetiredSlugs = %v, want one and two", retired)
	}
}

func TestFileStoreAgedCount(t *testing.T) {
	now := time.Now().UTC()
	dir := t.TempDir()
	writeLifecycleFact(t, dir, "old", "title: Old fact\ntype: gotcha\nverified_at: "+now.AddDate(0, 0, -400).Format(time.RFC3339)+"\n", "Body.")
	writeLifecycleFact(t, dir, "newer", "title: Newer fact\ntype: gotcha\nverified_at: "+now.AddDate(0, 0, -5).Format(time.RFC3339)+"\n", "Body.")
	store, err := NewFileStore(dir, "aged-vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	if got := store.AgedCount(now.AddDate(0, 0, -180)); got != 1 {
		t.Fatalf("AgedCount = %d, want 1 (only the 400-day-old entry)", got)
	}
}

func TestWriteFactsRecordsVerifiedAt(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileStore(dir, "write-vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if err := store.WriteFacts([]ExtractedFact{{
		Title:      "Written with provenance",
		Body:       "Body.",
		Type:       FactGotcha,
		Confidence: 0.8,
		SourceDate: when,
	}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "written-with-provenance.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "verified_at: "+when.Format(time.RFC3339)) {
		t.Fatalf("written file must carry verified_at, got:\n%s", raw)
	}
	store.Reindex()
	f, err := store.ReadPage("written-with-provenance")
	if err != nil {
		t.Fatal(err)
	}
	if !f.VerifiedAt.Equal(when) {
		t.Fatalf("VerifiedAt roundtrip = %v, want %v", f.VerifiedAt, when)
	}
}

func TestBeadSynthesizerWritesVerifiedAt(t *testing.T) {
	tmpDir := t.TempDir()
	synth := &BeadSynthesizer{
		knowledgeAPI: NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true}, synthTestLogger()),
		config:       BeadSynthesizerConfig{TargetLayer: "project"},
		logger:       synthTestLogger(),
		vaultBaseDir: tmpDir,
	}
	when := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	if err := synth.writeFactToVault(ExtractedFact{
		Title:      "synth provenance test",
		Body:       "fact body",
		Type:       FactGotcha,
		Confidence: 0.7,
		SourcePR:   "bead:scanner/aging",
		SourceDate: when,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(tmpDir, slugify("synth provenance test")+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "verified_at: "+when.Format(time.RFC3339)) {
		t.Fatalf("synthesized file must carry verified_at from the source date, got:\n%s", raw)
	}
}

func TestSetEntryStateNotWritableErrorNamesOwningLayer(t *testing.T) {
	dir := t.TempDir()
	writeLifecycleFact(t, dir, "synth", "title: Synthesized fact\ntype: gotcha\n", "From a bead.")
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, testLogger())
	if err := api.ConnectVault(dir, reservedVaultName); err != nil {
		t.Fatal(err)
	}
	_, err := api.SetEntryState("synth", StateDeprecated, "")
	if !errors.Is(err, ErrEntryNotWritable) {
		t.Fatalf("err = %v, want ErrEntryNotWritable", err)
	}
	// The 404 class must be actionable (#23349): the error names the entry,
	// the read-only source layer that holds it, and the retirement path.
	msg := err.Error()
	if !strings.Contains(msg, "synth") {
		t.Fatalf("error must name the entry id, got %q", msg)
	}
	if !strings.Contains(msg, "vault:sha256:") {
		t.Fatalf("error must name the owning source layer, got %q", msg)
	}
	if !strings.Contains(msg, "retires:") {
		t.Fatalf("error must point at the retirement path, got %q", msg)
	}
}

func TestStatsReportsAgedCountForVaults(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	writeLifecycleFact(t, dir, "ancient", "title: Ancient fact\ntype: gotcha\nverified_at: "+now.AddDate(0, 0, -400).Format(time.RFC3339)+"\n", "Body.")
	writeLifecycleFact(t, dir, "recent", "title: Recent fact\ntype: gotcha\nverified_at: "+now.AddDate(0, 0, -2).Format(time.RFC3339)+"\n", "Body.")
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true}, testLogger())
	if err := api.ConnectVault(dir, "aged-vault"); err != nil {
		t.Fatal(err)
	}
	stats := api.Stats(context.Background())
	layers, ok := stats["layers"].([]map[string]interface{})
	if !ok {
		t.Fatalf("stats layers = %T, want []map[string]interface{}", stats["layers"])
	}
	for _, l := range layers {
		if l["type"] == "aged-vault" {
			if got := l["aged"]; got != 1 {
				t.Fatalf("aged-vault aged count = %v, want 1", got)
			}
			return
		}
	}
	t.Fatalf("aged-vault missing from stats layers: %+v", layers)
}
