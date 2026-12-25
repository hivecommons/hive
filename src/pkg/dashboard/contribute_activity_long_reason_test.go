package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// The Live activity feed carries a run's whole reason, up to the run log's own
// limit. Before, the hub cut it to 120 characters before the page saw it.
func TestActivityReasonIsNotCutAt120(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	last := func() string {
		all := hub.RecentActivity()
		return all[len(all)-1].Reason
	}
	const task = "issue acme/widgets#1: fix the widget"
	const whole = "merged PR #968 (docs claims tests) and merged PR #149 (paragraph fix plus claims test) already resolve this; both verified on main and nothing is left to ship."
	hub.addCompletedActivity("", completionVerdictNoWorkNeeded, whole, 0, "long-reason-user", "", "claude", "m", "", "", task)
	if got := last(); got != whole {
		t.Fatalf("completed entry reason was cut:\n got  %q\n want %q", got, whole)
	}
	hub.addFailedActivity(whole, 0, "long-reason-user", "", "claude", "m", "", "", task)
	if got := last(); got != whole {
		t.Fatalf("failed entry reason was cut:\n got  %q\n want %q", got, whole)
	}
	// Text past the old 120-character limit is scrubbed too.
	hub.addFailedActivity(whole+" mail me@example.com, see https://example.com/x, token=abc123", 0, "long-reason-user", "", "claude", "m", "", "", task)
	if got, want := last(), whole+" mail [email], see [link] token=[redacted]"; got != want {
		t.Fatalf("the end of a long reason is not scrubbed:\n got  %q\n want %q", got, want)
	}
	hub.addFailedActivity(strings.Repeat("y ", maxFailureReasonLen), 0, "long-reason-user", "", "claude", "m", "", "", task)
	if got := last(); !strings.HasSuffix(got, "… (truncated)") || len([]rune(got)) > maxFailureReasonLen+len([]rune("… (truncated)")) {
		t.Fatalf("an oversized reason is not bounded and marked: %d runes, %q", len([]rune(got)), got)
	}
}

// A long reason is shortened on the page with "show all", which opens the
// whole text, and it stays open when a new event redraws the feed.
func TestCCNarrateLongReasonOpens(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := renderContributePage(t)
	if !strings.Contains(body, "function ccLongReason(e,cls){") {
		t.Fatal("the page has no ccLongReason, so a long reason cannot be opened")
	}
	for _, rule := range []string{
		".cc-log-none{color:var(--acmm-level-5)}",
		".cc-log-why[open] .cc-log-why-short,.cc-log-why[open] .cc-log-why-more,.cc-log-why:not([open]) .cc-log-why-less{display:none}",
		"var ccOpenReasons={};",
	} {
		if !strings.Contains(body, rule) {
			t.Errorf("the page is missing %q", rule)
		}
	}
	script := `
const assert = require('node:assert/strict');
function ccTaskRefLink(t) { return '<TASK>'; }
const handlers = {};
function onEl(id, ev, fn, capture) { assert.equal(capture, true, 'toggle does not bubble'); handlers[id + ':' + ev] = fn; }
const log = {
  html: '', scrollTop: 0, scrollHeight: 1000,
  querySelector(s) { assert.equal(s, '.cc-log-why[open]'); return / open>/.test(this.html) ? {} : null; },
  set innerHTML(v) { this.html = v; this.scrollHeight += 50; }
};
const document = {getElementById(id) { return id === 'cc-log' ? log : null; }};
var ccLogLines = [], ccOpenReasons = {};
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
		jsFunc(t, body, "ccActivityKey") + "\n" +
		jsFunc(t, body, "ccLongReason") + "\n" +
		jsSnippet(t, body, "onEl('cc-log','toggle',", "},true);") + "\n" +
		jsFunc(t, body, "ccNarrate") + "\n" +
		jsFunc(t, body, "ccRenderLog") + `
const whole = 'merged PR #968 already resolves this <b>and</b> ' + 'x'.repeat(150) + ' END';
const base = {action: 'completed', verdict: 'no_work_needed', username: 'knuckle', task: 'issue acme/widgets#1: fix', timestamp: 'now'};
const long = Object.assign({}, base, {reason: whole});
const html = ccNarrate(long).body;
assert.ok(html.includes('<span class="cc-log-none">found nothing to do on</span> <TASK>'), 'the verdict has its own colour: ' + html);
assert.ok(html.includes('<details class="cc-log-why" data-why="now|knuckle|completed|issue acme/widgets#1: fix"><summary'), 'a long reason starts closed: ' + html);
assert.ok(html.includes('<span class="cc-log-why-more">show all</span>'), html);
assert.ok(html.includes('<div class="ref cc-log-why-full">(' + esc(whole) + ')</div>'), 'the whole reason is on the page, escaped: ' + html);
assert.ok(!html.includes('<b>and</b>'), 'the reason is not escaped: ' + html);
const at140 = ccNarrate(Object.assign({}, base, {reason: 'z'.repeat(140)})).body;
assert.ok(at140.includes(' <span class="ref">(' + 'z'.repeat(140) + ')</span>'), 'a reason of up to 140 characters is not folded: ' + at140);
const failed = ccNarrate({action: 'failed', username: 'knuckle', task: 't', reason: whole, timestamp: 'now'}).body;
assert.ok(failed.includes('<div class="ref cc-log-err cc-log-why-full">('), 'a failed run keeps its red reason: ' + failed);

const redraw = () => { ccLogLines = [long].map(ccNarrate); ccRenderLog(); };
const toggle = open => handlers['cc-log:toggle']({target: {open, getAttribute(a) { return a === 'data-why' ? 'now|knuckle|completed|issue acme/widgets#1: fix' : null; }}});
redraw();
assert.equal(log.scrollTop, 0, 'with nothing open the feed shows the newest row');
toggle(true);
redraw();
assert.match(log.html, /data-why="[^"]*" open>/, 'an open reason closed when the feed was redrawn');
log.scrollTop = 200;
redraw();
assert.equal(log.scrollTop, 250, 'new rows above moved the reader away from the open reason');
toggle(false);
redraw();
assert.doesNotMatch(log.html, / open>/, 'a reason the viewer closed opened again');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("long reason render: %v\n%s", err, out)
	}
}
