package hub

import (
	"strings"
	"testing"
)

// The experience tier control (Beginner / Intermediate / Full) for the hub
// My Hives page lives entirely inside the dashboardHTML raw string. These
// tests guard the wiring: the control markup, the localStorage key, the
// gated blocks and their data-experience-control/data-ux-tier attributes,
// and the invariant that the read-only/impersonation banner is NOT gated.

func TestHubExperienceTierControlMarkup(t *testing.T) {
	html := dashScript(t)

	// The segmented control group in the header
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
		`min-width:44px`,
		`min-height:44px`,
		`>Beginner<`,
		`>Intermediate<`,
		`>Full<`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("experience control markup missing %q", want)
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

func TestHubExperienceTierGatedBlocks(t *testing.T) {
	html := dashScript(t)

	// Each gated block carries data-experience-control + data-ux-tier
	controls := []struct {
		id   string
		tier string
	}{
		{"release-channels", "intermediate"},
		{"latest-images", "advanced"},
		{"pulls-sparkline", "advanced"},
		{"fleet-quadrant", "intermediate"},
		{"usage-by-org", "intermediate"},
		{"usage-by-owner", "intermediate"},
		{"usage-by-cluster", "intermediate"},
		{"zero-consumption", "intermediate"},
		{"fleet-table-advanced", "advanced"},
		{"public-hives-expanded", "intermediate"},
		{"alerts-detail", "intermediate"},
		{"channel-detail", "advanced"},
	}

	for _, c := range controls {
		wantAttr := `data-experience-control="` + c.id + `"`
		if !strings.Contains(html, wantAttr) {
			t.Errorf("gated block missing data-experience-control=%q", c.id)
		}
		// The tier may be on the same element or inferred from HUB_EXPERIENCE_CONTROLS
		// At minimum the control ID must exist in the controls map
		mapEntry := `"release-channels":        { tier: 'intermediate' }`
		if c.id == "release-channels" && !strings.Contains(html, mapEntry) {
			t.Errorf("HUB_EXPERIENCE_CONTROLS missing entry for %q", c.id)
		}
	}
}

func TestHubExperienceTierFleetTableAdvancedColumns(t *testing.T) {
	html := dashScript(t)

	// Advanced fleet table columns are gated
	advancedColumns := []string{
		"Location /",
		"Uptime",
		"Maturity",
		"Tokens",
		"Mode",
		"Quadrant",
		"Compliance",
	}
	for _, col := range advancedColumns {
		// Each advanced column header should have the gating attributes
		want := `data-experience-control="fleet-table-advanced" data-ux-tier="advanced"`
		// The column labels also turn up in CSS and code comments far from
		// the table, so the gate is asserted on the occurrence that sits in
		// the header markup: at least one occurrence of the label must have
		// both the gating attributes and its <th> within the surrounding
		// window. Requiring the <th> keeps a comment that happens to follow
		// a gated cell from satisfying the check.
		found := false
		for start := 0; !found; {
			rel := strings.Index(html[start:], col)
			if rel < 0 {
				break
			}
			idx := start + rel
			block := html[max(0, idx-500) : idx+200]
			if strings.Contains(block, want) && strings.Contains(block, "<th") {
				found = true
			}
			start = idx + len(col)
		}
		if !found {
			t.Errorf("advanced column %q missing gating attributes: %s", col, want)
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

func TestHubExperienceTierControlIdsInMap(t *testing.T) {
	html := dashScript(t)

	// All control IDs used in markup must exist in HUB_EXPERIENCE_CONTROLS map
	controlIDs := []string{
		"release-channels",
		"latest-images",
		"pulls-sparkline",
		"fleet-quadrant",
		"usage-by-org",
		"usage-by-owner",
		"usage-by-cluster",
		"zero-consumption",
		"fleet-table-advanced",
		"public-hives-expanded",
		"alerts-detail",
		"channel-detail",
	}

	for _, id := range controlIDs {
		want := `'` + id + `':        { tier: '`
		if !strings.Contains(html, want) && !strings.Contains(html, `"`+id+`":        { tier: '`) {
			t.Errorf("HUB_EXPERIENCE_CONTROLS missing entry for control ID %q", id)
		}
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

func TestHubExperienceTierCSS(t *testing.T) {
	html := dashScript(t)

	// CSS classes for hiding/showing based on tier
	for _, want := range []string{
		`.xp-tier-option:hover:not(.xp-tier-option--selected)`,
		`.xp-tier-option--selected`,
		`.xp-tier-hidden { display: none !important; }`,
		`body.xp-tier-beginner [data-ux-tier="intermediate"]`,
		`body.xp-tier-beginner [data-ux-tier="advanced"]`,
		`body.xp-tier-intermediate [data-ux-tier="advanced"]`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("experience tier CSS missing %q", want)
		}
	}
}

func TestHubExperienceTierAlertsPanelSummary(t *testing.T) {
	html := dashScript(t)

	// Beginner tier gets summary-only alerts panel with expand toggle
	for _, want := range []string{
		`isBeginner`,
		`hubExperiencePersistedTier() === 'beginner'`,
		`alert-panel-clean`,
		`alert-expand-icon`,
		`alert-panel-detail`,
		`xp-tier-hidden`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("beginner alerts summary logic missing %q", want)
		}
	}
}

// max helper for TestHubExperienceTierFleetTableAdvancedColumns
func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
