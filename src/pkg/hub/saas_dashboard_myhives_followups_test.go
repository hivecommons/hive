package hub

import (
	"regexp"
	"strings"
	"testing"
)

// Follow-ups on the hub My Hives experience work (PR #24418): provision
// banner acknowledgement persistence, the skin control's move into the
// navbar, latest-images tier gating, and the typography/color token
// ratchet. All of it lives inside the dashboardHTML raw string, so these
// tests pin markup and script wiring the Go compiler cannot see.

// myHivesSectionMarkup returns the static My Hives section: from the
// content wrapper to the admin NPS block that follows the public hives
// list. Script-side rendering (banners, fleet rows, usage tables) is
// asserted separately against the whole document.
func myHivesSectionMarkup(t *testing.T) string {
	t.Helper()
	html := dashScript(t)
	start := strings.Index(html, `<div class="content">`)
	if start < 0 {
		t.Fatal("dashboard is missing the My Hives content wrapper")
	}
	end := strings.Index(html[start:], `id="nps-section"`)
	if end < 0 {
		t.Fatal("My Hives section end marker (nps-section) not found")
	}
	return html[start : start+end]
}

// TestProvisionBannerDismissalKeyIsIdentityPlusViewer pins the dismissal
// key shape: request identity (org/repo plus the requested_at filing
// epoch) and the viewer's login, with NO status. Keying on status was the
// re-raise bug: dismissing "pending" and flipping to "approved" changed
// the key and brought the banner back.
func TestProvisionBannerDismissalKeyIsIdentityPlusViewer(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`function provisionBannerKey(`,
		`function provisionBannerEpoch(`,
		// The epoch: ProvisionRequest has no id, so the filing timestamp
		// distinguishes a re-filed request from the denied one it replaced.
		`String(req.requested_at || '')`,
		// Identity + epoch + viewer login, and nothing else.
		`provisionBannerEpoch(req) + ':' + (_currentUser || '')`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("provision banner dismissal key logic missing %q", want)
		}
	}
	// The status must not leak into the key: the key builder must not read
	// the request status at all.
	keyStart := strings.Index(html, `function provisionBannerKey(`)
	keyEnd := strings.Index(html[keyStart:], `function provisionRequestAssigned(`)
	if keyStart < 0 || keyEnd < 0 {
		t.Fatal("provision banner key/assignment helpers not found")
	}
	keyBody := html[keyStart : keyStart+keyEnd]
	if strings.Contains(keyBody, `status`) {
		t.Error("provision banner dismissal key must not embed the request status")
	}
}

// TestProvisionBannerStartsHiddenAndApprovedIsTerminal pins two hide
// paths: the banner starts display:none in markup (no flash before JS),
// and an approved request whose hive has been assigned hides outright -
// its copy promises assignment "shortly" and goes stale once the hive is
// in the viewer's My Hives list.
func TestProvisionBannerStartsHiddenAndApprovedIsTerminal(t *testing.T) {
	html := dashScript(t)
	if !strings.Contains(html, `id="provision-request-banner" style="display:none"`) {
		t.Error("provision banner must start hidden in markup so it cannot flash before JS runs")
	}
	for _, want := range []string{
		`renderProvisionRequestBanner(data.my_provision_request || null, data.hives || [])`,
		`function provisionRequestAssigned(`,
		`if (provisionRequestAssigned(req, hives)) { el.style.display = 'none'; return; }`,
		// Pool placeholders are inventory, never an assignment.
		`indexOf('available-') === 0`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("provision banner assignment handling missing %q", want)
		}
	}
}

// TestProvisionBannerDeniedWithoutEpochShowsAgain: a legacy record with no
// requested_at cannot tell a re-filed request from the denied one it
// replaced, so a dismissal must not swallow it.
func TestProvisionBannerDeniedWithoutEpochShowsAgain(t *testing.T) {
	html := dashScript(t)
	want := `if (status === 'denied' && !epoch) suppressed = false;`
	if !strings.Contains(html, want) {
		t.Error("a denied request with no filing epoch must ignore dismissals and show again")
	}
}

// TestHubSkinControlLivesInNavbar: the skin control moved from the My
// Hives body into the header chip group, next to the experience tier
// control, with the picker popover, aria wiring, keyboard operation and
// storage key preserved, and no duplicate left in the body.
func TestHubSkinControlLivesInNavbar(t *testing.T) {
	html := dashScript(t)
	headerStart := strings.Index(html, `<header class="site-header">`)
	headerEnd := strings.Index(html[headerStart:], `</header>`)
	if headerStart < 0 || headerEnd < 0 {
		t.Fatal("dashboard is missing the site header")
	}
	header := html[headerStart : headerStart+headerEnd]
	// The skin control now lives inside the single settings popover in the
	// navbar (one gear button, one entry point), not as its own chip row.
	if !strings.Contains(header, `id="hub-skins-section"`) {
		t.Error("skins section must live inside the navbar settings popover")
	}
	for _, want := range []string{
		`id="hub-skin-change"`,
		`aria-expanded="false" aria-controls="hub-skin-picker"`,
		`id="hub-skin-picker" class="hub-skin-picker" hidden`,
	} {
		if !strings.Contains(header, want) {
			t.Errorf("navbar skin control missing %q", want)
		}
	}
	// No duplicate control row left in the My Hives body.
	if body := myHivesSectionMarkup(t); strings.Contains(body, `hub-skins-section`) {
		t.Error("skin control still renders in the My Hives body; the settings popover copy must be the only one")
	}
	// Storage key and keyboard operation preserved. Escape is handled by the
	// settings popover's keydown handler, which unwinds the skins sub-picker
	// first and then the popover itself.
	for _, want := range []string{
		`'hive.skin.selected.hub'`,
		`hubSkinTogglePicker(false);`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("skin control wiring missing %q", want)
		}
	}
	// Phone width: the gear drops its word and the chip group wraps instead
	// of adding a second row; the popover is viewport-clamped.
	collapse := `.hub-settings-btn span:last-child { display: none; }`
	if !strings.Contains(html, collapse) {
		t.Error("settings button must collapse to the gear glyph at phone width")
	}
}

// TestLatestImagesVisibleInFullTierOnly: the latest-images block is gated
// advanced, so Beginner and Intermediate both hide it, and no image-hash
// text (the latest-image-sha line) reaches the beginner rendering path -
// it sits inside the release-channels block gated intermediate.
func TestLatestImagesVisibleInFullTierOnly(t *testing.T) {
	html := dashScript(t)
	// The block itself is advanced-gated and starts hidden.
	latestIdx := strings.Index(html, `id="hub-latest-images"`)
	if latestIdx < 0 {
		t.Fatal("latest-images block not found")
	}
	block := html[latestIdx-300 : latestIdx+300]
	if !strings.Contains(block, `data-ux-tier="advanced"`) {
		t.Error("latest-images block must be gated data-ux-tier=advanced (Full only)")
	}
	if !strings.Contains(block, `display:none`) {
		t.Error("latest-images block must start display:none")
	}
	// Beginner hides both intermediate and advanced tiers; intermediate
	// hides advanced. That is what keeps the block out of Beginner AND
	// Intermediate.
	for _, want := range []string{
		`body.xp-tier-beginner [data-ux-tier="intermediate"]`,
		`body.xp-tier-beginner [data-ux-tier="advanced"]`,
		`body.xp-tier-intermediate [data-ux-tier="advanced"]`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("tier gating CSS missing %q", want)
		}
	}
	// The image-hash line must sit inside an intermediate-gated container,
	// never a beginner-visible one.
	shaIdx := strings.Index(html, `id="latest-image-sha"`)
	if shaIdx < 0 {
		t.Fatal("latest-image-sha element not found")
	}
	enclosing := html[maxInt(0, shaIdx-600):shaIdx]
	if !strings.Contains(enclosing, `data-ux-tier="intermediate"`) {
		t.Error("image-hash text must live inside the intermediate-gated release-channels block")
	}
	if strings.Contains(enclosing, `data-ux-tier="beginner"`) {
		t.Error("image-hash text must not sit in a beginner-gated container")
	}
}

// TestMyHivesMarkupUsesFontTokensOnly: no literal font-size survives in
// the My Hives section markup; every size comes from a --fs-* token.
func TestMyHivesMarkupUsesFontTokensOnly(t *testing.T) {
	section := myHivesSectionMarkup(t)
	re := regexp.MustCompile(`font-size:\s*[0-9.]+(px|rem)`)
	if m := re.FindString(section); m != "" {
		t.Errorf("literal font-size %q remains in the My Hives section markup; use an --fs-* token", m)
	}
}

// TestProvisionBannerColorsFromVariables: the provision banner's status
// colors come from the semantic --hub-* variables (which follow the
// ADR-0018 status tokens and so work in light mode), not hardcoded rgba()
// values.
func TestProvisionBannerColorsFromVariables(t *testing.T) {
	html := dashScript(t)
	start := strings.Index(html, `function renderProvisionRequestBanner(`)
	if start < 0 {
		t.Fatal("renderProvisionRequestBanner not found")
	}
	end := strings.Index(html[start:], `// normalizeProvisionStatus`)
	if end < 0 {
		t.Fatal("renderProvisionRequestBanner end marker not found")
	}
	body := html[start : start+end]
	for _, want := range []string{
		`var(--hub-success-bg)`,
		`var(--hub-danger-bg)`,
		`var(--hub-warning-bg)`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("provision banner status colors must come from %q", want)
		}
	}
	if strings.Contains(body, `rgba(`) {
		t.Error("provision banner still hardcodes rgba() status colors")
	}
	// The semantic variables themselves must be defined on :root.
	for _, want := range []string{
		`--hub-success-bg:`,
		`--hub-danger-bg:`,
		`--hub-warning-bg:`,
		`--hub-info-bg:`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("semantic banner color variable %q is not defined", want)
		}
	}
}

// max is also defined in saas_dashboard_experience_tiers_test.go; the
// duplicate is kept local so each file stays standalone.
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
