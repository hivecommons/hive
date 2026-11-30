package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// strayBrandToken is the name of a different project that the dashboard shell
// once displayed by mistake: "KubeStellar Hive Dashboard for KubeStellar/Console"
// sat in the <h1> until /api/config arrived, so it was what a phone showed
// while the dashboard loaded (#20612). Hive is a Hive Commons project.
const strayBrandToken = "kubestellar"

// strayBrandJSCopy matches stray branding in user-facing JS copy and links.
// Functional identifiers in JS (hive.kubestellar.io/* labels, legacy hosted
// hostnames, the kubestellar-prow bot login, legacy App slugs, the legacy repo
// URL rewrite) are deliberately not matched, and the product names are
// matched case-sensitively so real lowercase kubestellar/console repo
// references in comments stay legal.
var strayBrandJSCopy = regexp.MustCompile(`KubeStellar Hive|KubeStellar/Console|(?i:docs\.kubestellar\.io|kubestellar\.io/docs)`)

// TestDashboardShellHasNoStrayBranding fails if the PWA manifest, the HTML
// shell, or the CSS that renders before any script runs ever mentions
// KubeStellar again.
func TestDashboardShellHasNoStrayBranding(t *testing.T) {
	files := []string{
		filepath.Join("static", "manifest.webmanifest"),
		filepath.Join("static-src", "head.html"),
	}
	for _, pattern := range []string{
		filepath.Join("static-src", "html", "*.html"),
		filepath.Join("static-src", "glue", "*.html"),
		filepath.Join("static-src", "css", "*.css"),
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		if len(matches) == 0 {
			t.Fatalf("glob %s matched nothing; the guard would be vacuous", pattern)
		}
		files = append(files, matches...)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(strings.ToLower(line), strayBrandToken) {
				t.Errorf("%s:%d carries stray KubeStellar branding: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// TestGeneratedIndexLoadingStateHasNoStrayBranding checks the shipped
// document: everything in <head> (title, meta tags, apple-mobile-web-app-title,
// manifest link) and the <h1> placeholder shown before /api/config loads.
func TestGeneratedIndexLoadingStateHasNoStrayBranding(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("static", "index.html"))
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	doc := string(raw)
	headEnd := strings.Index(doc, "</head>")
	if headEnd < 0 {
		t.Fatal("index.html has no </head>")
	}
	if strings.Contains(strings.ToLower(doc[:headEnd]), strayBrandToken) {
		t.Error("index.html <head> carries stray KubeStellar branding")
	}
	h1Start := strings.Index(doc, "<h1>")
	if h1Start < 0 {
		t.Fatal("index.html has no <h1>")
	}
	h1End := strings.Index(doc[h1Start:], "</h1>")
	if h1End < 0 {
		t.Fatal("index.html <h1> is not closed")
	}
	h1 := doc[h1Start : h1Start+h1End]
	if strings.Contains(strings.ToLower(h1), strayBrandToken) {
		t.Errorf("index.html <h1> loading placeholder carries stray KubeStellar branding: %s", h1)
	}
	if !strings.Contains(h1, "Hive Dashboard") {
		t.Errorf("index.html <h1> = %s, want it to read Hive Dashboard", h1)
	}
	if !strings.Contains(h1, `<span id="project-name"></span>`) {
		t.Errorf("index.html <h1> project-name placeholder must start empty until /api/config fills it: %s", h1)
	}
}

// TestDashboardJSCopyHasNoStrayBranding keeps KubeStellar product names and
// kubestellar.io docs links out of the dashboard's JS-rendered copy.
func TestDashboardJSCopyHasNoStrayBranding(t *testing.T) {
	matches, err := filepath.Glob(filepath.Join("static-src", "js", "*.js"))
	if err != nil {
		t.Fatalf("glob js: %v", err)
	}
	if len(matches) == 0 {
		t.Fatal("no static-src/js files found; the guard would be vacuous")
	}
	for _, f := range matches {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if m := strayBrandJSCopy.FindString(line); m != "" {
				t.Errorf("%s:%d carries stray KubeStellar branding %q: %s", f, i+1, m, strings.TrimSpace(line))
			}
		}
	}
}
