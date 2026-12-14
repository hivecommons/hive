package knowledge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// #23961: knowledge aging and retirement of entries in non-writable layers.

func agingStamp(age time.Duration) string {
	return time.Now().Add(-age).UTC().Format(time.RFC3339)
}

func agingVault(t *testing.T) (string, *FileStore) {
	t.Helper()
	dir := t.TempDir()
	writeLifecycleFact(t, dir, "fresh-deploy", "title: Fresh deploy flow\ntype: gotcha\nverified_at: "+agingStamp(10*dayDuration)+"\n", "Run the canary pipeline before promoting a release.")
	// synthesized says today; verified_at (the evidence time) says 400 days
	// ago, and it is the clock aging reads.
	writeLifecycleFact(t, dir, "aged-deploy", "title: Aged deploy flow\ntype: gotcha\nsource: bead:x\nsynthesized: "+agingStamp(0)+"\nverified_at: "+agingStamp(400*dayDuration)+"\n", "The legacy deploy script lives under scripts/old.")
	store, err := NewFileStore(dir, "vault", fileStoreTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	return dir, store
}

func agingPrime(t *testing.T, store *FileStore, cfg PrimerConfig) *PrimedKnowledge {
	t.Helper()
	cfg.MaxFacts = 10
	p := NewPrimer(nil, cfg, fileStoreTestLogger())
	p.AddFileStore("vault", store, LayerProject)
	return p.Prime(context.Background(), nil, []string{"deploy"})
}

func agingSlugs(facts []Fact) string {
	var out []string
	for _, f := range facts {
		out = append(out, f.Slug)
	}
	return strings.Join(out, ",")
}

func TestVerifiedAtIsTheFreshnessClock(t *testing.T) {
	IsolateRetirementsForTest(t)
	_, store := agingVault(t)
	f, err := store.ReadPage("aged-deploy")
	if err != nil {
		t.Fatal(err)
	}
	if age := time.Since(f.ProvenanceAt); age < 399*dayDuration || age > 401*dayDuration {
		t.Fatalf("ProvenanceAt = %v (age %v), want verified_at 400 days ago, not synthesized", f.ProvenanceAt, age)
	}
	if !strings.Contains(f.ConfidenceReason, "freshness >365d") {
		t.Errorf("confidence reason %q does not read the same clock", f.ConfidenceReason)
	}

	parsed := parseObsidianFileDetailed("---\ntitle: Hand written\nverified_at: 2026-03-04\n---\nBody.", "x")
	if want := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC); !parsed.sourceDate.Equal(want) {
		t.Errorf("date-only verified_at = %v, want %v", parsed.sourceDate, want)
	}
}

func TestPrimerDoesNotInjectAgedFactsAsFact(t *testing.T) {
	IsolateRetirementsForTest(t)
	_, store := agingVault(t)

	primed := agingPrime(t, store, PrimerConfig{})
	if got := agingSlugs(primed.Facts); got != "fresh-deploy" {
		t.Fatalf("primed facts = %q, want only fresh-deploy", got)
	}
	if got := agingSlugs(primed.Aged); got != "aged-deploy" {
		t.Fatalf("aged = %q, want aged-deploy", got)
	}
	out, _ := primed.Render()
	if !strings.Contains(out, "## Due for re-verification") || !strings.Contains(out, "`aged-deploy`: Aged deploy flow (last verified ") {
		t.Errorf("render does not list the aged entry for re-verification:\n%s", out)
	}
	if strings.Contains(out, "scripts/old") {
		t.Errorf("aged entry body injected as fact:\n%s", out)
	}
	if got := primed.RenderedSlugs(); strings.Join(got, ",") != "fresh-deploy" {
		t.Errorf("rendered slugs = %v, want the fresh fact only", got)
	}

	// Never silent deletion: the aged entry is still in the store and search.
	if got := agingSlugs(store.Search("deploy", 10)); !strings.Contains(got, "aged-deploy") {
		t.Errorf("aged entry left search: %q", got)
	}

	if got := agingSlugs(agingPrime(t, store, PrimerConfig{MaxAgeDays: -1}).Facts); !strings.Contains(got, "aged-deploy") {
		t.Errorf("max_age_days < 0 must turn aging off; facts = %q", got)
	}
	if got := agingSlugs(agingPrime(t, store, PrimerConfig{MaxAgeDays: 5}).Facts); got != "" {
		t.Errorf("max_age_days 5 primed %q, want nothing as fact", got)
	}
}

func TestPrimerRenderListsAgedWhenNoFreshFact(t *testing.T) {
	IsolateRetirementsForTest(t)
	pk := &PrimedKnowledge{Aged: []Fact{{Slug: "old", Title: "Old claim", Body: "secret body", ProvenanceAt: time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)}}}
	out, _ := pk.Render()
	if !strings.Contains(out, "- `old`: Old claim (last verified 2025-01-02)") || strings.Contains(out, "secret body") {
		t.Fatalf("render = %q", out)
	}
}

func TestUnknownFreshnessNeverAges(t *testing.T) {
	if IsAged(Fact{Slug: "remote"}, time.Hour, time.Now()) {
		t.Fatal("a fact with no provenance time must not age")
	}
}

// reservedVaultAPI connects the bead synthesizer's reserved vault holding one
// approved synthesized entry and a writable channel holding another.
func reservedVaultAPI(t *testing.T) (*KnowledgeAPI, string, string) {
	t.Helper()
	withKnowledgeBaseDir(t)
	IsolateRetirementsForTest(t)
	synth, vault := t.TempDir(), t.TempDir()
	writeLifecycleFact(t, synth, "stale-claim", "title: Stale deploy claim\ntype: gotcha\nsource: bead:x\nverified_at: "+agingStamp(dayDuration)+"\n", "The deploy docs are missing.")
	writeLifecycleFact(t, vault, "own-claim", "title: Own deploy claim\ntype: gotcha\n", "Own deploy fact.")
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, testLogger())
	if err := api.ConnectVault(synth, reservedVaultName); err != nil {
		t.Fatal(err)
	}
	if err := api.ConnectVault(vault, "vault"); err != nil {
		t.Fatal(err)
	}
	return api, synth, vault
}

func TestApplyEntryStateRetiresEntryInReservedVault(t *testing.T) {
	api, synth, _ := reservedVaultAPI(t)
	ctx := context.Background()
	before, err := os.ReadFile(filepath.Join(synth, "stale-claim.md"))
	if err != nil {
		t.Fatal(err)
	}

	change, err := api.ApplyEntryState(ctx, "", "stale-claim", StateDeprecated, "", "docs exist now", time.Now())
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if !change.Retired || change.Previous != StateApproved || change.Fact.EffectiveState() != StateDeprecated || !strings.Contains(change.Channel, reservedVaultName) {
		t.Fatalf("change = %+v", change)
	}
	after, _ := os.ReadFile(filepath.Join(synth, "stale-claim.md"))
	if string(after) != string(before) {
		t.Fatalf("retirement rewrote the synthesizer's file:\n%s", after)
	}

	all := api.SearchAllWithVaults(ctx, "deploy", "", 10)
	if strings.Contains(agingSlugs(FilterByLifecycle(all, nil)), "stale-claim") {
		t.Error("retired entry passes the default lifecycle filter")
	}
	if !strings.Contains(agingSlugs(FilterByLifecycle(all, []LifecycleState{StateDeprecated})), "stale-claim") {
		t.Error("retired entry is not readable with include_states=deprecated")
	}
	p := NewPrimer(nil, PrimerConfig{MaxFacts: 10}, testLogger())
	p.AddFileStore(reservedVaultName, api.AutoMemoryVault(), LayerProject)
	if got := agingSlugs(p.Prime(ctx, nil, []string{"deploy"}).Facts); strings.Contains(got, "stale-claim") {
		t.Errorf("retired entry still primed: %q", got)
	}

	// The decision survives a restart.
	retirements = newRetirementRegistry(map[string]string{})
	if err := LoadRetirements(); err != nil {
		t.Fatal(err)
	}
	if (Fact{Slug: "stale-claim"}).EffectiveState() != StateDeprecated {
		t.Fatal("retirement lost after reloading the store")
	}

	change, err = api.ApplyEntryState(ctx, "", "stale-claim", StateApproved, "", "re-verified", time.Now())
	if err != nil || !change.Retired || change.Fact.EffectiveState() != StateApproved {
		t.Fatalf("restore = %+v, %v", change, err)
	}
	if FreshAt(*change.Fact).Before(time.Now().Add(-time.Minute)) {
		t.Errorf("restore did not record a re-verification time: %v", FreshAt(*change.Fact))
	}
}

func TestApplyEntryStateRestoresSeededRetirement(t *testing.T) {
	api, _, _ := reservedVaultAPI(t)
	retirements = newRetirementRegistry(map[string]string{"stale-claim": "documented stale"})
	if (Fact{Slug: "stale-claim"}).EffectiveState() != StateDeprecated {
		t.Fatal("seeded id is not deprecated")
	}
	if _, err := api.ApplyEntryState(context.Background(), "", "stale-claim", StateApproved, "", "still true", time.Now()); err != nil {
		t.Fatal(err)
	}
	if (Fact{Slug: "stale-claim"}).EffectiveState() != StateApproved {
		t.Fatal("an owner restore must override the seed")
	}
}

func TestApplyEntryStateNotWritableNamesTheLayer(t *testing.T) {
	api, _, _ := reservedVaultAPI(t)
	ctx := context.Background()

	_, err := api.ApplyEntryState(ctx, "", "stale-claim", StateDraft, "", "", time.Now())
	var nw *EntryNotWritableError
	if !errors.As(err, &nw) || !errors.Is(err, ErrEntryNotWritable) {
		t.Fatalf("err = %v, want EntryNotWritableError", err)
	}
	if !strings.Contains(err.Error(), `"bead-synth-wiki"`) || !strings.Contains(err.Error(), "source_layer vault:sha256:") {
		t.Errorf("404 message does not name the owning layer: %v", err)
	}
	if (Fact{Slug: "stale-claim"}).EffectiveState() != StateApproved {
		t.Error("a refused change was recorded")
	}

	_, err = api.ApplyEntryState(ctx, "", "no-such-entry", StateDeprecated, "", "", time.Now())
	if !errors.Is(err, ErrEntryNotWritable) || !strings.Contains(err.Error(), "no knowledge layer holds") {
		t.Errorf("missing entry err = %v", err)
	}
}

func TestApplyEntryStateApprovalStampsVerifiedAt(t *testing.T) {
	api, _, vault := reservedVaultAPI(t)
	now := time.Now().UTC().Truncate(time.Second)
	change, err := api.ApplyEntryState(context.Background(), "", "own-claim", StateApproved, "", "", now)
	if err != nil || change.Retired {
		t.Fatalf("approve = %+v, %v", change, err)
	}
	content, _ := os.ReadFile(filepath.Join(vault, "own-claim.md"))
	if !strings.Contains(string(content), "verified_at: "+now.Format(time.RFC3339)) {
		t.Fatalf("approval did not stamp verified_at:\n%s", content)
	}
	if !change.Fact.ProvenanceAt.Equal(now) {
		t.Errorf("ProvenanceAt = %v, want %v", change.Fact.ProvenanceAt, now)
	}
}

func TestStaleCountCountsAgedAndRetiredApprovedEntries(t *testing.T) {
	dir, store := agingVault(t)
	writeLifecycleFact(t, dir, "retired-one", "title: Retired one\n", "Retired.")
	writeLifecycleFact(t, dir, "old-draft", "title: Old draft\nstate: draft\nverified_at: "+agingStamp(900*dayDuration)+"\n", "Draft.")
	store.Reindex()
	IsolateRetirementsForTest(t)
	retirements = newRetirementRegistry(map[string]string{"retired-one": "x"})

	if got := store.StaleCount(maxAgeFromDays(0), time.Now()); got != 2 {
		t.Fatalf("StaleCount = %d, want 2 (aged-deploy, retired-one)", got)
	}
	if got := store.StaleCount(maxAgeFromDays(-1), time.Now()); got != 1 {
		t.Fatalf("StaleCount with aging off = %d, want 1 (retired-one)", got)
	}
}

// TestRetiredSeedCoversDocumentedStock ties the shipped retirement list to
// the documented-stale page: every entry id that page names is retired on
// rollout, and the list is the 88-entry owner block from #23349.
func TestRetiredSeedCoversDocumentedStock(t *testing.T) {
	seed := parseRetiredSeed(retiredSeedTSV)
	if len(seed) != 88 {
		t.Fatalf("seed has %d ids, want the 88 from #23349", len(seed))
	}
	doc, err := os.ReadFile("../../docs/knowledge-deprecations.md")
	if err != nil {
		t.Fatal(err)
	}
	ids := regexp.MustCompile("(?m)^\\| `([a-z0-9-]+)`").FindAllStringSubmatch(string(doc), -1)
	if len(ids) == 0 {
		t.Fatal("no entry ids found in knowledge-deprecations.md")
	}
	for _, m := range ids {
		if _, ok := seed[m[1]]; !ok {
			t.Errorf("documented stale id %q is not in retired_seed.tsv", m[1])
		}
		if (Fact{Slug: m[1]}).EffectiveState() != StateDeprecated {
			t.Errorf("documented stale id %q is not retired", m[1])
		}
	}
}
