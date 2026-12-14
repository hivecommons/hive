package dashboard

import (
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
		`id="oc-theme-light"`,
		`id="oc-theme-dark"`,
		`id="oc-xp-tier"`,
		`id="skin-coach-btn"`,
		`id="oc-skin-btn"`,
	} {
		if !strings.Contains(themeBlock, want) {
			t.Errorf("theme dropdown missing %q", want)
		}
	}
	// The trigger keeps the one-click toggle and advertises the menu.
	if !strings.Contains(themeBlock, `class="nav-chip nav-chip--icon nav-chip--action layout-toggle" id="oc-theme-btn"`) {
		t.Error("theme trigger must keep the layout-toggle one-click toggle class/id")
	}
	for _, want := range []string{`aria-haspopup="menu"`, `aria-expanded="false"`, `aria-controls="oc-theme-menu"`} {
		if !strings.Contains(themeBlock, want) {
			t.Errorf("theme trigger missing %q", want)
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
	leftZone := []string{"#oc-drawer-toggle", "#oc-project-name", ".oc-project-title", "#acmm-badge", "#background-activity", ".oc-topbar-left"}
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
