package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// legacyBrandCopy matches the stray product name (#20612) in the legacy
// top-level dashboard/ Node prototype and the Justfile header. Functional
// identifiers (kubestellar/console, kubestellar.io hosts, the kubestellar-prow
// bot) are lowercase or hostnames and are deliberately not matched.
var legacyBrandCopy = regexp.MustCompile(`KubeStellar Hive|KubeStellar/Console`)

// TestLegacyPrototypeHasNoStrayBranding fails if the legacy dashboard/ files
// that carry user-visible copy, or the first line of the Justfile, say
// "KubeStellar Hive" again.
func TestLegacyPrototypeHasNoStrayBranding(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..")
	files := []string{
		filepath.Join(repoRoot, "dashboard", "index.html"),
		filepath.Join(repoRoot, "dashboard", "openapi.json"),
		filepath.Join(repoRoot, "dashboard", "server.js"),
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if legacyBrandCopy.MatchString(line) {
				t.Errorf("%s:%d carries stray KubeStellar branding: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}

	just, err := os.ReadFile(filepath.Join(repoRoot, "Justfile"))
	if err != nil {
		t.Fatalf("read Justfile: %v", err)
	}
	first, _, _ := strings.Cut(string(just), "\n")
	if !strings.HasPrefix(first, "# Justfile") || legacyBrandCopy.MatchString(first) {
		t.Errorf("Justfile header should say Hive, not KubeStellar Hive: %q", first)
	}
}
