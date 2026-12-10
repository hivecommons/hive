package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRepoDocsIndexListsEveryPage keeps docs/README.md, the index a newcomer
// reads when browsing the repository's docs/ directory, complete: every
// top-level docs/*.md page must be linked from it. RFC #19788's page went
// unlisted without this guard. The repo-root docs/ directory is outside the
// pull_request path filter for these tests, so a docs/-only PR does not run it;
// the scheduled run on the default branch does, and so does any src/ PR.
func TestRepoDocsIndexListsEveryPage(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "docs")
	index, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == "README.md" || !strings.HasSuffix(name, ".md") {
			continue
		}
		if !strings.Contains(string(index), "]("+name+")") && !strings.Contains(string(index), "](./"+name+")") {
			t.Errorf("docs/README.md does not link docs/%s; add it to the section it belongs in", name)
		}
	}
}

// TestDocumentationMapListsEveryPage keeps src/docs/documentation-map.md, the
// full catalogue the introduction and docs/README.md send readers to, complete:
// every top-level src/docs/*.md page must be linked from it, by relative path
// or by its absolute .../src/docs/<page> URL. Eighteen pages, among them
// register-self-hosted-hive.md and monitoring.md, went unlisted without this
// guard (#22768). The introduction (README.md) and "This page moved to" stubs
// are exempt.
func TestDocumentationMapListsEveryPage(t *testing.T) {
	dir := filepath.Join("..", "..", "docs")
	mapBytes, err := os.ReadFile(filepath.Join(dir, "documentation-map.md"))
	if err != nil {
		t.Fatal(err)
	}
	catalogue := string(mapBytes)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == "README.md" || name == "documentation-map.md" || !strings.HasSuffix(name, ".md") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "This page moved to [") {
			continue
		}
		if strings.Contains(catalogue, "]("+name) || strings.Contains(catalogue, "](./"+name) || strings.Contains(catalogue, "/src/docs/"+name) {
			continue
		}
		t.Errorf("src/docs/documentation-map.md does not link src/docs/%s; add it to the section it belongs in", name)
	}
}
