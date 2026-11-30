package hub

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// strayBrandExemptFiles are hub pages whose subject is a different project
// that really is named KubeStellar: the KubeStellar Console adopter reference
// architecture describes that project and its organization by name.
var strayBrandExemptFiles = map[string]bool{
	"cncf-reference-architecture-console.html": true,
}

// strayBrandAllowed lists the legitimate, non-branding KubeStellar mentions in
// hub pages. Each match is removed from a line before the line is checked, so
// anything left over that still says kubestellar is stray branding (#20612).
var strayBrandAllowed = regexp.MustCompile(strings.Join([]string{
	`KubeStellar Console`,                 // the adopter project, by name
	`kubestellar/console`,                 // its real repository
	`console\.kubestellar\.io`,            // its real site
	`kubestellar\.io/en/acmm-leaderboard`, // the ACMM leaderboard, hosted on kubestellar.io
	`"kubestellar-hive"`,                  // the legacy GitHub App slug, in code comments
	`belongs to KubeStellar,`,             // Bluefin page: attributes a figure to that project, not to Bluefin
}, "|"))

// TestHubPagesHaveNoStrayBranding fails if a hub page (static/ or assets/)
// brands Hive or the hub as KubeStellar again. Hive is a Hive Commons project.
func TestHubPagesHaveNoStrayBranding(t *testing.T) {
	var files []string
	for _, pattern := range []string{
		filepath.Join("static", "*.html"),
		filepath.Join("static", "*.js"),
		filepath.Join("static", "*.css"),
		filepath.Join("static", "*.txt"),
		filepath.Join("static", "*.xml"),
		filepath.Join("assets", "*.html"),
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		files = append(files, matches...)
	}
	if len(files) == 0 {
		t.Fatal("no hub pages found; the guard would be vacuous")
	}
	for _, f := range files {
		if strayBrandExemptFiles[filepath.Base(f)] {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			rest := strayBrandAllowed.ReplaceAllString(line, "")
			if strings.Contains(strings.ToLower(rest), strayBrand) {
				t.Errorf("%s:%d carries stray KubeStellar branding: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
