package dashboard

import (
	"regexp"
	"strings"
	"testing"
)

// TestPoweredByBadges20675 pins the "Powered by" credits in the generated
// dashboard (#20675): Customers credits Colony, the meetings surfaces
// (Meetings with its live panel, Calendar, and the Meetings and Meeting
// attendee settings tabs) credit Quorum, and Inception keeps Spektacular.
func TestPoweredByBadges20675(t *testing.T) {
	html := indexHTML(t)
	projects := map[string]string{
		"spektacular": `spektacular: Object.freeze({ name: 'Spektacular', url: 'https://github.com/jumppad-labs/spektacular' })`,
		"colony":      `colony: Object.freeze({ name: 'Colony', url: 'https://github.com/hivecommons/colony' })`,
		"quorum":      `quorum: Object.freeze({ name: 'Quorum', url: 'https://github.com/hivecommons/quorum' })`,
	}
	for key, want := range projects {
		if !strings.Contains(html, want) {
			t.Errorf("POWERED_BY_PROJECTS is missing %s: %q", key, want)
		}
	}
	// The badge reuses the Spektacular markup: a dash-card-badge link that
	// opens in a new tab without an opener and never toggles the section.
	if !strings.Contains(html, `'<a class="dash-card-badge" href="' + p.url + '" target="_blank" rel="noopener noreferrer" data-stop="1" title="' + p.name + ' project">⚡ Powered by ' + p.name + '</a>'`) {
		t.Error("poweredByBadgeHtml no longer renders the shared dash-card-badge link markup")
	}
	sectionProject := map[string]string{
		"customers-section": "colony",
		"meetings-section":  "quorum",
		"calendar-section":  "quorum",
		"sessions-section":  "spektacular",
	}
	for section, key := range sectionProject {
		re := regexp.MustCompile(`'` + regexp.QuoteMeta(section) + `': \{[^\n]*badgeHtml: poweredByBadgeHtml\('([a-z]+)'\)`)
		m := re.FindStringSubmatch(html)
		if m == nil {
			t.Errorf("%s header has no Powered by badge", section)
			continue
		}
		if m[1] != key {
			t.Errorf("%s header credits %q, want %q", section, m[1], key)
		}
	}
	for _, want := range []string{
		`<h3>Meetings ' + poweredByBadgeHtml('quorum') + '</h3>`,
		`<h3>Meeting attendee ' + poweredByBadgeHtml('quorum') + '</h3>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings header is missing the Quorum credit: %q", want)
		}
	}
}
