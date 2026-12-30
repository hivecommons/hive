package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestUsageMiniGaugesWiring guards the mini usage block pinned under the
// navbar (#20894): it ships in the served page, reuses the Overview gauge's
// readings instead of fetching, builds its DOM without HTML sinks, and keeps
// its colours on the status tokens.
func TestUsageMiniGaugesWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`id="usage-mini"`,
		`.usage-mini__item[data-status="error"] .usage-mini__fill { stroke: var(--status-error); }`,
		"function renderUsageMini()",
		"function usageMiniMount()",
		"if (typeof renderUsageMini === 'function') renderUsageMini();",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile("static-src/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	js := read("js/usage-mini.js")
	// usage-mini-place.js mounts the block's controls (#28602), so it gets the
	// same DOM-safety pins as the module that fills the gauges.
	for _, name := range []string{"js/usage-mini.js", "js/usage-mini-place.js"} {
		src := read(name)
		for _, forbidden := range []string{"fetch(", "setInterval", "dashboardSetInterval", "innerHTML", "insertAdjacentHTML", "outerHTML"} {
			if strings.Contains(src, forbidden) {
				t.Errorf("%s must reuse the Overview readings and build DOM safely; found %q", name, forbidden)
			}
		}
	}
	for _, want := range []string{"IntersectionObserver", "prefers-reduced-motion: reduce", "'openSubscriptionGaugeOverview'", "aria-label"} {
		if !strings.Contains(js, want) {
			t.Errorf("usage-mini.js missing %q", want)
		}
	}
	css := read("css/usage-mini.css")
	// Comments are not styles (and cite issue numbers such as #20894).
	rules := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	if m := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\brgba?\(`).FindString(rules); m != "" {
		t.Errorf("usage-mini.css uses a raw colour %q; use the theme tokens", m)
	}
	if !strings.Contains(css, "prefers-reduced-motion: reduce") {
		t.Error("usage-mini.css must drop its transitions for reduced motion")
	}
}
