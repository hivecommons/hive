// hivecommons/hive#26501: a churn-withheld issue offers "Give it back to
// agents" next to Close. The confirm names what lifts (the churn-triaged
// label) and what happens next, and every surface that names the action —
// the menu label, the busy text, the result words, the acted badge — carries
// the same words. The functions are lifted straight out of index.html so this
// runs against the shipped source.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}

const src = [
  'const window = { _hiveUser: "clubanderson" };',
  pick(/function stageTrackerRefOf\(item\) \{[^\n]*\n/, 'stageTrackerRefOf'),
  pick(/function stageTrackerGiveBackConfirm\(items, who\) \{[\s\S]*?\n    \}\n/, 'stageTrackerGiveBackConfirm'),
].join('\n');
const api = new Function(src + '; return { confirm: stageTrackerGiveBackConfirm };')();

function row(over) {
  return Object.assign({ repo: 'acme/widgets', number: 7, kind: 'issue', stage: 10, modifiers: [] }, over);
}

test('the single confirm names the label, the note and the next pass', () => {
  const c = api.confirm([row()], '@clubanderson');
  assert.equal(c.title, 'Give it back to agents');
  assert.ok(c.message.includes('acme/widgets#7'), c.message);
  assert.ok(c.message.includes('`hive: churn-triaged`'), c.message);
  assert.ok(c.message.includes('note naming you'), c.message);
  assert.ok(c.message.includes('offers it to agents again on its next pass'), c.message);
  assert.equal(c.confirmLabel, 'Give it back to agents');
});

test('the bulk confirm counts the issues', () => {
  const c = api.confirm([row(), row({ number: 8 })], '@clubanderson');
  assert.ok(c.title.startsWith('Give these back to agents (2)'), c.title);
  assert.ok(c.message.includes('acme/widgets#7, acme/widgets#8'), c.message);
  assert.equal(c.confirmLabel, 'Give them back to agents');
});

// Every table that names the action carries the same words, so the menu, the
// busy toast, the result line and the acted badge never disagree.
test('the action is wired through every naming table', () => {
  const labels = pick(/const STAGE_TRACKER_ACTION_LABELS = \{[\s\S]*?\n    \};\n/, 'STAGE_TRACKER_ACTION_LABELS');
  assert.ok(/'decide:give-back-to-agents': 'Give it back to agents'/.test(labels), labels);
  const acted = pick(/const STAGE_TRACKER_ACTED_LABELS = \{[\s\S]*?\n    \};\n/, 'STAGE_TRACKER_ACTED_LABELS');
  assert.ok(/'give-back-to-agents': 'Give it back to agents'/.test(acted), acted);
  const optionIds = pick(/const STAGE_TRACKER_ACTED_OPTION_ID = [^\n]*\n/, 'STAGE_TRACKER_ACTED_OPTION_ID');
  assert.ok(/'give-back-to-agents': 'decide:give-back-to-agents'/.test(optionIds), optionIds);
  const ledger = pick(/const STAGE_TRACKER_ACTION_LEDGER_NAME = [^\n]*\n/, 'STAGE_TRACKER_ACTION_LEDGER_NAME');
  assert.ok(/'decide:give-back-to-agents': 'give-back-to-agents'/.test(ledger), ledger);
  assert.ok(/'decide:give-back-to-agents': 'Giving it back to agents…'/.test(html), 'busy label');
  assert.ok(/'given-back-to-agents': 'given back to agents'/.test(html), 'result words');
  // The click maps the row whose decision offers it, like release-filed-for-help.
  assert.ok(/id === 'decide:give-back-to-agents'/.test(html), 'the remap branch');
  // The payload confirm and the server decision id share the verb.
  assert.ok(/case 'decide:give-back-to-agents':/.test(html), 'the payload case');
});
