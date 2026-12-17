package dashboard

import (
	"strings"
	"testing"
)

// phoneTierWith returns the text of the phone tier block in html that contains
// rule, or "" when no such block holds it. Both phone tiers are named so the
// landscape phone gets the same guarantee as the portrait one.
func phoneTierWith(html, tier, rule string) string {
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

// TestActivityMonitorPhoneFootPagerClearance guards the follow-up to #24831:
// at 390x844 the foot pager's Next chip sat at y=822 under the fixed bottom
// bar (y>=795), and the chat button floated over the same right-hand column,
// so document.elementFromPoint at the chip's centre returned the bar's "More"
// button. The fix is clearance, not stacking: the phone's bottom chrome is the
// bar plus the chat button, the body and the scroll port both reserve that
// whole band, and the foot pager keeps its chips out of the button's column.
func TestActivityMonitorPhoneFootPagerClearance(t *testing.T) {
	html := indexHTML(t)

	const phone = `html[data-ff="phone"] {`
	block := mediaBlockWith(html, phone, "--bottom-chrome-h")
	if block == "" {
		t.Fatalf("the phone form-factor block is missing --bottom-chrome-h: the body's bottom padding only reserved the nav bar, not the chat button above it (#24831)")
	}
	for _, want := range []string{
		"--chat-fab-size: 48px;",
		"--bottom-chrome-h: calc(var(--bottom-bar-h) + var(--sp-5) + var(--chat-fab-size) + var(--sp-4));",
		"scroll-padding-bottom: var(--bottom-chrome-h);",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the phone form-factor block is missing %q: content must be able to scroll clear of the whole bottom chrome band, and a reveal must stop short of it (#24831)", want)
		}
	}
	if strings.Contains(html, "padding-bottom: calc(var(--bottom-bar-h) + var(--sp-5));") {
		t.Error("no phone rule may pad by the nav bar plus one gap alone: that leaves the last 48px (the chat button's height) under the fixed button (#24831)")
	}
	if !strings.Contains(html, "html[data-ff=\"phone\"] body {\n      padding-bottom: var(--bottom-chrome-h);") {
		t.Error("the phone body must reserve the full bottom chrome band at the end of the page (#24831)")
	}
	// The clearance is only honest if the button cannot be a different size
	// than --chat-fab-size reserves on a narrower tier.
	if !strings.Contains(html, "html[data-ff=\"phone\"] .hive-chat-fab {\n      width: var(--chat-fab-size);\n      height: var(--chat-fab-size);\n    }") {
		t.Error("the phone chat button must be pinned to --chat-fab-size, the size the bottom clearance reserves (#24831)")
	}

	footRule := "#activity-monitor-section .ham-meta-foot { flex-direction: column; align-items: flex-start; gap: var(--sp-2); scroll-margin-bottom: var(--sp-4); }"
	tiers := []struct {
		name string
		tier string
	}{
		{"portrait", "@media (max-width: 640px), ((pointer: coarse) and (max-width: 820px)) {"},
		{"landscape", "@media (max-width: 1024px) and (max-height: 500px) and (orientation: landscape) and (pointer: coarse) {"},
	}
	for _, tc := range tiers {
		block := phoneTierWith(html, tc.tier, ".ham-meta-foot")
		if block == "" {
			t.Errorf("%s phone tier is missing the foot pager rule: the Next chip would sit under the fixed chat button and bottom bar again (#24831)", tc.name)
			continue
		}
		if !strings.Contains(block, footRule) {
			t.Errorf("%s phone tier is missing %q: the foot pager must get its own left-aligned line, clear of the chat button's corner column, and stop above the bottom chrome when scrolled into view (#24831)", tc.name, footRule)
		}
		// Clearance, not stacking: no z-index belongs on the pager or its foot.
		// If a future change needs one, it has to say why in the rule and this
		// test is the place to revisit.
		for _, line := range strings.Split(block, "\n") {
			if strings.Contains(line, ".ham-meta-foot") && strings.Contains(line, "z-index") {
				t.Errorf("%s phone tier stacks the foot pager with z-index (%q): the pager is fixed by layout clearance, so a z-index here would mean the clearance regressed (#24831)", tc.name, strings.TrimSpace(line))
			}
		}
	}
}

// TestActivityMonitorPhoneFootPagerRuleEveryTier pins that the portrait and
// landscape phone tiers agree. A fix applied to only one of them leaves the
// pager unclickable in the other orientation, which is how #17159/#17166
// drifted apart before.
func TestActivityMonitorPhoneFootPagerRuleEveryTier(t *testing.T) {
	html := indexHTML(t)
	count := strings.Count(html, "#activity-monitor-section .ham-meta-foot { flex-direction: column; align-items: flex-start; gap: var(--sp-2); scroll-margin-bottom: var(--sp-4); }")
	if count != 2 {
		t.Errorf("the foot pager clearance rule appears %d times, want 2 (portrait and landscape phone tiers): the pager must be clickable in both orientations (#24831)", count)
	}
}
