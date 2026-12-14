package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestMeetingDraftsWiring pins where meeting drafts render (hivecommons/hive
// #18406): the Inception space's cross-cutting approvals list and the open
// meeting's detail view, from one shared renderer. The Calendar page keeps
// scheduled events only — drafts were moved off it because approvals are
// expected in Inception, not on the calendar.
func TestMeetingDraftsWiring(t *testing.T) {
	html := indexHTML(t)
	sessions := strings.Index(html, `id="sessions-section"`)
	inception := strings.Index(html, `id="inception-drafts-panel"`)
	knowledge := strings.Index(html, `id="knowledge-section"`)
	if sessions < 0 || inception < sessions || (knowledge >= 0 && inception > knowledge) {
		t.Fatalf("the drafts panel must sit inside the Inception (sessions) section: sessions=%d drafts=%d knowledge=%d", sessions, inception, knowledge)
	}
	// The Calendar section no longer carries the drafts panel.
	cal := strings.Index(html, `id="calendar-section"`)
	meetings := strings.Index(html, `id="meetings-section"`)
	if cal >= 0 && meetings > cal && strings.Contains(html[cal:meetings], "meeting-drafts") {
		t.Fatal("the Calendar section still carries the meeting drafts panel")
	}
	for _, want := range []string{
		`fetch('/api/meetings/actions')`,
		`fetch('/api/meetings/actions/settings')`,
		`'/api/meetings/actions/' + encodeURIComponent(id) + '/edit'`,
		`'/api/meetings/actions/' + encodeURIComponent(id) + '/' + encodeURIComponent(action)`,
		`btn('approve', 'Approve', 'btn-primary') + btn('reject', 'Reject', 'btn-secondary')`,
		`data-action="meetingDraftSave"`,
		`data-action="meetingDraftAct"`,
		`<summary class="muted-xs">Edit</summary>`,
		`data-action="calendarOpenMeeting"`,
		`Drafts from meetings`,
		`Drafts from this meeting`,
		`Nothing is created until you approve it.`,
		`(display name)`,
		`meeting-drafts-callout`,
		`id="sessions-drafts-badge"`,
		`function meetingDraftsRowPanelHtml()`,
		`dashboardSetInterval('meeting-drafts', fetchMeetingDrafts, MEETING_DRAFTS_POLL_MS)`,
		// One renderer feeds both surfaces.
		`function meetingDraftsSectionHtml(`,
		`function renderMeetingDrafts()`,
		`const inception = document.getElementById('inception-drafts-panel');`,
		`const meeting = document.getElementById('meeting-drafts-panel');`,
		// Inception shows even while terminal sessions are off, when drafts wait.
		`const on = sessionsIsEnabled() || (window._meetingDraftsPending || 0) > 0;`,
		// The Meeting attendee tab shows and saves meetings.persona.actions.
		`<h4 id="ma-actions-h">Action requests</h4>`,
		`data-action="maSaveActions"`,
		`fetch('/api/meetings/actions/settings', { method: 'PUT'`,
		`issues, RFCs and Spek sessions always wait`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("drafts wiring missing %q", want)
		}
	}
	// Calendar no longer fetches drafts with the calendar.
	if !strings.Contains(html, `Promise.all([fetchCalendar(), calendarRefreshMeetings()])`) {
		t.Error("calendarOnRoleReady still fetches meeting drafts")
	}
	// Type badges for every draft type.
	for _, typ := range []string{"Issue", "RFC", "Spek session", "Knowledge note"} {
		if !strings.Contains(html, `MEETING_DRAFT_TYPES = {`) || !strings.Contains(html, typ) {
			t.Errorf("draft type badge missing %q", typ)
		}
	}
	// Meeting text is escaped everywhere it is rendered.
	row := jsFunc(t, html, "meetingDraftRowHtml")
	for _, field := range []string{"d.title", "d.body", "d.excerpt", "d.requested_by", "d.meeting_title", "d.error", "d.result_url"} {
		if !strings.Contains(row, "escapeHtml("+field) {
			t.Errorf("%s must be escaped in the draft row", field)
		}
	}
}

// TestMeetingDraftsSplit executes the pending/decided split.
func TestMeetingDraftsSplit(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the split rules were NOT executed by this run")
	}
	html := indexHTML(t)
	script := strings.Join([]string{
		"const assert = require('assert');",
		jsFunc(t, html, "meetingDraftsSplit"),
		`let s = meetingDraftsSplit([{id:'a', status:'pending'}, {id:'b', status:'done'}, {id:'c', status:'failed'}, {id:'d', status:'rejected'}, {id:'e', status:'approving'}, null, {status:'pending'}]);`,
		`assert.deepStrictEqual(s.pending.map(d => d.id), ['a', 'c', 'e']);`,
		`assert.deepStrictEqual(s.decided.map(d => d.id), ['b', 'd']);`,
		`s = meetingDraftsSplit(null);`,
		`assert.strictEqual(s.pending.length + s.decided.length, 0);`,
		`console.log('ok');`,
	}, "\n")
	out, err := runNodeStdin(node, script)
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("split rules failed: %v\n%s", err, out)
	}
}
