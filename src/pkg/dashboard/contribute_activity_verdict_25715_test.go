package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// hivecommons/hive#25715: a completed Live activity entry carries the
// hub's verdict, and for a run without a PR its reason, so the feed does not
// draw a run that produced nothing as a green "completed".

func TestCompletedActivityCarriesVerdict(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	e := completeOverWS(t, s, ts, "idle-feed-user", "ct-25715-idle", "")
	if e.Verdict != "idle" || e.Reason != "no reason given" {
		t.Fatalf("completed entry verdict = %q, reason = %q; want \"idle\", \"no reason given\"", e.Verdict, e.Reason)
	}

	s2, ts2 := setupWSTest(t)
	defer ts2.Close()
	s2.deps = verifyDepsFor(t, "acme", "widgets", "pr-verdict-user")
	e2 := completeOverWS(t, s2, ts2, "pr-verdict-user", "ct-25715-shipped", "https://github.com/acme/widgets/pull/42")
	if e2.Verdict != "shipped" || e2.Reason != "" {
		t.Fatalf("shipped entry verdict = %q, reason = %q; want \"shipped\", \"\"", e2.Verdict, e2.Reason)
	}
}

func TestCCNarrateNoPRCompletion(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := renderContributePage(t)
	if !strings.Contains(body, "const look=(e.action==='completed'&&typeof window!=='undefined'&&window.ccCompletedLook)?window.ccCompletedLook(e):null;") {
		t.Fatal("the simple Live activity feed does not draw completed entries through ccCompletedLook")
	}
	script := `
const assert = require('node:assert/strict');
function ccTaskRefLink(t) { return '<TASK>'; }
var ccCompleteStreak = {}; var achieved = [];
function ccAchievement(head) { achieved.push(head); }
` + extractJSFunc(t, body, "function esc(s){") + "\n" +
		jsFunc(t, body, "ccIssueURL") + "\n" +
		jsFunc(t, body, "ccIssueLinkHTML") + "\n" +
		jsFunc(t, body, "ccEffortWithSource") + "\n" +
		jsFunc(t, body, "ccModelWithSource") + "\n" +
		jsFunc(t, body, "ccAdvisorLabel") + "\n" +
		jsFunc(t, body, "ccPrewalkLabel") + "\n" +
		jsFunc(t, body, "ccFormatLoadout") + "\n" +
		jsFunc(t, body, "ccPRLine") + "\n" +
		jsFunc(t, body, "ccPersonName") + "\n" +
		jsFunc(t, body, "ccCompletedLook") + "\n" +
		jsFunc(t, body, "ccFmtDuration") + "\n" +
		jsFunc(t, body, "ccDurationLine") + "\n" +
		jsFunc(t, body, "ccFmtDuration") + "\n" +
		jsFunc(t, body, "ccDurationLine") + "\n" +
		jsFunc(t, body, "ccNarrate") + "\n" +
		jsFunc(t, body, "ccMaybeAchieve") + `
const base = {action: 'completed', username: 'knuckle', task: 'issue acme/widgets#1: fix', cli: 'agy', model: 'm', timestamp: 'now'};
const old = ccNarrate(base);
assert.equal(old.ic, '✅', 'an entry from an older hub (no verdict) stays a green completed');
assert.ok(old.body.startsWith('<span class="who">' + ccPersonName('knuckle') + '</span> completed <TASK>'), old.body);

const shipped = ccNarrate(Object.assign({}, base, {verdict: 'shipped', pr_url: 'https://github.com/acme/widgets/pull/42', pr_ref: 'acme/widgets#42'}));
assert.equal(shipped.ic, '✅', 'a shipped run stays a green completed');
assert.ok(shipped.body.includes(' completed <TASK>'), shipped.body);

const idle = ccNarrate(Object.assign({}, base, {verdict: 'idle', reason: 'no reason given'}));
assert.equal(idle.ic, '➖', 'an idle completion is not drawn as a green completed');
assert.ok(idle.body.startsWith('<span class="who">' + ccPersonName('knuckle') + '</span> ended with no PR on <TASK> <span class="ref">(no reason given)</span>'), idle.body);

const nothing = ccNarrate(Object.assign({}, base, {verdict: 'no_work_needed'}));
assert.equal(nothing.ic, '☑️');
assert.ok(nothing.body.includes(' <span class="cc-log-none">found nothing to do on</span> <TASK>'), nothing.body);

assert.equal(ccNarrate(Object.assign({}, base, {verdict: 'blocked'})).ic, '⛔');
assert.equal(ccNarrate(Object.assign({}, base, {verdict: 'needs_decision'})).ic, '❓');
assert.equal(ccNarrate(Object.assign({}, base, {verdict: 'wrong_base'})).ic, '↩️');
assert.equal(ccNarrate(Object.assign({}, base, {verdict: 'something_new'})).ic, '➖', 'an unknown verdict reads as idle');

for (let i = 0; i < 3; i++) ccMaybeAchieve(Object.assign({}, base, {verdict: 'idle'}));
assert.equal(achieved.length, 0, 'idle completions do not count toward the shipping streak');
for (let i = 0; i < 3; i++) ccMaybeAchieve(Object.assign({}, base, {verdict: 'shipped'}));
assert.ok(achieved.includes('Triple combo'), 'three shipped runs still make a triple combo');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("ccNarrate verdict render: %v\n%s", err, out)
	}
}
