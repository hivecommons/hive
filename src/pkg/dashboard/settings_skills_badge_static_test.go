package dashboard

import (
	"os"
	"strings"
	"testing"
)

// TestSettingsSkillsWarningBadgeMarkup proves the Settings entry point carries
// a warning count for skipped skill files, is hidden by default, and is driven
// only by a positive count. A skipped file is informational, never an error:
// the badge must not block or disable anything.
func TestSettingsSkillsWarningBadgeMarkup(t *testing.T) {
	body, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(body)
	for _, want := range []string{
		`id="oc-settings-btn"`,
		`id="oc-settings-skills-warn"`,
		`class="settings-skills-warn"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Settings badge markup missing %q", want)
		}
	}
	// The badge starts hidden and lives inside the Settings control.
	badge := `<span class="settings-skills-warn" id="oc-settings-skills-warn" hidden></span>`
	if !strings.Contains(html, badge) {
		t.Errorf("Settings badge must start hidden: %q not found", badge)
	}
	btn := jsFunctionBody(t, html, "function renderSettingsSkillsWarning(el, skills)")
	if !strings.Contains(btn, "skipped > 0") {
		t.Error("the badge must render only for a positive skipped count")
	}
	if !strings.Contains(btn, "el.hidden = false") || !strings.Contains(btn, "el.hidden = true") {
		t.Error("the badge must toggle hidden with the count")
	}
}
