package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// hivecommons/hive#24203: the contributor agent card on /contribute leads with
// current work and keeps the rest quiet: one setup line with the effort
// provenance in a tooltip, a short last-failure headline with the reason
// behind a disclosure, the rarely needed relay details collapsed (open state
// kept across the 4-second poll), run history visible, and Revoke / Remove
// behind a "⋯" menu next to Message, Tier and Acting as.
func TestOpsAgentCardHierarchy24203(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := opsPageBody(t)
	for _, want := range []string{
		".clanker-now{",
		".clanker-relay[open]{",
		".clanker-menu-items{",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("operations page missing %q", want)
		}
	}
	script := `
const assert = require('node:assert/strict');
var ccDeferredClankers = null, ccKnownClankers = {}, adminEnabled = false;
const handlers = {};
function onEl(id, ev, fn) { handlers[id + ':' + ev] = fn; }
const fleet = { querySelector() { return null; }, set innerHTML(v) { this.html = v; } };
const document = { getElementById(id) { return id === 'clanker-list' ? fleet : {}; } };
function ccUpdateArmy() {}
function ccRenderInterestRoster() {}
function rel() { return '1h ago'; }
function tierBadge() { return '<span class="tier-inline">trusted</span>'; }
function ccAdvisorLabel() { return ''; }
function ccPrewalkLabel() { return ''; }
function protocolLine() { return ''; }
function knowledgeLine() { return '<div class="clanker-sub">knowledge: 12 entries</div>'; }
function clankerInterestsLine() { return ''; }
function clankerPaneBlock() { return ''; }
function clankerCapacityLine() { return '<span class="clanker-capacity">max parallel 1</span>'; }
function clankerInFlightLines() { return ''; }
function clankerIdleLine() { return ''; }
function clankerPendingReworkLine() { return ''; }
function clankerReworkDetailLine() { return ''; }
function ccPaneSelectionActive() { return false; }
function ccPaneScrollsRead() { return {}; }
function ccPaneScrollsRestore() {}
function ccOperatorMessageStatus() { return ''; }
function clankerActingAsControl() { return '<select data-role="agent-role"></select>'; }
function clankerAgentRoleGrantControl() { return ''; }
` + extractJSFunc(t, body, "function esc(s){") + "\n" +
		jsSnippet(t, body, "var ccOpenPanes={};", "\n") +
		jsSnippet(t, body, "onEl('clanker-list','toggle',", "},true);") + "\n" +
		jsFunc(t, body, "ccEffortWithSource") + "\n" +
		jsFunc(t, body, "ccModelWithSource") + "\n" +
		jsFunc(t, body, "capabilityLine") + "\n" +
		jsFunc(t, body, "ccConsoleLinks") + "\n" +
		jsFunc(t, body, "clankerFailureLine") + "\n" +
		jsFunc(t, body, "ccPersonName") + "\n" +
		jsFunc(t, body, "clankerBodySections") + "\n" +
		jsFunc(t, body, "clankerCardHTML") + "\n" +
		jsFunc(t, body, "renderClankers") + `
function toggle(cls, key, open) {
  handlers['clanker-list:toggle']({target: {open, classList: {contains(c) { return c === cls; }},
    getAttribute(a) { return a === 'data-pane' ? key : null; }}});
}
const base = {github_username: 'ThatGuyWob', contributor_id: 'c1', trust_tier: 'trusted', cli_backend: 'omp',
  model: 'gpt-6.2-sol', reasoning_effort: 'high', reasoning_effort_source: 'observed',
  capabilities: {os: 'linux', arch: 'x64', agent_cli_version: '19.6.0', relay_protocol_version: '1.4', credential_type: 'pat'},
  last_failure: {kind: 'environment', reason: 'docker: command not found', repo: 'hivecommons/hive', number: 24147, at: '2026-12-15T18:00:00Z'}};
function card(extra) { renderClankers([Object.assign({}, base, extra || {})]); return fleet.html; }

// One setup line; the effort provenance is in the tooltip, not the text.
let html = card();
assert.match(html, /<div class="clanker-sub clanker-setup">omp &middot; gpt-6\.2-sol \(<span title="reasoning effort: high &middot; observed\.[^"]*">high<\/span>\) &middot; <span class="clanker-capacity">max parallel 1<\/span><\/div>/, 'setup line\n' + html);

// Last failure: a short headline; the reason sits behind a closed disclosure.
assert.ok(html.includes('<details class="clanker-alert clanker-fail" data-pane="thatguywob:fail"><summary class="cc-dots" data-ux-tier="beginner" title="docker: command not found"><span>&#9888; Last failure</span><span>environment</span><span title="hivecommons/hive#24147">#24147</span><span>1h ago</span> <span class="clanker-alert-more">details</span></summary><div class="clanker-fail-why">docker: command not found</div></details>'), 'failure headline\n' + html);

// Relay details: collapsed, holding the declares and knowledge lines; run
// history stays outside it; console links only for an admin viewer.
const relayAt = html.indexOf('<details class="clanker-relay" data-pane="thatguywob:relay"><summary data-ux-tier="advanced">Relay details</summary>');
assert.ok(relayAt > 0, 'relay details collapsed\n' + html);
const relayEnd = html.indexOf('</details>', relayAt);
assert.ok(html.indexOf('declares: linux/x64') > relayAt && html.indexOf('declares: linux/x64') < relayEnd, 'declares inside relay details');
assert.ok(html.indexOf('knowledge: 12 entries') > relayAt && html.indexOf('knowledge: 12 entries') < relayEnd, 'knowledge inside relay details');
assert.ok(html.indexOf('data-role="runs"') > relayEnd, 'run history visible, outside relay details');
assert.doesNotMatch(html, /console diagnostics/, 'console links are for admin viewers only');
assert.doesNotMatch(html, /admin-actions|data-role="revoke"/, 'no admin actions for a read viewer');

// Open state of the new disclosures survives the poll.
toggle('clanker-relay', 'thatguywob:relay', true);
toggle('clanker-fail', 'thatguywob:fail', true);
html = card();
assert.ok(html.includes('data-pane="thatguywob:relay" open>'), 'relay details closed on the next poll');
assert.ok(html.includes('data-pane="thatguywob:fail" open>'), 'failure details closed on the next poll');
toggle('clanker-relay', 'thatguywob:relay', false);
html = card();
assert.ok(html.includes('data-pane="thatguywob:relay">'), 'a closed relay details reopened');

// Admin row: Message, Tier, Acting as, then the "⋯" menu holding Revoke and
// Remove (and Reassign only while a task is held).
adminEnabled = true;
html = card();
const consAt = html.indexOf('console diagnostics:');
assert.ok(consAt > relayAt && consAt < html.indexOf('</details>', html.indexOf('clanker-relay')), 'console links inside relay details');
const msg = html.indexOf('data-role="message"'), tier = html.indexOf('>Tier <select'), act = html.indexOf('>Acting as '), menu = html.indexOf('<details class="clanker-menu" data-pane="thatguywob:menu">');
assert.ok(msg > 0 && msg < tier && tier < act && act < menu, 'admin row order\n' + html);
const items = html.indexOf('<div class="clanker-menu-items">');
assert.ok(items > menu && html.indexOf('data-role="revoke"') > items && html.indexOf('data-role="remove"') > items, 'revoke and remove behind the menu');
assert.doesNotMatch(html, /data-role="requeue"/, 'no Reassign while idle');
html = card({current_task: {repo: 'org/r', number: 1}});
assert.ok(html.indexOf('data-role="requeue"') > html.indexOf('<div class="clanker-menu-items">'), 'Reassign sits in the menu');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("agent card render: %v\n%s", err, out)
	}
}
