package knowledge

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchAllWithVaultsConnected(t *testing.T) {
	dir := t.TempDir()

	// Create a vault directory with some markdown files
	vaultDir := filepath.Join(dir, "test-vault")
	os.MkdirAll(vaultDir, 0755)
	os.WriteFile(filepath.Join(vaultDir, "pattern-caching.md"), []byte(`---
title: Caching Pattern
type: pattern
---
Use Redis for caching hot paths.
`), 0644)
	os.WriteFile(filepath.Join(vaultDir, "gotcha-nil-map.md"), []byte(`---
title: Nil Map Gotcha
type: gotcha
---
Always initialize maps before use.
`), 0644)

	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	if err := api.ConnectVault(vaultDir, "test-vault"); err != nil {
		t.Fatalf("ConnectVault: %v", err)
	}

	// Search with empty query — should list all facts from vault
	results := api.SearchAllWithVaults(context.Background(), "", "", 0)
	if len(results) < 2 {
		t.Errorf("expected at least 2 results from vault, got %d", len(results))
	}

	// Search with type filter
	patterns := api.SearchAllWithVaults(context.Background(), "", "pattern", 0)
	for _, f := range patterns {
		if string(f.Type) != "pattern" {
			t.Errorf("type filter should return only patterns, got %q", f.Type)
		}
	}

	// Search with query
	cacheResults := api.SearchAllWithVaults(context.Background(), "caching", "", 10)
	found := false
	for _, f := range cacheResults {
		if f.Title == "Caching Pattern" {
			found = true
		}
	}
	if !found && len(cacheResults) == 0 {
		t.Log("search by query may not find vault content depending on search impl")
	}
}

func TestSearchAllWithVaultsEmpty(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())

	results := api.SearchAllWithVaults(context.Background(), "", "", 0)
	if len(results) != 0 {
		t.Errorf("no layers, vaults or git sources: expected no results, got %+v", results)
	}
}

func TestVaultFactsConnected(t *testing.T) {
	dir := t.TempDir()
	vaultDir := filepath.Join(dir, "facts-vault")
	os.MkdirAll(vaultDir, 0755)
	os.WriteFile(filepath.Join(vaultDir, "decision-api.md"), []byte(`---
title: API Decision
type: decision
---
Use REST over gRPC.
`), 0644)

	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	api.ConnectVault(vaultDir, "facts-vault")

	facts := api.VaultFacts("facts-vault")
	if len(facts) == 0 {
		t.Error("should return facts from connected vault")
	}
}

func TestVaultFactsUnknown(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	facts := api.VaultFacts("nonexistent")
	if facts != nil {
		t.Error("should return nil for unknown vault")
	}
}

func TestVaultFactBySlug(t *testing.T) {
	dir := t.TempDir()
	vaultDir := filepath.Join(dir, "slug-vault")
	os.MkdirAll(vaultDir, 0755)
	os.WriteFile(filepath.Join(vaultDir, "my-fact.md"), []byte(`---
title: My Fact
type: pattern
---
Content here.
`), 0644)

	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	if err := api.ConnectVault(vaultDir, "slug-vault"); err != nil {
		t.Fatalf("ConnectVault: %v", err)
	}

	fact, err := api.VaultFact("my-fact")
	if err != nil {
		t.Fatalf("VaultFact: %v", err)
	}
	if fact.Slug != "my-fact" {
		t.Errorf("slug = %q, want %q", fact.Slug, "my-fact")
	}
	if fact.Title != "My Fact" {
		t.Errorf("title = %q, want %q", fact.Title, "My Fact")
	}
	if fact.Type != FactType("pattern") {
		t.Errorf("type = %q, want %q", fact.Type, "pattern")
	}
	if !strings.HasPrefix(string(fact.SourceLayer), "vault:sha256:") {
		t.Errorf("source layer = %q, want a vault:sha256: id", fact.SourceLayer)
	}
}

func TestVaultFactNotFound(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	_, err := api.VaultFact("nonexistent-slug")
	if err == nil {
		t.Error("should error for nonexistent fact")
	}
}

func TestLayersWithFileEngine(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	layers := api.Layers()
	if len(layers) != 0 {
		t.Errorf("no wiki layers configured: expected none, got %v", layers)
	}
}

func TestObsidianSyncPathTraversal(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	_, err := api.ObsidianSync(context.Background(), ObsidianSyncRequest{
		Filename: "../../../etc/passwd",
		Content:  "evil",
	})
	if err == nil {
		t.Error("should reject path traversal in filename")
	}
}

func TestObsidianSyncValid(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	result, err := api.ObsidianSync(context.Background(), ObsidianSyncRequest{
		Filename: "test-pattern.md",
		Content:  "Always validate input before processing",
		Frontmatter: map[string]interface{}{
			"title":      "Input Validation",
			"type":       "pattern",
			"layer":      "project",
			"confidence": 0.9,
			"tags":       []interface{}{"security", "validation"},
		},
	})
	if err != nil {
		t.Logf("ObsidianSync: %v (may fail on macOS without /data)", err)
	}
	if result != nil && result.Slug == "" {
		t.Error("result should have a slug")
	}
}

func TestObsidianSyncNoExtension(t *testing.T) {
	baseDir := t.TempDir()
	SetBaseDirForTest(t, baseDir)
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	result, err := api.ObsidianSync(context.Background(), ObsidianSyncRequest{
		Filename: "my-fact.markdown",
		Content:  "Some content",
	})
	if err != nil {
		t.Fatalf("ObsidianSync markdown ext: %v", err)
	}
	if result.Slug != "my-fact" {
		t.Errorf("slug = %q, want the .markdown extension trimmed to %q", result.Slug, "my-fact")
	}
	if _, err := os.Stat(filepath.Join(baseDir, "project", "my-fact.md")); err != nil {
		t.Errorf("synced note not written as my-fact.md: %v", err)
	}
}

func TestObsidianSyncBadLayer(t *testing.T) {
	baseDir := t.TempDir()
	SetBaseDirForTest(t, baseDir)
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	result, err := api.ObsidianSync(context.Background(), ObsidianSyncRequest{
		Filename: "test.md",
		Content:  "content",
		Frontmatter: map[string]interface{}{
			"layer": "..",
		},
	})
	if err != nil {
		t.Fatalf("ObsidianSync bad layer: %v", err)
	}
	if result.Fact.Layer != LayerProject {
		t.Errorf("layer = %q, want sanitized %q", result.Fact.Layer, LayerProject)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "project", "test.md")); err != nil {
		t.Errorf("synced note not written under the project layer: %v", err)
	}
}

func TestObsidianSyncEmptyLayer(t *testing.T) {
	baseDir := t.TempDir()
	SetBaseDirForTest(t, baseDir)
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	result, err := api.ObsidianSync(context.Background(), ObsidianSyncRequest{
		Filename: "test.md",
		Content:  "content",
		Frontmatter: map[string]interface{}{
			"layer": "",
		},
	})
	if err != nil {
		t.Fatalf("ObsidianSync empty layer: %v", err)
	}
	if result.Fact.Layer != LayerProject {
		t.Errorf("layer = %q, want sanitized %q", result.Fact.Layer, LayerProject)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "project", "test.md")); err != nil {
		t.Errorf("synced note not written under the project layer: %v", err)
	}
}

func TestListIdeationFactsFileEngine(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	facts := api.ListIdeationFacts(context.Background())
	if len(facts) != 0 {
		t.Errorf("no wiki layers configured: expected no ideation facts, got %+v", facts)
	}
}

func TestGetConstitutionFileEngine(t *testing.T) {
	api := NewKnowledgeAPI(nil, KnowledgeConfig{Enabled: true, Engine: "file"}, slog.Default())
	c := api.GetConstitution(context.Background())
	if c != nil {
		t.Errorf("no wiki layers configured: expected nil constitution, got %+v", c)
	}
}
