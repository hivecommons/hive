package dashboard

import (
	"strings"
	"testing"
)

// TestMeetingsCompanionTokenLink pins the way from the dashboard to the
// companion token page (hivecommons/hive#27612): a link in the Meetings
// section, outside the owner-only panel, shown to owner and read-write users
// while GET /api/companion/info says meetings are enabled.
func TestMeetingsCompanionTokenLink(t *testing.T) {
	html := indexHTML(t)
	section := strings.Index(html, `id="meetings-section"`)
	link := strings.Index(html, `<a href="`+companionTokenPagePath+`" target="_blank" rel="noopener">Desktop companion token</a>`)
	panel := strings.Index(html, `id="meetings-panel"`)
	if section < 0 || link < section || panel < link {
		t.Fatalf("the companion token link must sit in the Meetings section, before the panel: section=%d link=%d panel=%d", section, link, panel)
	}
	for _, want := range []string{
		`id="meetings-companion-link" class="muted-xs" hidden`,
		`if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'read-write')) { link.hidden = true; return; }`,
		`await fetch('/api/companion/info');`,
		`link.hidden = !r.ok;`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("companion token link wiring missing %q", want)
		}
	}
	call := strings.Index(html, `refreshMeetingsCompanionLink().catch(console.error);`)
	ownerGate := strings.Index(html, `Meetings are visible to the hive owner only.`)
	if call < 0 || ownerGate < call {
		t.Errorf("the link must refresh before the owner-only return: call=%d gate=%d", call, ownerGate)
	}
}
