package dashboard

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func dashboardTopbarHTML(t *testing.T) string {
	t.Helper()
	html := indexHTML(t)
	start := strings.Index(html, `<header id="oc-topbar"`)
	if start < 0 {
		t.Fatal("static dashboard is missing #oc-topbar")
	}
	end := strings.Index(html[start:], `</header>`)
	if end < 0 {
		t.Fatal("static dashboard topbar is not closed")
	}
	return html[start : start+end]
}

func TestNavbarChipElementsUseSharedClass(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	for _, id := range []string{
		"oc-drawer-toggle",
		"acmm-badge",
		"fleet-breaker-btn2",
		"feedback-bug-btn",
		"oc-settings-btn",
		"dashboard-custom-style-note",
		"oc-meeting-indicator",
		"oc-health",
		"welcome-topbar-btn",
		"oc-gh-avatar",
		"oc-gh-login-btn",
	} {
		re := regexp.MustCompile(`id="` + regexp.QuoteMeta(id) + `"[^>]*class="([^"]*)"|class="([^"]*)"[^>]*id="` + regexp.QuoteMeta(id) + `"`)
		m := re.FindStringSubmatch(topbar)
		if m == nil {
			t.Fatalf("topbar element #%s is missing", id)
		}
		classes := m[1]
		if classes == "" {
			classes = m[2]
		}
		if !strings.Contains(" "+classes+" ", " nav-chip ") {
			t.Errorf("topbar element #%s does not use shared nav-chip class: %q", id, classes)
		}
	}
}

func TestNavbarIconOnlyChipsHaveAccessibleNames(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	for _, id := range []string{"oc-drawer-toggle", "feedback-bug-btn", "oc-gh-avatar"} {
		re := regexp.MustCompile(`<[^>]+id="` + regexp.QuoteMeta(id) + `"[^>]*>`)
		tag := re.FindString(topbar)
		if tag == "" {
			t.Fatalf("topbar icon chip #%s is missing", id)
		}
		if !strings.Contains(tag, `title="`) {
			t.Errorf("icon-only chip #%s is missing title: %s", id, tag)
		}
		if !strings.Contains(tag, `aria-label="`) {
			t.Errorf("icon-only chip #%s is missing aria-label: %s", id, tag)
		}
	}
}

func TestNavbarStickyThreeZoneLayout(t *testing.T) {
	html := indexHTML(t)
	topbar := dashboardTopbarHTML(t)
	for _, want := range []string{
		`.oc-topbar {`,
		`position: fixed; top: var(--sp-0); left: var(--sidebar-w); right: auto;`,
		`--topbar-grid-columns: auto minmax(var(--topbar-center-min, 0px), 1fr) auto;`,
		`display: grid; grid-template-columns: var(--topbar-grid-columns); align-items: center;`,
		`width: 100%;`,
		`z-index: var(--navbar-sticky-z);`,
		`.oc-topbar-left { justify-self: start; max-width: 100%; font-size: var(--fs-base); color: var(--muted); display: flex; align-items: center; gap: var(--nav-chip-gap, 8px); min-width: 0; justify-content: flex-start; overflow: hidden; }`,
		`.oc-topbar-center { container: navbar-center / inline-size; position: relative; z-index: 1; justify-self: stretch; display: flex; align-items: center; justify-content: safe center; gap: var(--nav-chip-gap, 8px); min-width: 0; max-width: 100%; overflow: hidden; }`,
		`.oc-topbar-right { position: relative; z-index: 2; justify-self: end; max-width: 100%; display: flex; align-items: center; justify-content: flex-end; gap: var(--nav-chip-gap, 8px); min-width: 0; flex-wrap: nowrap; }`,
		`overflow-x: auto; overflow-y: hidden;`,
		`scroll-margin-top: calc(var(--navbar-sticky-height) + var(--sp-5));`,
		`#oc-drawer-backdrop {`,
		`.config-overlay { z-index: 10000; }`,
		`.dashboard-section-ghost { position:fixed; z-index:12000;`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("sticky navbar contract missing %q", want)
		}
	}
	topbarRuleRE := regexp.MustCompile(`(?s)\.oc-topbar\s*\{[^}]*\}`)
	topbarRules := topbarRuleRE.FindAllString(html, -1)
	gridTemplateCount := 0
	displayCount := 0
	for _, rule := range topbarRules {
		if strings.Contains(rule, `grid-template-columns:`) {
			gridTemplateCount++
		}
		if strings.Contains(rule, `display:`) {
			displayCount++
			if !strings.Contains(rule, `display: grid;`) {
				t.Fatalf("topbar display override is not grid: %s", rule)
			}
		}
	}
	if gridTemplateCount != 1 {
		t.Fatalf("topbar must have exactly one grid-template-columns declaration, found %d in %v", gridTemplateCount, topbarRules)
	}
	if displayCount != 1 {
		t.Fatalf("topbar must have exactly one display declaration, found %d in %v", displayCount, topbarRules)
	}
	if strings.Contains(html, `topbar.style.display = 'flex'`) || strings.Contains(html, `topbar.style.display = "flex"`) {
		t.Fatal("layout script must not override #oc-topbar display:flex; CSS owns the grid display")
	}
	for _, want := range []string{`class="oc-topbar-left"`, `class="oc-topbar-center"`, `class="oc-topbar-right"`} {
		if !strings.Contains(topbar, want) {
			t.Fatalf("topbar three-zone container missing %q", want)
		}
	}
	centerStart := strings.Index(topbar, `class="oc-topbar-center"`)
	rightStart := strings.Index(topbar, `class="oc-topbar-right"`)
	if centerStart < 0 || rightStart < 0 || centerStart > rightStart {
		t.Fatalf("topbar center/right zones are not ordered as expected")
	}
	center := topbar[centerStart:rightStart]
	right := topbar[rightStart:]
	for _, want := range []string{`id="fleet-breaker-wrap"`, `id="agent-navbar-upnext"`} {
		if !strings.Contains(center, want) {
			t.Errorf("topbar center zone missing %q", want)
		}
	}
	for _, want := range []string{`id="feedback-bug-btn"`, `class="nav-chip nav-chip--icon nav-chip--action layout-toggle"`, `id="oc-settings-btn"`, `id="oc-health"`, `id="welcome-topbar-btn"`, `id="oc-gh-avatar-wrap"`} {
		if !strings.Contains(right, want) {
			t.Errorf("topbar right zone missing %q", want)
		}
	}
	rightOrder := []string{
		`id="feedback-bug-btn"`,
		`class="nav-chip nav-chip--icon nav-chip--action layout-toggle"`,
		`id="oc-settings-btn"`,
		`id="oc-health"`,
		`id="welcome-topbar-btn"`,
		`id="oc-gh-avatar-wrap"`,
	}
	last := -1
	for _, want := range rightOrder {
		pos := strings.Index(right, want)
		if pos < 0 {
			t.Fatalf("topbar right zone missing %q", want)
		}
		if pos <= last {
			t.Fatalf("topbar right zone control %q is out of order", want)
		}
		last = pos
	}
}

// The theme control is a dropdown: the light/dark trigger keeps its one-click
// toggle, and its menu carries the View (experience), Coach and Skins entries
// that used to be separate nav chips. This pins the grouping so the bar does
// not drift back to one chip per action.
func TestNavbarThemeDropdownGroupsViewCoachAndSkins(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	wrapStart := strings.Index(topbar, `id="oc-theme-menu-wrap"`)
	if wrapStart < 0 {
		t.Fatal("topbar is missing #oc-theme-menu-wrap")
	}
	// The settings chip is the next control after the theme wrapper, so every
	// moved id must appear before it to count as inside the dropdown.
	settingsPos := strings.Index(topbar[wrapStart:], `id="oc-settings-btn"`)
	if settingsPos < 0 {
		t.Fatal("topbar is missing #oc-settings-btn after the theme wrapper")
	}
	themeBlock := topbar[wrapStart : wrapStart+settingsPos]
	for _, want := range []string{
		`id="oc-theme-menu"`,
		`class="avatar-menu theme-menu"`,
		`id="oc-theme-mode"`,
		`id="oc-theme-mode-label"`,
		`id="oc-xp-tier"`,
		`id="skin-coach-btn"`,
		`id="oc-skin-btn"`,
	} {
		if !strings.Contains(themeBlock, want) {
			t.Errorf("theme dropdown missing %q", want)
		}
	}
	// The light/dark rows were replaced by one toggle switch; the old explicit
	// rows must not linger.
	for _, gone := range []string{`id="oc-theme-light"`, `id="oc-theme-dark"`} {
		if strings.Contains(topbar, gone) {
			t.Errorf("topbar still carries the removed explicit theme row %q", gone)
		}
	}
	// Each moved entry now exists exactly once, and standalone chips do not
	// linger elsewhere in the top bar.
	for _, id := range []string{`id="oc-xp-tier"`, `id="skin-coach-btn"`, `id="oc-skin-btn"`} {
		if got := strings.Count(topbar, id); got != 1 {
			t.Fatalf("topbar must carry exactly one %s, found %d", id, got)
		}
		if strings.Index(topbar, id) < wrapStart {
			t.Errorf("%s must live inside the theme dropdown, found before it", id)
		}
	}
}

// The theme control is one segmented group of two independent buttons: the
// glyph toggles light/dark and never opens the menu; the chevron owns the menu
// popup. This pins both the split and the ARIA, so they cannot collapse back
// into a single button that does both on one click.
func TestNavbarThemeControlIsTwoSeparateButtons(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	wrapStart := strings.Index(topbar, `id="oc-theme-menu-wrap"`)
	if wrapStart < 0 {
		t.Fatal("topbar is missing #oc-theme-menu-wrap")
	}
	settingsPos := strings.Index(topbar[wrapStart:], `id="oc-settings-btn"`)
	if settingsPos < 0 {
		t.Fatal("topbar is missing #oc-settings-btn after the theme wrapper")
	}
	themeBlock := topbar[wrapStart : wrapStart+settingsPos]

	glyph := regexp.MustCompile(`<[^>]+id="oc-theme-btn"[^>]*>`).FindString(themeBlock)
	chevron := regexp.MustCompile(`<[^>]+id="oc-theme-menu-btn"[^>]*>`).FindString(themeBlock)
	if glyph == "" {
		t.Fatal("topbar is missing the #oc-theme-btn glyph button")
	}
	if chevron == "" {
		t.Fatal("topbar is missing the #oc-theme-menu-btn chevron button")
	}

	// Glyph: a plain layout toggle, not a popup trigger.
	if !strings.Contains(glyph, `class="nav-chip nav-chip--icon nav-chip--action layout-toggle"`) {
		t.Errorf("glyph button must keep the layout-toggle nav-chip classes: %s", glyph)
	}
	if !strings.Contains(glyph, `data-action="toggleLayout"`) {
		t.Errorf("glyph button must toggle the layout: %s", glyph)
	}
	for _, forbidden := range []string{`aria-haspopup`, `aria-expanded`, `aria-controls`} {
		if strings.Contains(glyph, forbidden) {
			t.Errorf("glyph toggle must not advertise a menu popup (%s): %s", forbidden, glyph)
		}
	}

	// Chevron: the menu trigger, never a layout toggle.
	if !strings.Contains(chevron, `aria-label="Theme and view menu"`) {
		t.Errorf("chevron button must be labelled \"Theme and view menu\": %s", chevron)
	}
	for _, want := range []string{`aria-haspopup="menu"`, `aria-expanded="false"`, `aria-controls="oc-theme-menu"`} {
		if !strings.Contains(chevron, want) {
			t.Errorf("chevron button missing %q: %s", want, chevron)
		}
	}
	if strings.Contains(chevron, `data-action="toggleLayout"`) {
		t.Errorf("chevron button must not toggle the layout: %s", chevron)
	}

	// Both are tagged for the untagged-control ratchet and both exist once.
	for _, tag := range []string{glyph, chevron} {
		if !strings.Contains(tag, `data-ux-tier="beginner"`) {
			t.Errorf("theme control button is missing data-ux-tier: %s", tag)
		}
	}
	for _, id := range []string{`id="oc-theme-btn"`, `id="oc-theme-menu-btn"`} {
		if got := strings.Count(topbar, id); got != 1 {
			t.Fatalf("topbar must carry exactly one %s, found %d", id, got)
		}
	}
}

// The menu's Theme section is a single toggle row (an on/off switch with the
// current mode named), backed by the hiveToggleThemeMode action that routes to
// the same persistence as an explicit choice.
func TestNavbarThemeMenuHasSingleModeToggle(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	row := regexp.MustCompile(`<[^>]+id="oc-theme-mode"[^>]*>`).FindString(topbar)
	if row == "" {
		t.Fatal("topbar is missing the #oc-theme-mode toggle row")
	}
	for _, want := range []string{
		`role="menuitemcheckbox"`,
		`aria-checked=`,
		`data-action="hiveToggleThemeMode"`,
		`data-ux-tier="beginner"`,
	} {
		if !strings.Contains(row, want) {
			t.Errorf("theme mode toggle row missing %q: %s", want, row)
		}
	}
	for _, want := range []string{`id="oc-theme-mode-label"`, `class="theme-mode-switch"`} {
		if !strings.Contains(topbar, want) {
			t.Errorf("theme mode toggle missing %q", want)
		}
	}
}

// The View tier control is a full-width segmented grid: three equal cells that
// cannot overlap at any label length or popover width, with an ellipsized label
// and a title tooltip per cell. The CSS pins the equal columns and the ellipsis
// rules; the markup pins the per-option titles so a clipped label still reads
// in full on hover.
func TestNavbarThemeTierSelectorUsesEqualSegments(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	group := regexp.MustCompile(`<div class="xp-tier-segmented"[^>]*>`).FindString(topbar)
	if group == "" {
		t.Fatal("topbar is missing the .xp-tier-segmented group")
	}
	for _, want := range []string{
		`role="radiogroup"`,
		`aria-label="View level"`,
		`aria-describedby="oc-xp-tier-caption"`,
	} {
		if !strings.Contains(group, want) {
			t.Errorf("segmented group missing %q: %s", want, group)
		}
	}

	options := []struct{ tier, label string }{
		{"beginner", "Beginner"},
		{"intermediate", "Intermediate"},
		{"advanced", "Advanced"},
	}
	for _, opt := range options {
		tag := regexp.MustCompile(`<button[^>]*data-xp-tier-option="` + opt.tier + `"[^>]*>`).FindString(topbar)
		if tag == "" {
			t.Fatalf("theme menu is missing the %q tier option", opt.tier)
		}
		for _, want := range []string{
			`class="xp-tier-option"`,
			`role="radio"`,
			`aria-checked="false"`,
			`tabindex="-1"`,
			`data-ux-tier="beginner"`,
			`data-action="setExperienceTier" data-arg0="` + opt.tier + `"`,
			`title="` + opt.label + `"`,
		} {
			if !strings.Contains(tag, want) {
				t.Errorf("tier option %q missing %q: %s", opt.tier, want, tag)
			}
		}
	}

	raw, err := os.ReadFile("static-src/css/topbar.css")
	if err != nil {
		t.Fatalf("reading static-src/css/topbar.css: %v", err)
	}
	css := string(raw)
	// A CSS grid with three minmax(0, 1fr) columns is what makes the cells
	// equal and non-overflowing: each cell is exactly a third of the popover
	// and can shrink below its label's min-content width.
	seg := cssDeclarationBlock(t, css, ".xp-tier-segmented")
	for _, want := range []string{
		"display: grid",
		"grid-template-columns: repeat(3, minmax(0, 1fr))",
	} {
		if !strings.Contains(seg, want) {
			t.Errorf(".xp-tier-segmented must declare %q: %s", want, seg)
		}
	}
	// Ellipsis keeps a long label (Advanced's "Full console" at L6) inside its
	// own cell instead of inking over the neighbouring one.
	option := cssDeclarationBlock(t, css, ".xp-tier-option")
	for _, want := range []string{
		"min-width: 0",
		"overflow: hidden",
		"text-overflow: ellipsis",
		"white-space: nowrap",
	} {
		if !strings.Contains(option, want) {
			t.Errorf(".xp-tier-option must declare %q: %s", want, option)
		}
	}
}

// cssDeclarationBlock returns the body of the first `selector { ... }` rule in
// css, so a test can pin the declarations of one class without a CSS parser.
func cssDeclarationBlock(t *testing.T, css, selector string) string {
	t.Helper()
	start := strings.Index(css, selector+" {")
	if start < 0 {
		t.Fatalf("css is missing the %s rule", selector)
	}
	end := strings.Index(css[start:], "}")
	if end < 0 {
		t.Fatalf("css rule %s is not closed", selector)
	}
	return css[start : start+end]
}

// The Skins row in the theme menu carries a label span the runtime fills with
// the current look from the /api/skins selection, and it reads as a menu row
// that opens a list: button role, menu popup ARIA, and a caret on the right.
func TestNavbarSkinsRowCarriesCurrentSkinLabel(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	start := regexp.MustCompile(`<button[^>]+id="oc-skin-btn"`).FindStringIndex(topbar)
	if start == nil {
		t.Fatal("topbar is missing #oc-skin-btn")
	}
	end := strings.Index(topbar[start[0]:], "</button>")
	if end < 0 {
		t.Fatal("#oc-skin-btn is not closed")
	}
	btn := topbar[start[0] : start[0]+end]
	for _, want := range []string{
		`data-action="toggleSkinMenu"`,
		`class="avatar-menu-item avatar-menu-item--submenu"`,
		`role="menuitem"`,
		`aria-haspopup="menu"`,
		`aria-expanded="false"`,
		`aria-controls="oc-skin-menu"`,
		`class="avatar-menu-item__text" id="oc-skin-btn-label"`,
		`class="avatar-menu-item__caret" aria-hidden="true"`,
	} {
		if !strings.Contains(btn, want) {
			t.Errorf("skins row missing %q: %s", want, btn)
		}
	}
	// The caret is the last child, so it sits at the row's right edge after the
	// shrinkable label rather than before it.
	if caret, label := strings.Index(btn, `avatar-menu-item__caret`), strings.Index(btn, `id="oc-skin-btn-label"`); caret < label {
		t.Errorf("skins row caret must follow the label: %s", btn)
	}

	raw, err := os.ReadFile("static-src/css/topbar.css")
	if err != nil {
		t.Fatalf("reading static-src/css/topbar.css: %v", err)
	}
	css := string(raw)
	row := cssDeclarationBlock(t, css, ".avatar-menu-item--submenu")
	for _, want := range []string{"display: flex", "align-items: center"} {
		if !strings.Contains(row, want) {
			t.Errorf(".avatar-menu-item--submenu must declare %q: %s", want, row)
		}
	}
	// The label is the only shrinkable child: a long skin name ellipsizes
	// before the caret instead of widening or overflowing the menu.
	labelRule := cssDeclarationBlock(t, css, ".avatar-menu-item--submenu .avatar-menu-item__text")
	for _, want := range []string{"flex: 1 1 auto", "min-width: 0", "overflow: hidden", "text-overflow: ellipsis"} {
		if !strings.Contains(labelRule, want) {
			t.Errorf("skins row label must declare %q: %s", want, labelRule)
		}
	}
	caretRule := cssDeclarationBlock(t, css, ".avatar-menu-item--submenu .avatar-menu-item__caret")
	if !strings.Contains(caretRule, "flex: 0 0 auto") {
		t.Errorf("skins row caret must not shrink: %s", caretRule)
	}
}

// Code activity and the GitHub API budget indicator moved out of the top bar
// into the account (avatar) menu, keeping their ids and hidden-until-data
// behavior.
func TestNavbarCodeActivityAndBudgetLiveInAvatarMenu(t *testing.T) {
	topbar := dashboardTopbarHTML(t)
	avatarStart := strings.Index(topbar, `id="oc-gh-avatar-wrap"`)
	if avatarStart < 0 {
		t.Fatal("topbar is missing #oc-gh-avatar-wrap")
	}
	avatarBlock := topbar[avatarStart:]
	for _, want := range []string{
		`id="oc-gh-menu-activity"`,
		`id="oc-matrix-tab" href="?kiosk=1&amp;view=reader"`,
		`class="avatar-menu-item gh-budget-chip" id="oc-gh-budget"`,
	} {
		if !strings.Contains(avatarBlock, want) {
			t.Errorf("avatar menu missing moved activity entry %q", want)
		}
	}
	for _, id := range []string{`id="oc-matrix-tab"`, `id="oc-gh-budget"`} {
		if got := strings.Count(topbar, id); got != 1 {
			t.Fatalf("topbar must carry exactly one %s, found %d", id, got)
		}
		if strings.Index(topbar, id) < avatarStart {
			t.Errorf("%s must live inside the avatar menu, found before it", id)
		}
	}
	// The navbar surfaces are gone: these ids are no longer standalone chips.
	if strings.Contains(topbar[:avatarStart], `id="oc-matrix-tab"`) {
		t.Error("Code activity must not remain a standalone nav chip")
	}
	if strings.Contains(topbar[:avatarStart], `id="oc-gh-budget"`) {
		t.Error("GitHub API budget indicator must not remain a standalone nav chip")
	}
}

func TestNavbarRemovedChipSpecificMetricOverrides(t *testing.T) {
	html := indexHTML(t)
	for _, forbidden := range []string{
		`class="hv-btn btn-secondary btn-sm feedback-bug-btn"`,
		`class="hv-btn btn-icon btn-sm layout-toggle" data-action="toggleLayout"`,
		`class="hv-btn btn-secondary btn btn-primary" id="welcome-topbar-btn"`,
		`#fleet-breaker-btn2 {
      --component-status`,
		`.oc-health-badge { padding:`,
		`.toast-action { margin-left: 10px; padding:`,
	} {
		if strings.Contains(html, forbidden) {
			t.Errorf("static dashboard still contains navbar-specific metric override/legacy class %q", forbidden)
		}
	}
	cssBytes, err := staticFS.ReadFile("static/components.css")
	if err != nil {
		t.Fatalf("reading embedded static/components.css: %v", err)
	}
	componentsCSS := string(cssBytes)
	tokenBytes, err := staticFS.ReadFile("static/tokens.css")
	if err != nil {
		t.Fatalf("reading embedded static/tokens.css: %v", err)
	}
	tokenCSS := string(tokenBytes)
	for _, want := range []string{
		`--nav-chip-h: 28px;`,
		`--nav-chip-radius: 999px;`,
		`--nav-chip-border: 1px;`,
		`--nav-chip-font-size: var(--fs-sm);`,
	} {
		if !strings.Contains(tokenCSS, want) {
			t.Errorf("shared navbar chip tokens are missing %q", want)
		}
	}
	for _, want := range []string{
		`.nav-chip {`,
		`.nav-chip--status`,
		`.nav-chip--action`,
		`.nav-chip--icon`,
		`.nav-chip--primary`,
		`.nav-chip--level`,
	} {
		if !strings.Contains(componentsCSS, want) {
			t.Errorf("shared navbar chip CSS is missing %q", want)
		}
	}
}

// The left zone clips overflow, so a negative start margin on anything inside
// it cuts that chip off. #oc-drawer-toggle kept the -10px it had as a bare
// glyph after #10140 made it a bordered chip, and phones showed the menu
// button with its left edge missing.
func TestNavbarLeftZoneChipsHaveNoNegativeStartMargin(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(html, `.oc-topbar-left { justify-self: start;`) || !strings.Contains(html, `justify-content: flex-start; overflow: hidden; }`) {
		t.Fatal("left topbar zone rule changed; recheck whether it still clips overflow")
	}
	ruleRE := regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)
	negRE := regexp.MustCompile(`margin(-left|-inline-start)?\s*:\s*-`)
	leftZone := []string{"#oc-drawer-toggle", "#oc-project-name", ".oc-project-title", "#acmm-badge", ".oc-topbar-left"}
	for _, m := range ruleRE.FindAllStringSubmatch(html, -1) {
		selector, body := m[1], m[2]
		for _, id := range leftZone {
			if strings.Contains(selector, id) && negRE.MatchString(body) {
				t.Errorf("rule for %s pulls a left-zone chip outside the clipping box: %s{%s}", id, strings.TrimSpace(selector), body)
			}
		}
	}
}

// `.nav-chip { display: inline-flex }` outranks the UA `[hidden]` rule, so a
// top-bar chip hidden while it has nothing to say painted as an empty pill
// unless it had its own `[hidden]` override. #oc-meeting-indicator had none
// and showed as a blank chip whenever no meeting was live. One catch-all
// covers every top-bar chip, including the ones that start hidden.
func TestTopbarHiddenChipsNeverRenderEmpty(t *testing.T) {
	if !strings.Contains(indexHTML(t), `.oc-topbar .nav-chip[hidden] { display: none; }`) {
		t.Fatal("static dashboard is missing the top-bar `.nav-chip[hidden]` override")
	}
	topbar := dashboardTopbarHTML(t)
	tagRE := regexp.MustCompile(`<[a-z]+\b[^>]*\bclass="[^"]*\bnav-chip\b[^"]*"[^>]*>`)
	hiddenRE := regexp.MustCompile(`\shidden[\s>]`)
	idRE := regexp.MustCompile(`\bid="([^"]+)"`)
	var hidden []string
	for _, tag := range tagRE.FindAllString(topbar, -1) {
		if !hiddenRE.MatchString(tag) {
			continue
		}
		if m := idRE.FindStringSubmatch(tag); m != nil {
			hidden = append(hidden, m[1])
		}
	}
	if !slices.Contains(hidden, "oc-meeting-indicator") {
		t.Fatalf("#oc-meeting-indicator no longer starts hidden in the top bar; hidden chips: %v", hidden)
	}
}
