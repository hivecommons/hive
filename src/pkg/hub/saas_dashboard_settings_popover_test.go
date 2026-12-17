package hub

import (
	"strings"
	"testing"
)

// The hub settings popover replaces the old navbar chips (skin card, Change,
// Gallery, and the standalone Beginner / Intermediate / Full segmented
// control) with ONE gear button opening ONE popover, mirroring the spoke's
// theme menu minus its Coach entry.

func TestHubSettingsPopoverContents(t *testing.T) {
	html := dashScript(t)

	popStart := strings.Index(html, `id="hub-settings-popover"`)
	if popStart < 0 {
		t.Fatal("settings popover not found in dashboardHTML")
	}
	// The popover's own markup runs to the closing of the skins section; a
	// 4 KB window is ample and stays inside the header.
	window := html[popStart : popStart+4000]

	// Order matters: THEME, then VIEW AND LOOK, then Skins.
	themeIdx := strings.Index(window, `>Theme</div>`)
	viewIdx := strings.Index(window, `>View and look</div>`)
	skinsIdx := strings.Index(window, `id="hub-skins-section"`)
	if themeIdx < 0 || viewIdx < 0 || skinsIdx < 0 {
		t.Fatalf("popover sections missing: theme=%d view=%d skins=%d", themeIdx, viewIdx, skinsIdx)
	}
	if !(themeIdx < viewIdx && viewIdx < skinsIdx) {
		t.Error("popover order must be THEME, then VIEW AND LOOK, then Skins")
	}

	for _, want := range []string{
		// THEME carries a dark-mode toggle.
		`id="hub-theme-mode"`,
		`role="switch"`,
		`hub-theme-mode-label`,
		// VIEW AND LOOK carries the segmented control plus the helper line.
		`id="hub-experience-tier"`,
		`View level changes what you see, never what you may do.`,
		// Skins section: collapsible, current skin name, picker, Gallery link.
		`id="hub-skin-change"`,
		`aria-controls="hub-skin-picker"`,
		`id="hub-skin-picker"`,
		`id="hub-skin-name"`,
		`>Gallery ↗</a>`,
	} {
		if !strings.Contains(window, want) {
			t.Errorf("settings popover missing %q", want)
		}
	}

	// NO Coach entry: the spoke's theme menu has one, the hub must not.
	if strings.Contains(window, `Coach`) {
		t.Error("settings popover must NOT contain a Coach entry")
	}
	if strings.Contains(html, `skin-coach-btn`) {
		t.Error("the hub must not port the spoke's skin-coach button")
	}

	// Exactly ONE entry point: the gear button, with the popover wired to it.
	for _, want := range []string{
		`id="hub-settings-btn"`,
		`aria-haspopup="dialog"`,
		`aria-expanded="false"`,
		`aria-controls="hub-settings-popover"`,
		`role="dialog"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings button wiring missing %q", want)
		}
	}

	// The old duplicate navbar chips are gone: no skin card, no standalone
	// segmented control floating in the header.
	if strings.Contains(html, `id="hub-skin-card"`) {
		t.Error("the old skin card chip must be removed from the navbar")
	}
	headerStart := strings.Index(html, `<header class="site-header">`)
	headerEnd := strings.Index(html[headerStart:], `</header>`)
	header := html[headerStart : headerStart+headerEnd]
	if got := strings.Count(header, `id="hub-settings-btn"`); got != 1 {
		t.Errorf("header must contain exactly one settings button, found %d", got)
	}
}

func TestHubSettingsPopoverKeyboard(t *testing.T) {
	html := dashScript(t)

	// Enter/Space open (native button click), Escape closes with focus
	// returned to the button, click-outside closes.
	for _, want := range []string{
		`function hubSettingsOpen(`,
		`function hubSettingsClose(`,
		`function hubSettingsToggle(`,
		`hubSettingsClose(true)`,
		`btn.focus()`,
		`f[0].focus()`,
		`ev.key !== 'Escape'`,
		`!pop.contains(t)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings popover keyboard wiring missing %q", want)
		}
	}
}

func TestHubSettingsPopoverFits360px(t *testing.T) {
	html := dashScript(t)

	// The popover is width-clamped to the viewport so a 360px phone never
	// scrolls horizontally, and it anchors to the bar's right edge.
	for _, want := range []string{
		`width: min(320px, calc(100vw - var(--sp-8)))`,
		`top: 100%; right: 0;`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings popover 360px fit missing %q", want)
		}
	}
}

func TestHubSettingsPopoverThemeToggle(t *testing.T) {
	html := dashScript(t)

	// The dark-mode toggle persists at hive.hub.theme.mode, applies
	// body.light-mode (whose light palette lives in tokens.css), and the
	// head boot applies it before first paint.
	for _, want := range []string{
		`hive.hub.theme.mode`,
		`function hubToggleThemeMode(`,
		`document.body.classList.toggle('light-mode', light)`,
		`localStorage.getItem('hive.hub.theme.mode') === 'light'`,
		`function hubApplyThemeMode(`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("theme mode wiring missing %q", want)
		}
	}
}
