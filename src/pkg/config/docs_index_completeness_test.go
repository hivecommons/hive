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
