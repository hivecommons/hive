package dashboard

import (
	"strings"
	"testing"
)

// mediaBlockWith returns the body of the first top-level "@media ... {" block in
// html that opens with tier and contains rule, or "" if there is none. Blocks
// end at the first "\n    }\n", the four-space closing brace of the bundle's
// top-level rules.
func mediaBlockWith(html, tier, rule string) string {
	for rest := html; ; {
		i := strings.Index(rest, tier)
		if i < 0 {
			return ""
		}
		rest = rest[i+len(tier):]
		end := strings.Index(rest, "\n    }\n")
		if end < 0 {
			return ""
		}
		if strings.Contains(rest[:end], rule) {
			return rest[:end]
		}
	}
}

// TestActivityMonitorPhoneCompactStripWidth guards hivecommons/hive#22814: at
// 390px the Merged chip left .ham-compact-scroll about 101px, so "PRs"
// clipped and "Issues" was off screen, with no sign the strip scrolls. In the
// phone tier the chip visually hides its word label and the strip fades the
// edge that has more chips beyond it.
func TestActivityMonitorPhoneCompactStripWidth(t *testing.T) {
	html := indexHTML(t)
	const tier = "@media (max-width: 640px), ((pointer: coarse) and (max-width: 820px)) {"
	const word = "#activity-monitor-section .ham-merged-word { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; }"
	block := mediaBlockWith(html, tier, word)
	if block == "" {
		t.Fatalf("phone tier is missing %q: the Merged chip must give its word label's width to the filter strip (#22814)", word)
	}
	if !strings.Contains(html, `</svg><span class="ham-merged-word">Merged </span><span class="ham-merged-n">0</span>`) {
		t.Error("the Merged chip's word label must be its own .ham-merged-word span so the phone tier can hide it visually and keep it in the accessible name")
	}
	for _, want := range []string{
		"#activity-monitor-section .ham-merged-count { gap: var(--sp-1); padding-left: var(--sp-2); padding-right: var(--sp-2); }",
		"@keyframes ham-compact-edge {",
		"@supports (animation-timeline: scroll()) {",
		".ham-compact-scroll { animation-name: ham-compact-edge;",
		"animation-timeline: scroll(self inline); }",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("phone tier is missing %q: the compact filter strip needs a visible scroll affordance (#22814)", want)
		}
	}
}

// TestPhoneChromeTextFloor guards the 12px phone floor (#22814) for the fixed
// chrome outside the activity monitor: the top bar "idle" label and the usage
// gauges' percentage and tooltip were --fs-xs (10.88px).
func TestPhoneChromeTextFloor(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(html, "@media (max-width: 768px) { .background-activity { font-size: var(--fs-sm); } }") {
		t.Error("the top bar idle label (.background-activity) must use --fs-sm below 768px")
	}
	const rule = ".usage-mini__pct, .usage-mini__tip { font-size: var(--fs-sm); }"
	if mediaBlockWith(html, "@media (max-width: 600px) {", rule) == "" {
		t.Errorf("the usage gauges' phone block (@media (max-width: 600px)) is missing %q", rule)
	}
	if !strings.Contains(html, "--fs-sm: .75rem;") {
		t.Error("--fs-sm must remain .75rem (12px), the phone text floor")
	}
}
