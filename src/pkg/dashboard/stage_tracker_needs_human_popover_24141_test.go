package dashboard

import (
	"strings"
	"testing"
)

// hivecommons/hive#24141 P1-1: one popover for every needs-human row. The
// server sets needs_human_why on each row a person must move, so the client
// draws them all in the same fixed layout — "Why Hive is waiting", "What you
// can do", and a collapsed Details — even when the row has no decision
// question. The same file pins the P0-2 additions this layout depends on:
// the 090 "Review on GitHub ↗" action and the ↗ on a row's #N links.

func TestStageTrackerNeedsHumanPopoverFixedLayout(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerDecisionPopPreamble(t, html)+`
// A filed-for-help row: needs_human_why, no decision question at all.
const filed = { repo: 'o/r', kind: 'issue', number: 61, title: 'Local replay test coverage', url: 'https://github.com/o/r/issues/61',
  stage: 10, stage_since: '2026-12-15T09:00:00Z', modifiers: [], needs_human: true, filed_for_help: 'quality',
  needs_human_why: { source: 'filed-for-help', reason: 'quality filed this without claiming it, so quality may not work on it. No other agent in this hive takes issues like this.' } };
const ctx = { user: true, canHold: true, canHuman: true };
// The ask resolves from needs_human_why alone, keyed on the row itself.
const ask = stageTrackerHumanAskOf(filed);
assert.ok(ask && ask.key === 'o/r/issue#61' && ask.item === filed, JSON.stringify(ask));
assert.strictEqual(stageTrackerHumanAskOf({ repo: 'o/r', kind: 'issue', number: 62 }), null);
// The popover renders the one layout, using the server's reason as one sentence.
const pop = stageTrackerDecisionPopHtml(filed, [], Date.parse('2026-12-15T11:00:00Z'), 'Nothing picks it up until a person acts.');
assert.ok(pop.indexOf('aria-label="Needs human on o/r#61"') >= 0, pop);
assert.ok(pop.indexOf('<h4 class="ham-decision-h">Why Hive is waiting</h4>') >= 0, pop);
assert.ok(pop.indexOf('<h4 class="ham-decision-h">What you can do</h4>') >= 0, pop);
assert.ok(pop.indexOf('<p class="ham-decision-q">quality filed this without claiming it, so quality may not work on it.</p>') >= 0, 'the why is the first plain sentence: ' + pop);
assert.ok(pop.indexOf('No other agent in this hive takes issues like this.') < 0, 'the second sentence waits in Details: ' + pop);
// With no row action there is still the way out of Hive and the full menu.
assert.ok(pop.indexOf('>Open on GitHub ↗</button>') >= 0, pop);
assert.ok(pop.indexOf('>More ⋯</button>') >= 0, 'More is always present, so every action stays reachable: ' + pop);
// Details carries the stage, markers and policy text, collapsed.
assert.ok(pop.indexOf('<details class="ham-decision-details" data-keep="decision:o/r#61"><summary>Details</summary>') >= 0, pop);
assert.ok(pop.indexOf('<dt>Stage</dt><dd>010</dd>') >= 0, pop);
assert.ok(pop.indexOf('<dt>Policy</dt><dd>Nothing picks it up until a person acts.</dd>') >= 0, pop);
// A lead action is the main action, drawn first.
const release = { id: 'decide:release-filed-for-help', label: 'Let quality work on this', enabled: true };
const acted = stageTrackerDecisionPopHtml(filed, [release], Date.parse('2026-12-15T11:00:00Z'), '');
const iLead = acted.indexOf('data-ham-act="decide:release-filed-for-help"');
const iOpen = acted.indexOf('data-ham-act="open"');
assert.ok(iLead >= 0 && iOpen > iLead, 'the main action leads, the GitHub link follows: ' + acted);
assert.ok(acted.indexOf('>Let quality work on this</button>') >= 0, acted);
// No em dash reaches the operator.
assert.ok(pop.indexOf('—') < 0, pop);
`)
}

func TestStageTrackerReviewActionOnHumanMergeRows(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+"\n"+
		jsFunc(t, html, "stageTrackerPopWhySentence")+"\n"+
		jsFunc(t, html, "stageTrackerDecisionPopHtml")+`
const ctx = { user: true, canHold: true, canHuman: true };
const pr90 = { repo: 'o/r', kind: 'pr', number: 77, title: 'Raise retries', url: 'https://github.com/o/r/pull/77', stage: 90, modifiers: [] };
assert.strictEqual(stageTrackerReviewUrl(pr90), 'https://github.com/o/r/pull/77/files');
assert.strictEqual(stageTrackerReviewUrl({ url: 'https://example.test/x' }), 'https://example.test/x');
assert.strictEqual(stageTrackerReviewUrl({}), '');
const acts = stageTrackerRowActions(pr90, ctx);
const review = acts.find(a => a.id === 'open:review');
assert.ok(review && review.enabled === true, JSON.stringify(acts.map(a => a.id)));
assert.strictEqual(stageTrackerActionText(review), 'Review on GitHub ↗');
// It opens GitHub, so it wears ↗ in the menu, exactly once.
const menu = stageTrackerMenuHtml(acts);
assert.ok(/data-ham-act="open:review"[^>]*>Review on GitHub ↗</.test(menu), menu);
// Only a 090 PR offers it.
const pr85 = Object.assign({}, pr90, { stage: 85 });
assert.ok(!stageTrackerRowActions(pr85, ctx).some(a => a.id === 'open:review'));
const issue90 = { repo: 'o/r', kind: 'issue', number: 78, url: 'https://github.com/o/r/issues/78', stage: 90, modifiers: [] };
assert.ok(!stageTrackerRowActions(issue90, ctx).some(a => a.id === 'open:review'));
// The popover of a 090 row leads with its merge action and reviews next.
const pop = stageTrackerDecisionPopHtml(pr90, [{ id: 'decide:queue-merge', label: 'Approve and let hive merge', enabled: true }], Date.parse('2026-12-15T11:00:00Z'), '');
assert.ok(pop.indexOf('data-ham-act="open:review"') >= 0 && pop.indexOf('>Review on GitHub ↗</button>') >= 0, pop);
assert.ok(pop.indexOf('data-ham-act="open"') < 0, 'the diff link replaces the generic one on a 090 row: ' + pop);
`)
}

// A row's #N link opens GitHub, so it carries the same ↗ mark as the row
// actions (hivecommons/hive#24141 P0-2).
func TestStageTrackerRowRefLinksWearGitHubMark(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowsPreludeJS(t, html)+"\n"+
		stageTrackerRowsFixtureJS+`
const item = { repo: 'hivecommons/hive', kind: 'issue', number: 61, title: 'Local replay test coverage', url: 'https://github.com/hivecommons/hive/issues/61', stage: 10, state: 'open', modifiers: [] };
const row = stageTrackerRowHtml(item, stages, ctx);
assert.ok(/<a class="ham-ref"[^>]*target="_blank"[^>]*aria-label="#61 \(opens GitHub in a new tab\)"[^>]*>#61<\/a>/.test(row), 'the issue ref announces GitHub: ' + row);
const pr = { repo: 'hivecommons/hive', kind: 'pr', number: 77, title: 'Raise retries', url: 'https://github.com/hivecommons/hive/pull/77', stage: 40, state: 'open', modifiers: [],
  linked_issues: [{ number: 61, title: 'Local replay test coverage', state: 'open', url: 'https://github.com/hivecommons/hive/issues/61' }] };
const prRow = stageTrackerRowHtml(pr, stages, ctx);
assert.ok(/<a class="ham-ref" href="https:\/\/github.com\/hivecommons\/hive\/issues\/61"[^>]*aria-label="#61 \(opens GitHub in a new tab\)"[^>]*>#61<\/a>/.test(prRow), 'the PR row\'s issue ref announces GitHub: ' + prRow);
`)
	// The mark itself is drawn by the stylesheet, so the row text stays the ref.
	if !strings.Contains(html, `.ham-ref::after { content: " ↗";`) {
		t.Fatal("tracker.css must draw the ↗ on .ham-ref")
	}
}
