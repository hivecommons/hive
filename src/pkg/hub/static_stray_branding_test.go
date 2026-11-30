package hub

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// strayBrandToken is the name of a different project that hub copy once
// carried by mistake (#20612). Declared here so this guard does not depend on
// another test file.
const strayBrandToken = "kubestellar"

// strayBrandTextExts are the hub asset types that carry user-visible text.
// Every file under static/ and assets/ with one of these extensions is
// scanned, including subdirectories such as static/infra and
// static/integrations.
var strayBrandTextExts = map[string]bool{
	".html": true, ".js": true, ".css": true, ".txt": true,
	".xml": true, ".yaml": true, ".svg": true,
}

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
	for _, root := range []string{"static", "assets"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strayBrandTextExts[strings.ToLower(filepath.Ext(path))] {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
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
			if strings.Contains(strings.ToLower(rest), strayBrandToken) {
				t.Errorf("%s:%d carries stray KubeStellar branding: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
