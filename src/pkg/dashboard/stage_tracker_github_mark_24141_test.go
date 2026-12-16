package dashboard

import (
	"strings"
	"testing"
)

// The fixture is copied here, not shared with stage_tracker_blocker_js_test.go:
// that name ends in _js_test.go, which Go reads as a GOOS=js constraint, so it
// is not compiled on linux and its constants are undefined there.
const stageTrackerGitHubMarkFixture = `
const appURL = 'https://github.com/organizations/o/settings/installations/1';
const why = "Hive can't do this one: the GitHub App has no ` + "`workflows`" + ` permission, so it cannot push changes to .github/workflows/*.";
const decision = { question: 'Grant the App workflows permission, or close as partially addressed?', asked_by: 'the scanner', since: '2026-10-20T19:33:00Z',
  blocker: why, blocker_reason: 'capability:workflows-permission',
  options: [
    { action: 'decide:delegate', label: 'Let hive decide', enabled: false, reason_if_disabled: why + ' A decision cannot grant a permission.' },
    { action: 'open:app-settings', label: 'Grant the App workflows permission', enabled: true, url: appURL },
    { action: 'blocker:recheck', label: 'Re-check permissions', enabled: true },
    { action: 'blocker:patch', label: 'Prepare the patch for a person to push', enabled: false, reason_if_disabled: 'No human-authorised push identity is configured.' },
    { action: 'blocker:close-partial', label: 'Mark partially addressed and close', enabled: true },
    { action: 'blocker:wait', label: 'Keep waiting', enabled: true },
  ] };
const issue = { repo: 'hivecommons/hive', kind: 'issue', number: 14976, title: '[shared-ci] Go module proxy stream resets', url: 'https://github.com/hivecommons/hive/issues/14976',
  stage: 45, stage_since: '2026-10-20T19:33:00Z', modifiers: ['needs-human'], decision_needed: decision,
  blocker: { kind: 'capability:workflows-permission', short: 'App lacks workflows permission', permission: 'workflows', since: '2026-10-20T19:33:00Z' } };
const ctx = { user: true, canHold: true, canHuman: true };
`

// hivecommons/hive#24141 (P0-2): one mark for where a tracker action
// happens. An action that opens a GitHub page shows ↗; an in-Hive lead
// pill keeps its ▸. "Grant the App permission" opens GitHub App settings
// in a new tab, so as the row's lead it must not wear the in-Hive ▸.
func TestStageTrackerGitHubActionsWearArrow(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerDecisionPopPreamble(t, html)+
		jsFunc(t, html, "stageTrackerBlockerOptionUrl")+"\n"+
		stageTrackerGitHubMarkFixture+`
// The helpers: GitHub-bound ids get ↗ once; in-Hive verbs keep their label.
assert.strictEqual(stageTrackerActionOpensGitHub({ id: 'open' }), true);
assert.strictEqual(stageTrackerActionOpensGitHub({ action: 'open:app-settings' }), true);
assert.strictEqual(stageTrackerActionOpensGitHub({ action: 'open:github' }), true);
assert.strictEqual(stageTrackerActionOpensGitHub({ id: 'open:triage-pr' }), true);
assert.strictEqual(stageTrackerActionOpensGitHub({ id: 'open:filed-for-help-setting' }), false, 'Settings is in Hive');
assert.strictEqual(stageTrackerActionOpensGitHub({ id: 'decide:delegate' }), false);
assert.strictEqual(stageTrackerActionOpensGitHub(null), false);
assert.strictEqual(stageTrackerActionText({ id: 'open', label: 'Open on GitHub' }), 'Open on GitHub ↗');
assert.strictEqual(stageTrackerActionText({ id: 'open', label: 'Open on GitHub ↗' }), 'Open on GitHub ↗', 'never twice');
assert.strictEqual(stageTrackerActionText({ id: 'decide:delegate', label: 'Let hive decide' }), 'Let hive decide');
assert.strictEqual(stageTrackerActionText({ id: 'decide:close-issue', label: 'Close issue…' }), 'Close issue…');

// The row menu: "Open on GitHub ↗" and the App settings link carry ↗; Hold does not.
const menu = stageTrackerMenuHtml(stageTrackerRowActions(issue, ctx));
assert.ok(/data-ham-act="open"[^>]*>Open on GitHub ↗</.test(menu), menu);
assert.ok(/data-ham-act="open:app-settings"[^>]*>Grant the App workflows permission ↗</.test(menu), menu);
assert.ok(/data-ham-act="hold"[^>]*>Hold</.test(menu), menu);

// The lead pill: "Grant the App permission" leads this row and leaves Hive,
// so it is marked ham-act-github (no ▸) with ↗ in its text and its name.
const pills = stageTrackerLeadActionsOnRow(issue, Object.assign({ rows: [issue] }, ctx), []);
assert.strictEqual(pills[0].id, 'open:app-settings', JSON.stringify(pills));
const lead = stageTrackerLeadPillHtml(issue, pills[0]);
assert.ok(lead.includes('class="ham-lead-act ham-act-primary ham-act-github"'), lead);
assert.ok(lead.includes('>Grant the App workflows permission ↗</button>'), lead);
assert.ok(lead.includes('aria-label="Grant the App workflows permission (opens GitHub in a new tab)'), lead);
// An in-Hive pill is unchanged: no ↗, no ham-act-github.
const inHive = stageTrackerLeadPillHtml(issue, { id: 'decide:delegate', label: 'Let hive decide', enabled: true });
assert.ok(!inHive.includes('ham-act-github') && !inHive.includes('↗'), inHive);

// The decision popover's one action is the App settings link here: it wears ↗ too.
const pop = stageTrackerDecisionPopHtml(issue, stageTrackerDecisionOptions(issue, ctx), Date.parse('2026-10-20T21:10:00Z'), '');
assert.ok(/data-ham-act="open:app-settings"[^>]*>Grant the App workflows permission ↗<\/button>/.test(pop), pop);
`)
	// The stylesheet drops the in-Hive ▸ on a pill that opens GitHub.
	if !strings.Contains(html, ".ham-lead-act.ham-act-github::after { content: none; }") {
		t.Fatal("tracker.css must drop the ▸ glyph on .ham-lead-act.ham-act-github")
	}
}

// The result toast's next-action buttons are server options keyed by
// `action`; they take their text through stageTrackerActionText, so
// open:github and open:app-settings wear ↗ there too (the helper reads
// id or action, covered above).
func TestStageTrackerResultToastOptionsWearArrow(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(html, "b.className = 'ham-decision-act'; b.textContent = typeof stageTrackerActionText === 'function' ? stageTrackerActionText(o) : o.label;") {
		t.Fatal("result toast option buttons must render their text through stageTrackerActionText")
	}
}
