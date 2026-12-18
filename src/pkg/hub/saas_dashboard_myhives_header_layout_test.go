package hub

import (
	"strings"
	"testing"
)

// The My Hives page header (the h1, the experience-gated intro paragraph and
// the Register your own hive / Request a hive action group) is markup plus
// CSS inside dashboardHTML. Two layout defects lived there: the action group
// butted straight against the intro paragraph at wide widths, and a wrapped
// button label was left-aligned. Both were inline layout decisions, so a
// future edit could silently reinstate them; these tests pin the structural
// rules that prevent it.

// cssRuleBody (hub_navbar_overlap_test.go) returns the declaration block of
// the CSS rule whose selector is the given primary selector, so these tests
// assert the layout mechanism rather than the markup around it.

// TestMyHivesHeaderSeparatesCopyFromActions pins the separation as a real
// flex gutter: the header is a wrapping flex row with a non-zero gap, the
// copy column may shrink (min-width: 0), and the action group is allowed to
// wrap onto its own line instead of compressing into the paragraph.
func TestMyHivesHeaderSeparatesCopyFromActions(t *testing.T) {
	html := dashScript(t)

	// The header row, its copy column and its action column each carry a
	// named class. The old one-off inline styles are what let the two
	// columns collide.
	for _, want := range []string{
		`<div class="hub-my-hives-head">`,
		`<div class="hub-my-hives-copy">`,
		`<div class="hub-my-hives-actions">`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("My Hives header missing %q", want)
		}
	}
	if strings.Contains(html, `style="display:flex;align-items:center;justify-content:space-between;margin-bottom:var(--sp-8)"`) {
		t.Error("My Hives header still uses the one-off inline row layout")
	}
	if strings.Contains(html, `style="display:flex;gap:var(--sp-4);align-items:center"`) {
		t.Error("My Hives action group still uses the one-off inline layout")
	}

	head := cssRuleBody(t, `.hub-my-hives-head`)
	for _, want := range []string{
		"display: flex",
		"flex-wrap: wrap",
		"gap: var(--sp-", // a real gutter, not a zero gap
	} {
		if !strings.Contains(head, want) {
			t.Errorf("My Hives header rule missing %q", want)
		}
	}
	if strings.Contains(head, "gap: 0") {
		t.Error("My Hives header must keep a non-zero gutter between copy and actions")
	}

	copyRule := cssRuleBody(t, `.hub-my-hives-copy`)
	if !strings.Contains(copyRule, "flex: 1 1") {
		t.Error("My Hives copy column must be the flexible track")
	}
	if !strings.Contains(copyRule, "min-width: 0") {
		t.Error("My Hives copy column must be allowed to shrink so long text wraps instead of pushing the actions")
	}

	actions := cssRuleBody(t, `.hub-my-hives-actions`)
	for _, want := range []string{
		"flex-wrap: wrap",
		"max-width: 100%",
		"gap: var(--sp-",
	} {
		if !strings.Contains(actions, want) {
			t.Errorf("My Hives action group rule missing %q", want)
		}
	}
}

// TestMyHivesHeaderButtonsCenterTheirLabels pins both halves of the centering
// fix: the flex line box (justify-content) and the wrapped text lines
// (text-align), plus vertical centering. Without text-align a label that wraps
// to two lines keeps its second line hard against the left padding.
func TestMyHivesHeaderButtonsCenterTheirLabels(t *testing.T) {
	rule := cssRuleBody(t, `.hub-my-hives-actions > .hv-btn`)
	for _, want := range []string{
		"justify-content: center",
		"text-align: center",
		"align-items: center",
		"flex: 0 0 auto", // intrinsic width, never squeezed by the copy column
	} {
		if !strings.Contains(rule, want) {
			t.Errorf("My Hives header button rule missing %q", want)
		}
	}
}

// TestMyHivesHeaderMarkupKeepsBothControlsAndCopy: the fix is layout-only. The
// two CTAs stay in the action group with their existing hierarchy and ids, and
// the intro copy is unchanged.
func TestMyHivesHeaderMarkupKeepsBothControlsAndCopy(t *testing.T) {
	html := dashScript(t)
	start := strings.Index(html, `<div class="hub-my-hives-head">`)
	if start < 0 {
		t.Fatal("My Hives header not found")
	}
	end := strings.Index(html[start:], `<div id="provision-request-banner"`)
	if end < 0 {
		t.Fatal("My Hives header end marker not found")
	}
	header := html[start : start+end]

	for _, want := range []string{
		`A hive is an AI team that works on your open-source project: it picks up issues, writes code, and opens pull requests for you to review. These are the hives you can open.`,
		`id="btn-register-hive"`,
		`id="btn-request-hive"`,
		`>Register your own hive</a>`,
		`>Request a hive</a>`,
	} {
		if !strings.Contains(header, want) {
			t.Errorf("My Hives header lost %q", want)
		}
	}

	// Both CTAs sit between the action group's opening tag and the header's
	// close, so neither drifted back beside the paragraph.
	actions := strings.Index(header, `<div class="hub-my-hives-actions">`)
	if actions < 0 {
		t.Fatal("My Hives action group not found")
	}
	group := header[actions:]
	for _, id := range []string{`id="btn-register-hive"`, `id="btn-request-hive"`} {
		if !strings.Contains(group, id) {
			t.Errorf("%s is not inside the My Hives action group", id)
		}
	}
}
