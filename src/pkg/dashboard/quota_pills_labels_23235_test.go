package dashboard

import (
	"os"
	"strings"
	"testing"
)

// TestDiagnosticsQuotaPillsShowFullLabels guards #23235. With Diagnostics
// collapsed, the two right-hand GitHub quota pills clipped their labels to an
// ellipsis ("GitHub api_b…", "GitHub …") and split 3824/5000 across two
// lines, while the row still had unused space in the middle. The strip now
// takes the width the pills need, wraps whole pills onto another row when the
// row runs out, shows each label in full and never breaks a fraction.
func TestDiagnosticsQuotaPillsShowFullLabels(t *testing.T) {
	raw, err := os.ReadFile("static-src/css/sections-collapse.css")
	if err != nil {
		t.Fatalf("reading static-src/css/sections-collapse.css: %v", err)
	}
	css := string(raw)

	strip := cssRuleBody(css, ".debug-quota-strip")
	if strip == "" {
		t.Fatal("no .debug-quota-strip rule found")
	}
	for _, want := range []string{"flex-wrap: wrap", "height: auto", "overflow: visible"} {
		if !strings.Contains(strip, want) {
			t.Errorf(".debug-quota-strip needs %q so a wrapped pill row is not clipped; got %q", want, strip)
		}
	}
	// The old 40vw cap hid a label while the row still had room, and its
	// fixed 26px height from .mini-summary-strip would clip a wrapped row.
	if strings.Contains(strip, "40vw") {
		t.Errorf(".debug-quota-strip still caps the pills at 40vw; got %q", strip)
	}

	label := cssRuleBody(css, ".debug-quota-label")
	if label == "" {
		t.Fatal("no .debug-quota-label rule found")
	}
	for _, banned := range []string{"max-width", "text-overflow", "overflow"} {
		if strings.Contains(label, banned) {
			t.Errorf(".debug-quota-label must show the whole label, not %s; got %q", banned, label)
		}
	}

	frac := cssRuleBody(css, ".debug-quota-frac")
	if !strings.Contains(frac, "white-space: nowrap") {
		t.Errorf(".debug-quota-frac must keep the fraction on one line; got %q", frac)
	}

	meter := cssRuleBody(css, ".debug-quota-meter")
	if !strings.Contains(meter, "flex: 0 0 auto") || !strings.Contains(meter, "white-space: nowrap") {
		t.Errorf("a quota meter pill must keep its natural width and never break inside; got %q", meter)
	}

	// The committed document carries the regenerated CSS and the pill markup.
	html := indexHTML(t)
	if cssRuleBody(html, ".debug-quota-strip") == "" || cssRuleBody(html, ".debug-quota-meter") == "" {
		t.Error("static/index.html is stale: the quota pill CSS is missing; run make dashboard-gen")
	}
	if !strings.Contains(html, "debug-quota-chip ${cls} debug-quota-meter") {
		t.Error("static/index.html is stale: debugQuotaWidgetHtml does not emit the meter pill class; run make dashboard-gen")
	}
}
