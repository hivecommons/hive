package dashboard

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The skins look layer ships in the generated document. This guard keeps the
// three pieces that make it work together from drifting apart: the pre-paint
// boot step runs before the dashboard markup, the quick switcher and Studio
// mounts are present, and the activity monitor phone geometry guard lives in
// skins.css rather than tracker.css. The general static regen guard is
// TestIndexHTMLIsGenerated (pkg/dashboard/webstatic).
func TestSkinStaticSourcesRegenerated(t *testing.T) {
	raw, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading static/index.html: %v", err)
	}
	index := string(raw)

	bootAt := strings.Index(index, "hive.skin.cache.v1")
	rootAt := strings.Index(index, `id="hive-dashboard-root"`)
	if bootAt < 0 || rootAt < 0 || bootAt > rootAt {
		t.Fatalf("skin boot step (at %d) must run before the dashboard root (at %d); run make dashboard-gen", bootAt, rootAt)
	}
	for _, want := range []string{
		`id="oc-skin-btn"`,
		`id="oc-skin-menu"`,
		`id="skin-studio-root"`,
		"hiveSkinStudioMount",
		"--hive-skin-guard-action-h",
		"--hive-skin-guard-tap",
		"--hive-skin-guard-text",
		"--ham-phone-action-h: var(--hive-skin-guard-action-h) !important",
		".skin-studio-grid",
		".skin-menu-row",
		"hiveSkinCoachTunedDocument",
		"skin-palette-file",
		"skin-dtcg-json",
		// The ?skin= try-on bar (S-10, #23020) and the Settings Skins tab
		// (S-11, #23021) ship in the same generated document.
		"hiveSkinTryOnBarHTML",
		"skin-tryon-bar",
		"hiveSkinTryOnCopy",
		"hiveSkinTryOnApply",
		"hiveSkinTryOnDismiss",
		// An expired session on the switcher offers Sign in rather than the
		// browser's raw rejection text (js/skins.js).
		"hiveSkinSignIn",
		"skin-menu-error",
		`id="skins-tab-root"`,
		"hiveSkinGalleryPreview",
		"saveSkinsPolicy",
		"skins_policy",
		"hiveSkinTabDeviceSkin",
		".skin-tryon-bar",
		".skin-tab-table",
	} {
		if !strings.Contains(index, want) {
			t.Errorf("static/index.html is missing %q; run make dashboard-gen", want)
		}
	}

	// The geometry guard is ours, in our own file, so the phone redesign can
	// keep editing tracker.css without a merge conflict (#22950).
	guard, err := os.ReadFile("static-src/css/skins.css")
	if err != nil {
		t.Fatalf("reading skins.css: %v", err)
	}
	if !strings.Contains(string(guard), "--ham-phone-action-h") {
		t.Fatal("skins.css does not pin the phone action row")
	}
	tracker, err := os.ReadFile("static-src/css/tracker.css")
	if err != nil {
		t.Fatalf("reading tracker.css: %v", err)
	}
	if strings.Contains(string(tracker), "hive-skin-guard") {
		t.Fatal("the skin geometry guard leaked into tracker.css; keep it in skins.css")
	}
}

// skinAsideRules returns the rules of skin-layout.css's 120rem aside media
// block as selector → declarations. CI has no layout engine, so the aside
// lane's geometry is guarded through the rules that produce it.
func skinAsideRules(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("static-src/css/skin-layout.css")
	if err != nil {
		t.Fatalf("reading skin-layout.css: %v", err)
	}
	css := string(raw)
	at := strings.Index(css, "@media (min-width: 120rem) {")
	if at < 0 {
		t.Fatal("skin-layout.css lost its 120rem aside media query")
	}
	block := css[at+len("@media (min-width: 120rem) {"):]
	if end := strings.Index(block, "\n    }\n"); end >= 0 {
		block = block[:end]
	}
	rules := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(block, -1) {
		rules[strings.TrimSpace(m[1])] = strings.Join(strings.Fields(m[2]), " ")
	}
	if len(rules) == 0 {
		t.Fatal("no rules found in the 120rem aside media block")
	}
	return rules
}

// The 13th aside track must open only when a section is placed in the aside
// region; on a wide viewport without one, sections span all twelve columns.
// An aside section that is hidden (by the skin, the viewer's layout, the
// experience layer, or its own hidden / display:none state) must not open
// an empty lane either (#23457).
func TestSkinAsideLaneGatedOnRegionAside(t *testing.T) {
	rules := skinAsideRules(t)
	gate := ""
	for sel, decls := range rules {
		if strings.Contains(decls, "grid-template-columns") {
			gate = sel
		}
	}
	// On a wide viewport the main flow ends at grid line 13, so it never
	// spills into an open lane; `1 / -1` would cover the 13th track. Only
	// there: the landscape-tablet root has two columns, where line 13 would
	// add implicit tracks.
	for _, sel := range []string{
		"#hive-dashboard-root > *",
		"#hive-dashboard-root > [data-dashboard-section].span-full",
	} {
		if rules[sel] != "grid-column: 1 / 13;" {
			t.Errorf("wide main-flow sections must stop at line 13, before the aside lane; %s has %q", sel, rules[sel])
		}
	}
	raw, err := os.ReadFile("static-src/css/skin-layout.css")
	if err != nil {
		t.Fatalf("reading skin-layout.css: %v", err)
	}
	if !strings.Contains(string(raw), "#hive-dashboard-root > * { grid-column: 1 / -1; }") {
		t.Error("outside the wide block every child must span the root's own columns (1 / -1)")
	}
	if !strings.HasPrefix(gate, "#hive-dashboard-root:has(> .region-aside") {
		t.Fatalf("the 13th aside track must be gated on a placed aside section, got %q", gate)
	}
	for _, hidden := range []string{".hive-skin-hidden", ".dashboard-section-hidden", ".xp-section-hidden", "[hidden]", `[style*="display: none"]`, `[style*="display:none"]`} {
		if !strings.Contains(gate, hidden) {
			t.Errorf("a %s aside section must not open the lane; gate is %q", hidden, gate)
		}
	}
}

// With Calm Hive's wide layout at 1920px the first aside section's top edge
// must be level with the first section's (#23457). Sparse auto-placement put
// each aside section in the row its place in the section order gave it,
// leaving the lane beside Overview blank. The rail pins the always-first
// #dash-notices to row 1 and the n-th shown aside section to row n + 1, the
// main flow's n-th section row, without reordering the main flow.
func TestSkinAsideRailStartsBesideFirstSection(t *testing.T) {
	rules := skinAsideRules(t)
	notices := ""
	for sel, decls := range rules {
		if strings.HasSuffix(sel, "> #dash-notices") {
			notices = decls
		}
		if strings.Contains(decls, "grid-auto-flow") {
			t.Errorf("%s packs the grid; dense packing reorders the main flow", sel)
		}
	}
	if !strings.Contains(notices, "grid-row: 1;") || !strings.Contains(notices, "grid-column: 1 / -1;") {
		t.Fatalf("#dash-notices must be pinned to row 1 across the open lane, got %q", notices)
	}
	pinned := regexp.MustCompile(`:nth-child\((\d+) of \.region-aside:not\(\.hive-skin-hidden`)
	rows := map[int]string{}
	for sel, decls := range rules {
		if m := pinned.FindStringSubmatch(sel); m != nil {
			var n int
			fmt.Sscan(m[1], &n)
			rows[n] = decls
		}
	}
	if len(rows) == 0 {
		t.Fatal("no aside section is pinned to a rail row; aside sections follow the section order and leave the lane beside the first section blank")
	}
	for n := 1; n <= len(rows); n++ {
		want := fmt.Sprintf("grid-row: %d;", n+1)
		if decls, ok := rows[n]; !ok || !strings.Contains(decls, want) {
			t.Errorf("the shown aside section #%d must sit on row %d (beside main-flow row %d), got %q", n, n+1, n, decls)
		}
	}
}
