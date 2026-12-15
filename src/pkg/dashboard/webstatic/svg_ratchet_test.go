package webstatic

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// svgRatchetBaseline is the count of hand-written `<svg` builders in
// static-src/js outside charts.js, measured on 2026-12-11 when js/charts.js
// (RFC #22969 S-12) landed. It is a ratchet, not a target: the count may go
// DOWN freely — lower the constant in the same PR that migrates another
// chart family behind hiveChart — but it must not go UP. New chart markup
// belongs in charts.js, styled by the .hc-* classes and --chart-* tokens.
const svgRatchetBaseline = 59

var svgTagRE = regexp.MustCompile(`<svg\b`)

// chartSourceDir is the directory the ratchet walks, relative to this
// package: the dashboard script sources concatenated into static/index.html.
const chartSourceDir = "../static-src/js"

// TestSVGRatchet fails when a hand-written SVG chart builder is added
// outside js/charts.js. js/charts.js (hiveChart) is the sanctioned builder
// for chart markup; everything else in static-src/js must not grow new
// `<svg` strings.
func TestSVGRatchet(t *testing.T) {
	entries, err := os.ReadDir(chartSourceDir)
	if err != nil {
		t.Fatalf("reading %s: %v", chartSourceDir, err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatalf("no script sources found in %s", chartSourceDir)
	}
	total := 0
	var perFile []string
	for _, name := range files {
		if name == "charts.js" {
			continue
		}
		data, err := fs.ReadFile(os.DirFS(chartSourceDir), name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		n := len(svgTagRE.FindAllIndex(data, -1))
		if n > 0 {
			perFile = append(perFile, filepath.Join("js", name)+"="+strconv.Itoa(n))
		}
		total += n
	}
	t.Logf("hand-written <svg builders outside charts.js: %d (%s)", total, strings.Join(perFile, ", "))
	if total > svgRatchetBaseline {
		t.Errorf("static-src/js has %d hand-written <svg builders outside charts.js, above the baseline of %d.\n"+
			"Chart markup may only go down: build the chart through hiveChart in js/charts.js (styled by the .hc-* classes and --chart-* tokens) instead of a new hand-written SVG string. "+
			"When a migration makes this count lower, lower svgRatchetBaseline in pkg/dashboard/webstatic/svg_ratchet_test.go to the new value in the same PR.",
			total, svgRatchetBaseline)
	}
}
