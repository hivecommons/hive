package dashboard

import "testing"

// The operator saw the same "needs human" fact several different ways and in
// several positions on one Activity Monitor row — "🧑 needs a person" beside
// "Needs human · decision", a lowercase "needs human" modifier pill, and a
// "Needs human decision" chevron — and asked for one way to pin and show it
// (2026-12-21). The row now carries exactly ONE pill, the .ham-human-gate
// component, whose word and accessible name are always "Needs human"; the
// fact that put it there (the needs_human flag, a needs-human /
// needs-decision modifier, the human-gate reason list, or the server's
// finisher) rides its data attributes, hover and decision popover, and the
// row's single "Needs human: …" detail line.
func TestStageTrackerNeedsHumanOnePill(t *testing.T) {
	html := indexHTML(t)
	script := stageTrackerRowsPreludeJS(t, html) + "\n" +
		jsFunc(t, html, "stageTrackerHumanAttentionOf") + "\n" +
		jsFunc(t, html, "stageTrackerNeedsHumanAsk") + "\n" +
		jsFunc(t, html, "stageTrackerHumanAskOf") + "\n" +
		jsFunc(t, html, "stageTrackerDecisionTriggerHtml") + "\n" +
		jsFunc(t, html, "stageTrackerNeedsHumanReasonText") + "\n" +
		jsFunc(t, html, "stageTrackerNeedsHumanLeadLabel") + "\n" +
		jsFunc(t, html, "stageTrackerNeedsHumanPusher") + "\n" +
		jsFunc(t, html, "stageTrackerHumanAttentionLine") + "\n" +
		jsFunc(t, html, "stageTrackerHumanRequirementText") + "\n" +
		jsFunc(t, html, "stageTrackerHumanContextOf") + "\n" +
		jsFunc(t, html, "stageTrackerHumanContextLine") + "\n" +
		jsConstLine(t, html, "STAGE_TRACKER_NOTE_RANK_HUMAN") + "\n" +
		jsConstLine(t, html, "STAGE_TRACKER_NOTE_RANK_BLOCKER") + "\n" +
		jsConstLine(t, html, "STAGE_TRACKER_NOTE_RANK_NEXT") + "\n" +
		jsConstLine(t, html, "STAGE_TRACKER_NOTE_RANK_OPTIONAL") + "\n" +
		jsConstLine(t, html, "STAGE_TRACKER_NOTE_HUMAN_RESTATES") + "\n" +
		jsFunc(t, html, "stageTrackerNoteRankOf") + "\n" +
		jsFunc(t, html, "stageTrackerHumanContextEntries") + "\n" +
		jsFunc(t, html, "stageTrackerNoteStageName") + "\n" +
		jsFunc(t, html, "stageTrackerNoteFoldText") + "\n" +
		jsFunc(t, html, "stageTrackerHumanContextHtml") + "\n" +
		jsFunc(t, html, "stageTrackerNoteTakenCtx") + "\n" +
		stageTrackerRowsFixtureJS + `
const pillCount = (row) => (row.match(/class="ham-human-gate(?: ham-human-gate-only)?"/g) || []).length;
const badges = (row) => (/<span class="ham-badges">([\s\S]*?)<\/span><\/li>/.exec(row) || [])[1] || '';
const pillName = (row) => (/<span class="ham-human-gate[^"]*"[^>]*aria-label="([^"]*)"/.exec(row) || [])[1] || '';
const pillWord = (row) => (/<span class="ham-mod-word">([^<]*)<\/span>/.exec(row) || [])[1] || '';
const base = { repo: 'acme/x', title: 'Something', url: 'https://x/1', stage_since: new Date(now - 3600000).toISOString() };

// One input at a time: the needs_human flag, each modifier, a gate reason,
// and the server's finisher. Every one draws exactly one pill, in the row's
// badge cluster, with the one accessible name and one word.
const inputs = [
  ['needs_human flag', { ...base, number: 201, kind: 'issue', stage: 45, needs_human: true, decision_needed: { question: 'Which way?' } }],
  ['needs-human modifier', { ...base, number: 202, kind: 'issue', stage: 20, modifiers: ['needs-human'] }],
  ['needs-decision modifier', { ...base, number: 203, kind: 'pr', stage: 85, modifiers: ['needs-decision'], decision_needed: { question: 'Which?' } }],
  ['hold reason', { ...base, number: 204, kind: 'issue', stage: 20, modifiers: ['hold'], hold: { by: 'hive', reason: 'wait' } }],
  ['sentinel reason', { ...base, number: 205, kind: 'pr', stage: 50, head: 'h1', sentinel_alert: true, sentinel_reason: 'risky' }],
  ['finisher person', { ...base, number: 206, kind: 'pr', stage: 60, finisher: 'person', finisher_verb: 'REVIEW', finisher_reason: 'An approving review is required' }],
];
for (const [name, item] of inputs) {
  const row = stageTrackerRowHtml(item, stages, ctx);
  assert.strictEqual(pillCount(row), 1, name + ': exactly one needs-human pill: ' + row);
  assert.ok(badges(row).includes('class="ham-human-gate'), name + ': the pill sits in the badge cluster: ' + row);
  assert.strictEqual(pillName(row), 'Needs human', name + ': one accessible name: ' + row);
  assert.strictEqual(pillWord(row), 'Needs human', name + ': one word: ' + row);
}

// Two or three inputs on one row still draw exactly one pill.
const stacked = stageTrackerRowHtml({ ...base, number: 207, kind: 'pr', stage: 85,
  needs_human: true, modifiers: ['needs-human', 'needs-decision'], decision_needed: { question: 'Which?' },
  finisher: 'person', finisher_reason: 'Waiting on a decision' }, stages, ctx);
assert.strictEqual(pillCount(stacked), 1, 'stacked inputs render one pill: ' + stacked);
assert.strictEqual(pillName(stacked), 'Needs human', stacked);
assert.ok(!stacked.includes('ham-finisher-person') && !stacked.includes('ham-mod-needs-human') && !stacked.includes('ham-mod-needs-decision'), 'no second needs-human pill: ' + stacked);

// A row with none of the inputs draws none.
const plain = stageTrackerRowHtml({ ...base, number: 208, kind: 'issue', stage: 20 }, stages, ctx);
assert.strictEqual(pillCount(plain), 0, 'no input, no pill: ' + plain);

// The underlying fact stays discoverable as plain text, once, in the row's
// detail line (and in the pill's hover) — never as a second pill.
const detail = stageTrackerRowHtml({ ...base, number: 209, kind: 'issue', stage: 45,
  needs_human: true, decision_needed: { question: 'Which way should the API go?', asked_by: 'the hive' } }, stages, ctx);
assert.strictEqual((detail.match(/class="[^"]*ham-human-context/g) || []).length, 1, 'one detail line: ' + detail);
// The detail line renders through the hover tuck (".cue-event-text") when
// tracker-motion is lifted, and as the plain ".ham-human-context" row
// otherwise; read whichever shape the harness produced so the assertion
// covers the shipped note line and the fallback alike.
const detailLine = (/class="[^"]*ham-human-context[^"]*"[^>]*>([\s\S]*?)<\/div>/.exec(detail) || [])[1] || '';
const detailText = detailLine.replace(/<[^>]*>/g, '');
assert.strictEqual((detailText.match(/Needs human: /g) || []).length, 1, 'the detail line states it once: ' + detailText);
assert.ok(detailText.includes('Needs human: Which way should the API go?'), detailText);
`
	runStageTrackerRowActionsScript(t, script)
}
