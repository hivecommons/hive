package dashboard

import (
	"strings"
	"testing"
)

// TestGitHubAPIBudgetChipWiring pins the top-bar GitHub API budget chip
// (#23151): hidden until a core reading arrives, re-rendered with every rate
// limit reading (status and the /api/gh-rate-limits poll, which carries the
// projection), built without innerHTML, shown at every experience tier, and
// opening the Diagnostics budget card on click, or saying where it is when the
// viewer's layer hides Diagnostics. gh_budget_chip.test.js covers the words
// and colours.
func TestGitHubAPIBudgetChipWiring(t *testing.T) {
	html := indexHTML(t)
	topbar := dashboardTopbarHTML(t)
	right := topbar[strings.Index(topbar, `class="oc-topbar-right"`):]
	// The indicator moved into the account menu; it keeps its id, marker class
	// and data-action, but renders as a menu item now.
	avatar := right[strings.Index(right, `id="oc-gh-avatar-wrap"`):]
	for _, want := range []string{
		`class="avatar-menu-item gh-budget-chip" id="oc-gh-budget"`,
		`data-action="openGhBudgetDiagnostics"`,
	} {
		if !strings.Contains(avatar, want) {
			t.Fatalf("account menu missing budget indicator %q", want)
		}
	}
	if strings.Count(topbar, `id="oc-gh-budget"`) != 1 {
		t.Fatalf("budget indicator must exist exactly once, found %d", strings.Count(topbar, `id="oc-gh-budget"`))
	}
	i := strings.Index(html, `id="oc-gh-budget"`)
	tag := html[strings.LastIndex(html[:i], "<button") : strings.Index(html[i:], ">")+i]
	if !strings.Contains(tag, " hidden") {
		t.Fatalf("budget chip must be hidden until a reading arrives: %s", tag)
	}
	if !strings.Contains(tag, `data-ux-tier="beginner"`) {
		t.Fatalf("budget chip must show at every experience tier: %s", tag)
	}
	for _, want := range []string{
		"@container oc-topbar (max-width: 1750px) {\n      #oc-gh-budget .nav-chip__label { display: none; }", // widened from 1000px for #23279
		// The tablet band (641-1024px, #28376) carries the budget label hide
		// as its last rule, right after the other icon-only chip labels.
		"#welcome-topbar-btn .nav-chip__label { display: none; }\n      #oc-gh-budget .nav-chip__label { display: none; }\n    }",
		"body.onboarding-gate-open #oc-gh-budget,",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("budget chip CSS missing %q", want)
		}
	}

	if render := jsFunc(t, html, "renderGhRateLimits"); !strings.Contains(render, "renderGhBudgetChip(ghRateLimits)") {
		t.Fatalf("renderGhRateLimits must update the budget chip:\n%s", render)
	}
	if merge := jsFunc(t, html, "maybeRefreshGhRateLimits"); !strings.Contains(merge, "projection: fresh.projection || null") {
		t.Fatalf("the rate limit poll must carry the projection into the status snapshot:\n%s", merge)
	}
	chip := jsFunc(t, html, "renderGhBudgetChip")
	if !strings.Contains(chip, "ghBudgetModel(ghRate)") || strings.Contains(chip, "innerHTML") {
		t.Fatalf("renderGhBudgetChip must render ghBudgetModel without innerHTML:\n%s", chip)
	}
	open := jsFunc(t, html, "openGhBudgetDiagnostics")
	for _, want := range []string{"xp-section-hidden", "showToast(", "ocNavigate('debug-section')", "gh-api-budget-panel", "scrollIntoView"} {
		if !strings.Contains(open, want) {
			t.Fatalf("openGhBudgetDiagnostics missing %q:\n%s", want, open)
		}
	}
	panel := jsFunc(t, html, "renderGitHubAPIBudgetPanel")
	for _, want := range []string{"ghBudgetModel(ghRate)", `id="gh-api-budget-pace"`, `id="gh-api-budget-recent"`, "ghApiBudgetHelpMark('burn'"} {
		if !strings.Contains(panel, want) {
			t.Fatalf("budget card missing projection row %q:\n%s", want, panel)
		}
	}
}
