package dashboard

import (
	"strings"
	"testing"
)

// TestFirstTimeGateChromeIsScoped pins the getting-started gate's chrome
// removal (first-timer mode) to the body.onboarding-gate-open scope. The gate
// is the only first screen: the sidebar gutter must not survive as an empty
// left column, the top bar must span the viewport, the warning banners, the
// channel/"Last upgrade" strip, the agent chips and the chat launcher must be
// gone, and the gate must scroll when its content is taller than the viewport.
// Every rule is scoped to the gate class so a normal dashboard keeps all of it.
func TestFirstTimeGateChromeIsScoped(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		// Full-width page and full-width top bar, beating /api/theme.css's
		// layout guard (which pins the bar to --sidebar-w with !important).
		"body.onboarding-gate-open {\n  --onboarding-gate-top:",
		"--onboarding-gate-gutter: var(--sp-6);",
		"html body.onboarding-gate-open #oc-topbar.oc-topbar {\n  left: var(--sp-0) !important;\n  right: var(--sp-0) !important;\n  width: 100% !important;\n  max-width: 100% !important;",
		// Agent status chips (fleet breaker + supervisor/reviewer/scanner).
		"html body.onboarding-gate-open #oc-topbar.oc-topbar > .oc-topbar-center {\n  display: none !important;\n}",
		// Warning/error banners and the channel/"Last upgrade" strip.
		"body.onboarding-gate-open #dash-notices,",
		// Chat launcher.
		"body.onboarding-gate-open .hive-chat-fab,",
		// Scrollable gate with a reduced top inset, and roomy sections.
		"body.onboarding-gate-open .onboarding-gate {\n  margin: var(--sp-0) auto;\n  max-height: calc(100dvh - var(--onboarding-gate-top) - var(--onboarding-gate-gutter));\n  overflow-y: auto;",
		"body.onboarding-gate-open .onboarding-gate-card {\n  gap: var(--sp-6);\n  margin: var(--sp-0) auto;\n}",
		"body.onboarding-gate-open .onboarding-gate-optional {\n  padding: var(--sp-5) var(--sp-6);",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("first-timer gate CSS missing %q", want)
		}
	}

	// The top bar keeps exactly the permitted chips; none of these may be in a
	// gate-scoped display:none rule.
	for _, keep := range []string{
		"#oc-settings-btn",
		"#acmm-badge",
		"#oc-gh-avatar-wrap",
		"#oc-help-menu-wrap",
		"#background-activity",
		"#oc-project-name",
	} {
		for _, scope := range []string{"body.onboarding-gate-open " + keep, "body.onboarding-gate-open" + keep} {
			if strings.Contains(html, scope) {
				t.Fatalf("first-timer gate CSS must keep %s, but a gate-scoped rule hides it", keep)
			}
		}
	}

	// Scoping check: nothing here may hide the chrome on a normal dashboard.
	for _, unscoped := range []string{
		"#dash-notices { display: none",
		".hive-chat-fab { display: none",
	} {
		if strings.Contains(html, unscoped) {
			t.Fatalf("normal dashboards must keep their chrome, found unscoped %q", unscoped)
		}
	}

	// The permitted chips still exist in the top bar markup.
	topbar := dashboardTopbarHTML(t)
	for _, id := range []string{`id="oc-settings-btn"`, `id="acmm-badge"`, `id="oc-gh-avatar-wrap"`, `id="oc-help-menu-wrap"`, `id="background-activity"`, `id="oc-project-name"`} {
		if !strings.Contains(topbar, id) {
			t.Fatalf("top bar is missing first-timer-visible chip %q", id)
		}
	}
}
