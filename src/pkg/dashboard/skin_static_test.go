package dashboard

import (
	"os"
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

// The 13th aside track must open only when a section is placed in the aside
// region; on a wide viewport without one, sections span all twelve columns.
func TestSkinAsideLaneGatedOnRegionAside(t *testing.T) {
	raw, err := os.ReadFile("static-src/css/skin-layout.css")
	if err != nil {
		t.Fatalf("reading skin-layout.css: %v", err)
	}
	css := string(raw)
	at := strings.Index(css, "@media (min-width: 120rem)")
	if at < 0 {
		t.Fatal("skin-layout.css lost its 120rem aside media query")
	}
	block := css[at:]
	if end := strings.Index(block, "\n    }\n"); end >= 0 {
		block = block[:end]
	}
	if strings.Contains(block, "grid-template-columns") && !strings.Contains(block, "#hive-dashboard-root:has(> .region-aside) {") {
		t.Fatal("the 13th aside track must be gated on #hive-dashboard-root:has(> .region-aside)")
	}
	if strings.Contains(block, "\n      #hive-dashboard-root > * { grid-column: 1 / -2; }") {
		t.Fatal("the 1 / -2 span must be gated on a placed aside section")
	}
}
