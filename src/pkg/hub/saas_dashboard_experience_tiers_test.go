package hub

import (
	"strings"
	"testing"
)

// The experience tier control (Beginner / Intermediate / Full) for the hub
// My Hives page lives entirely inside the dashboardHTML raw string. These
// tests guard the wiring: the settings popover that hosts the control, the
// CLICK path that applies the gating (the view-level bug was a control that
// rendered but had no click handler at all), the localStorage key, the gated
// blocks and their data-experience-control/data-ux-tier attributes, the
// Beginner/Intermediate/Full split, and the invariant that the
// read-only/impersonation banner is NOT gated.

func TestHubExperienceTierControlMarkup(t *testing.T) {
	html := dashScript(t)

	// The segmented control group now lives inside the settings popover.
	for _, want := range []string{
		`id="hub-experience-tier"`,
		`role="group"`,
		`aria-label="Experience level"`,
		`data-xp-tier-option="beginner"`,
		`data-xp-tier-option="intermediate"`,
		`data-xp-tier-option="advanced"`,
		`class="xp-tier-option"`,
		`aria-pressed`,
		`tabindex`,
		`>Beginner<`,
		`>Intermediate<`,
		`>Full<`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("experience control markup missing %q", want)
		}
	}
}

// TestHubExperienceTierClickPathWired is the regression test for the
// view-level bug: the segmented control rendered, the arrow-key roving
// worked, but NO click handler existed anywhere, so clicking Beginner /
// Intermediate / Full did nothing at all. The click path must be a real
// handler that routes through hubExperienceSetTier (which applies the body
// class, the gated blocks and the localStorage pick), not just markup.
func TestHubExperienceTierClickPathWired(t *testing.T) {
	html := dashScript(t)

	clickStart := strings.Index(html, "THE CLICK PATH")
	if clickStart < 0 {
		t.Fatal("the tier click-path handler comment was not found")
	}
	window := html[clickStart : clickStart+1200]
	for _, want := range []string{
		`document.addEventListener('click'`,
		`closest('[data-xp-tier-option]')`,
		`hubExperienceSetTier(tier)`,
	} {
		if !strings.Contains(window, want) {
			t.Errorf("tier click path missing %q — clicking the segmented control would be a no-op", want)
		}
	}
	// The apply path must set the body class and persist, and a tier change
	// must repaint the tier-dependent renders.
	for _, want := range []string{
		`document.body.classList.add('xp-tier-' + normalized)`,
		`localStorage.setItem(hubExperienceStorageKey(), normalized)`,
		`function hubExperienceRepaint()`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("tier apply path missing %q", want)
		}
	}
}

func TestHubExperienceTierStorageKey(t *testing.T) {
	html := dashScript(t)

	// localStorage key includes viewer login so multiple accounts don't leak
	for _, want := range []string{
		`HUB_EXPERIENCE_STORAGE_PREFIX = 'hive.hub.experience.tier.'`,
		`_hubExperienceViewerLogin`,
		`hubExperienceStorageKey`,
		`hubExperiencePersistedTier`,
		`hubExperienceApplyTier`,
		`hubExperienceSetTier`,
		`hubExperienceKeydown`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("experience storage key logic missing %q", want)
		}
	}
}

func TestHubExperienceTierDefaultBeginner(t *testing.T) {
	html := dashScript(t)

	// Default tier is beginner
	for _, want := range []string{
		`HUB_EXPERIENCE_DEFAULT_TIER = 'beginner'`,
		`HUB_EXPERIENCE_TIER_LABELS = { beginner: 'Beginner', intermediate: 'Intermediate', advanced: 'Full' }`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("default tier constant missing %q", want)
		}
	}
}

// TestHubExperienceTierSplit pins the Beginner / Intermediate / Full split:
// every control id, its tier, and the markup that carries it. Beginner sees
// only the heading, one compact card per hive, the one-line problems link
// and the register/request actions; Intermediate keeps the table's core
// columns, the attention detail, one search box and the usage summary line;
// Full is the whole page.
func TestHubExperienceTierSplit(t *testing.T) {
	html := dashScript(t)

	controls := []struct {
		id   string
		tier string
	}{
		{"release-channels", "intermediate"},
		{"latest-images", "advanced"},
		{"pulls-sparkline", "advanced"},
		{"fleet-quadrant", "intermediate"},
		{"usage-panel", "intermediate"},
		{"usage-trend", "advanced"},
		{"usage-by-org", "advanced"},
		{"usage-by-owner", "advanced"},
		{"usage-by-cluster", "advanced"},
		{"zero-consumption", "advanced"},
		{"usage-note", "advanced"},
		{"drift-summary", "intermediate"},
		{"fleet-summary-tiles", "intermediate"},
		{"view-bar", "advanced"},
		{"search-row", "intermediate"},
		{"contains-probe", "advanced"},
		{"facet-rail", "intermediate"},
		{"filter-bar", "intermediate"},
		{"bulk-bar", "advanced"},
		{"fleet-table", "intermediate"},
		{"beginner-cards", "beginner"},
		{"beginner-intro", "beginner"},
		{"beginner-empty", "beginner"},
		{"welcome-line", "beginner"},
		{"welcome-banners", "intermediate"},
		{"page-subtitle", "intermediate"},
		{"skin-spotlight", "intermediate"},
		{"spoke-pointer", "beginner"},
		{"selfservice-list", "intermediate"},
		{"bulk-column", "advanced"},
		{"version-detail", "advanced"},
		{"fleet-table-advanced", "advanced"},
		{"public-hives-expanded", "intermediate"},
		{"alerts-detail", "intermediate"},
		{"channel-detail", "advanced"},
	}

	for _, c := range controls {
		mapEntry := `'` + c.id + `':`
		if !strings.Contains(html, mapEntry) && !strings.Contains(html, `"`+c.id+`":`) {
			t.Errorf("HUB_EXPERIENCE_CONTROLS missing entry for control ID %q", c.id)
			continue
		}
		tierEntry := `{ tier: '` + c.tier + `' }`
		idx := strings.Index(html, `'`+c.id+`':`)
		if idx < 0 {
			idx = strings.Index(html, `"`+c.id+`":`)
		}
		if idx < 0 || !strings.Contains(html[idx:idx+200], tierEntry) {
			t.Errorf("HUB_EXPERIENCE_CONTROLS entry for %q must set tier %q", c.id, c.tier)
		}
	}

	// Markup spot-checks: the gated attribute pairs must actually be carried
	// by the elements, or the CSS body-class rules match nothing.
	markupPairs := []struct {
		id   string
		tier string
	}{
		{"usage-panel", "intermediate"},
		{"drift-summary", "intermediate"},
		{"view-bar", "advanced"},
		{"search-row", "intermediate"},
		{"contains-probe", "advanced"},
		{"facet-rail", "intermediate"},
		{"bulk-bar", "advanced"},
		{"bulk-column", "advanced"},
		{"version-detail", "advanced"},
		{"welcome-banners", "intermediate"},
		{"welcome-line", "beginner"},
		{"beginner-intro", "beginner"},
		{"spoke-pointer", "beginner"},
	}
	for _, m := range markupPairs {
		want := `data-experience-control="` + m.id + `" data-ux-tier="` + m.tier + `"`
		if !strings.Contains(html, want) {
			t.Errorf("gated element %q missing attribute pair %q", m.id, want)
		}
	}
}

// TestHubExperienceTierBeginnerHides asserts the Beginner rendering path
// contains NONE of the operator surfaces: the usage panel, GROUP BY, the
// saved-view row, both search inputs, the fleet table and the version SHA
// text must all be tier-gated above beginner.
func TestHubExperienceTierBeginnerHides(t *testing.T) {
	html := dashScript(t)

	// Everything beginner hides must be gated at intermediate or advanced —
	// i.e. no ungated copy of these surfaces may exist in the markup the
	// beginner path renders. The gates themselves (not deletion) are what
	// keep the items reachable at higher tiers.
	gates := []struct {
		id   string
		tier string
	}{
		{"usage-panel", "intermediate"},      // Usage panel + its currency-note paragraph
		{"drift-summary", "intermediate"},    // attention chips row
		{"view-bar", "advanced"},             // GROUP BY + VIEW / Save view / Rename / Delete / Set default
		{"search-row", "intermediate"},       // free-text search input
		{"contains-probe", "advanced"},       // "Contains PR # or commit SHA?" probe
		{"fleet-table", "intermediate"},      // fleet table header + VERSION/REPOS/AGENTS/ACTIVITY columns
		{"version-detail", "advanced"},       // version SHA badge, "behind", "next check", "Upgrade now"
		{"bulk-column", "advanced"},          // per-row toggles
		{"fleet-table-advanced", "advanced"}, // SURGE / Mode column and friends
		{"welcome-banners", "intermediate"},  // the two welcome banners
	}
	for _, g := range gates {
		want := `data-experience-control="` + g.id + `" data-ux-tier="` + g.tier + `"`
		if !strings.Contains(html, want) {
			t.Errorf("beginner must hide %q behind %q — gate not found", g.id, want)
		}
	}

	// The two welcome banners fold into ONE quiet beginner line, not two rows.
	if !strings.Contains(html, `data-experience-control="welcome-line" data-ux-tier="beginner"`) {
		t.Error("beginner must carry the single quiet welcome line (welcome-line)")
	}
	// The beginner problems line is GONE: the per-row state word carries it.
	if strings.Contains(html, `data-experience-control="beginner-alert-line"`) {
		t.Error("beginner must not carry a second page-level \"N hives need attention\" strip; the row state word is the whole attention story")
	}
	// Beginner's per-hive surface is the card list, not the table.
	for _, want := range []string{
		`function renderBeginnerHives(`,
		`hub-beginner-card`,
		`Open your hive`,
		`Needs attention`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("beginner card list missing %q", want)
		}
	}
	// Beginner's empty state teaches instead of reporting emptiness.
	if !strings.Contains(html, `You do not have a hive yet`) {
		t.Error("beginner empty state must teach (\"You do not have a hive yet\")")
	}
}

// TestHubExperienceTierBeginnerCSSRules: the CSS must hide beginner-only
// scaffolding above beginner, the same way it hides intermediate/advanced
// content below the viewer's tier.
func TestHubExperienceTierCSS(t *testing.T) {
	html := dashScript(t)

	for _, want := range []string{
		`.xp-tier-option:hover:not(.xp-tier-option--selected)`,
		`.xp-tier-option--selected`,
		`.xp-tier-hidden { display: none !important; }`,
		`body.xp-tier-beginner [data-ux-tier="intermediate"]`,
		`body.xp-tier-beginner [data-ux-tier="advanced"]`,
		`body.xp-tier-intermediate [data-ux-tier="advanced"]`,
		`body.xp-tier-intermediate [data-ux-tier="beginner"]`,
		`body.xp-tier-advanced [data-ux-tier="beginner"]`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("experience tier CSS missing %q", want)
		}
	}
}

func TestHubExperienceTierReadOnlyBannerNotGated(t *testing.T) {
	html := dashScript(t)

	// The impersonation/read-only banner must NOT be inside any tier-gated block
	// It is rendered by applyImpersonationBanner and has id="impersonation-banner"
	bannerIdx := strings.Index(html, `id="impersonation-banner"`)
	if bannerIdx < 0 {
		t.Fatal("impersonation banner not found")
	}
	// The invariant: the banner element is a direct child of <body>, emitted
	// before the site header, and not enclosed in any tier-gated container.
	// Enclosure is checked structurally: nothing in the ~400 characters
	// preceding the banner's id may carry a data-experience-control (that
	// window spans the banner's own open tag and the markup above it).
	if window := html[max(0, bannerIdx-400):bannerIdx]; strings.Contains(window, `data-experience-control`) {
		t.Error("impersonation banner is enclosed in a tier-gated block")
	}
	headerIdx := strings.Index(html, `<header class="site-header">`)
	if headerIdx < 0 || headerIdx < bannerIdx {
		t.Error("impersonation banner must be emitted before the site header")
	}
	// The banner is positioned fixed at top:0, outside the normal flow
	if !strings.Contains(html, `position:fixed`) || !strings.Contains(html, `top:0`) {
		t.Error("impersonation banner should be fixed position")
	}
}

func TestHubExperienceTierEarlyApply(t *testing.T) {
	html := dashScript(t)

	// Early apply in head script to avoid flash
	for _, want := range []string{
		`HUB_EXPERIENCE_TIER_RANK = { beginner: 0, intermediate: 1, advanced: 2 }`,
		`document.body.classList.add('xp-tier-'`,
		`HUB_EXPERIENCE_STORAGE_PREFIX = 'hive.hub.experience.tier.'`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("early apply logic missing %q", want)
		}
	}
}

// TestHubExperienceTierAlertsPanelSummary: the attention detail is an
// operator surface. Beginner renders NOTHING for it (its rows already carry
// the plain state word), while intermediate and Full get the detail block.
// The old beginner summary line was removed because it repeated the row state
// AND counted alerts rather than hives.
func TestHubExperienceTierAlertsPanelSummary(t *testing.T) {
	html := dashScript(t)

	for _, want := range []string{
		`isBeginner`,
		`hubExperiencePersistedTier() === 'beginner'`,
		`alert-panel-clean`,
		`alert-panel-detail`,
		`Attention needed`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("alerts detail logic missing %q", want)
		}
	}
	// Beginner must return before the panel is drawn, so no strip (and no
	// count that could disagree with the list) reaches that tier.
	start := strings.Index(html, "function renderAlertsPanel(")
	if start < 0 {
		t.Fatal("renderAlertsPanel not found")
	}
	window := html[start:]
	if end := strings.Index(window, "\n    function "); end > 0 {
		window = window[:end]
	}
	if !strings.Contains(window, "if (isBeginner) {") {
		t.Errorf("renderAlertsPanel must short-circuit for Beginner; got:%s", window)
	}
	if strings.Contains(window, `beginner-alert-line`) {
		t.Error("renderAlertsPanel must not emit the removed beginner summary line")
	}
}

// TestHubAttentionCountMatchesRenderedList: the "N hives need attention"
// headline is counted over the hives THIS tier actually draws. Beginner drops
// placeholders and hives with no usable open link; the operator tiers draw
// every assigned hive. Counting over anything wider is how a list of one hive
// could sit under a headline of two.
func TestHubAttentionCountMatchesRenderedList(t *testing.T) {
	html := dashScript(t)

	if !strings.Contains(html, "function hubHiveRendersInTier(") {
		t.Fatal("hubHiveRendersInTier is the shared rendered-set predicate the attention counts must use")
	}
	start := strings.Index(html, "function renderDriftSummary(")
	if start < 0 {
		t.Fatal("renderDriftSummary not found")
	}
	window := html[start:]
	if end := strings.Index(window, "\n    function "); end > 0 {
		window = window[:end]
	}
	if !strings.Contains(window, "hubHiveRendersInTier(") {
		t.Errorf("renderDriftSummary must count only hives the current tier renders; got:%s", window)
	}

	// The predicate itself: placeholders never render, and Beginner requires a
	// usable open link.
	predStart := strings.Index(html, "function hubHiveRendersInTier(")
	pred := html[predStart:]
	if end := strings.Index(pred, "\n    function "); end > 0 {
		pred = pred[:end]
	}
	for _, want := range []string{"isPlaceholderHive(h)", "tier === 'beginner'", "spokeOpenLink(h, 'x', 'hive-name-link')"} {
		if !strings.Contains(pred, want) {
			t.Errorf("hubHiveRendersInTier must declare %q; got:%s", want, pred)
		}
	}
}

// TestHubSpokeCalloutOmitsListLine: the "The hub only lists hives..." line was
// removed from the "Your hive ... is ready" callout, including its constant,
// while the management guidance it sat above stays.
func TestHubSpokeCalloutOmitsListLine(t *testing.T) {
	html := dashScript(t)

	if strings.Contains(html, "SPOKE_POINTER_LIST_LINE") {
		t.Error("SPOKE_POINTER_LIST_LINE and its usage must be removed")
	}
	if strings.Contains(html, "The hub only") {
		t.Error("the removed callout line must not survive as a literal")
	}
	// The row-menu line, which is still guidance the callout needs, stays.
	for _, want := range []string{
		`SPOKE_POINTER_MENU_LINE`,
		`on your hive’s row to manage`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the row-menu guidance must stay in the shipped callout (%q missing)", want)
		}
	}
}

// TestHubSpokePointerGuidanceIsBeginner: the "Your hive ... is ready" callout
// and its guidance line are written for someone who has never seen a hive, so
// they belong to the Beginner tier. They previously sat behind an intermediate
// gate, which hid them from exactly the readers they address. Both the markup
// attribute and the control map must say beginner; an intermediate gate left
// anywhere would hide the guidance from Beginner again.
func TestHubSpokePointerGuidanceIsBeginner(t *testing.T) {
	html := dashScript(t)

	want := `data-experience-control="spoke-pointer" data-ux-tier="beginner"`
	if !strings.Contains(html, want) {
		t.Errorf("#spoke-pointer must carry %q", want)
	}
	if strings.Contains(html, `data-experience-control="spoke-pointer" data-ux-tier="intermediate"`) {
		t.Error("#spoke-pointer must not stay gated to intermediate: Beginner never sees it there")
	}

	idx := strings.Index(html, `'spoke-pointer':`)
	if idx < 0 {
		t.Fatal("HUB_EXPERIENCE_CONTROLS has no spoke-pointer entry")
	}
	if window := html[idx : idx+140]; !strings.Contains(window, `tier: 'beginner'`) {
		t.Errorf("HUB_EXPERIENCE_CONTROLS['spoke-pointer'] must set tier 'beginner'; got:%s", window)
	}

	// The guidance itself must still be rendered by the callout, and it names
	// the same four actions the Beginner card's row menu offers
	// (BEGINNER_MENU_IDS), so the sentence stays true at the tier that shows it.
	for _, want := range []string{
		`SPOKE_POINTER_MENU_LINE`,
		`on your hive’s row to manage`,
		`<b>permissions</b>`,
		`<b>pause</b>`,
		`<b>funding</b>`,
		`<b>delete</b>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the row-menu guidance must stay in the shipped callout (%q missing)", want)
		}
	}
}

// max helper for TestHubExperienceTierReadOnlyBannerNotGated
func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
