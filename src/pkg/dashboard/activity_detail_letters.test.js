// The activity-detail widget's letter affordances follow the row's state:
// the same matrix as the Activity Monitor's gate pill and row menu. On a
// head whose CI is red or inconclusive the widget hides `a` (approve) and
// `m` (merge); only a red head names `l` "Ask author to fix CI". An
// inconclusive head and a sentinel hold keep "Let hive decide"
// (hivecommons/hive#24344). On a green head it shows the present set; a hold
// row keeps `h`. Runs the shipped hive-widget-actions block out of the
// canonical widget source.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'ubersichtwidget', 'activity-detail.widget.jsx'), 'utf8');
const START = '// hive-widget-actions:start';
const END = '// hive-widget-actions:end';
const at = source.indexOf(START);
const end = source.indexOf(END);
assert.ok(at >= 0 && end > at, 'activity-detail source carries the actions block');
const block = source.slice(at + START.length, end);
const ctx = vm.createContext({});
vm.runInContext(block + '\nthis.hiveWidgetRowActions = hiveWidgetRowActions; this.hiveWidgetCIBlocks = hiveWidgetCIBlocks;', ctx);
const actions = ctx.hiveWidgetRowActions;

const letters = it => Array.from(actions(it), a => a.letter);
const named = (it, letter) => (actions(it).find(a => a.letter === letter) || {}).name;

// The server's decisions for a parked PR, as the payload carries them.
const serverDecisions = (nudgeLabel) => [
  { action: 'decide:delegate', label: nudgeLabel || 'Let hive decide', enabled: true },
  { action: 'decide:approve', label: 'Approve', enabled: true },
  { action: 'decide:queue-merge', label: 'Approve and let hive merge', enabled: true },
  { action: 'hold', label: 'Hold', enabled: true },
];
const row = (ci, extra) => Object.assign({ repo: 'acme/api', number: 73, kind: 'pr', ci, decisions: serverDecisions() }, extra || {});

test('CI red: the letters are l and h only, and l is the author nudge', () => {
  const it = row('red');
  assert.strictEqual(ctx.hiveWidgetCIBlocks(it), true);
  assert.deepStrictEqual(letters(it), ['l', 'h']);
  assert.ok(letters(it).indexOf('a') < 0, 'no approve letter');
  assert.ok(letters(it).indexOf('m') < 0, 'no merge letter');
  assert.strictEqual(named(it, 'l'), 'Ask author to fix CI');
});

test('CI red: the server relabel wins for the decision letter', () => {
  const it = row('red', { decisions: serverDecisions('Ask author to fix CI') });
  assert.strictEqual(named(it, 'l'), 'Ask author to fix CI');
});

test('CI inconclusive: no approve or merge, and l stays a decision', () => {
  for (const ci of ['inconclusive']) {
    const it = row(ci);
    assert.deepStrictEqual(letters(it), ['l', 'h'], ci);
    assert.strictEqual(named(it, 'l'), 'Let hive decide', ci);
  }
});

test('a sentinel hold keeps l as Let hive decide, red or green', () => {
  for (const ci of ['green', 'red', 'inconclusive']) {
    const it = row(ci, { sentinelAlert: true });
    assert.strictEqual(named(it, 'l'), 'Let hive decide', ci);
  }
});

test('CI green: approve, decide, merge and hold are all offered', () => {
  const it = row('green');
  assert.strictEqual(ctx.hiveWidgetCIBlocks(it), false);
  assert.deepStrictEqual(letters(it), ['l', 'a', 'm', 'h']);
  assert.strictEqual(named(it, 'a'), 'Approve');
  assert.strictEqual(named(it, 'l'), 'Let hive decide');
  assert.strictEqual(named(it, 'm'), 'Merge');
});

test('needs-human for another reason is unchanged: the server set stands', () => {
  // No CI evidence, a reviewer ask and a sentinel: whatever the server lists.
  const it = { repo: 'acme/api', number: 9, kind: 'pr', needsHuman: true,
    decisions: [ { action: 'decide:approve', label: 'Approve', enabled: true }, { action: 'decide:delegate', label: 'Let hive decide', enabled: true }, { action: 'hold', label: 'Hold', enabled: true } ] };
  assert.deepStrictEqual(letters(it), ['a', 'l', 'h']);
  assert.strictEqual(named(it, 'l'), 'Let hive decide');
});

test('hold rows keep h, red or green', () => {
  for (const ci of ['green', 'red']) {
    assert.ok(letters(row(ci)).indexOf('h') >= 0, ci + ' keeps the hold letter');
  }
  const held = row('green', { decisions: [{ action: 'release', label: 'Release hold', enabled: true }] });
  assert.deepStrictEqual(letters(held), ['h']);
  assert.strictEqual(named(held, 'h'), 'Release hold');
});

test('regression: no approve or merge letter on a red head', () => {
  for (const ci of ['red', 'inconclusive']) {
    const ls = letters(row(ci));
    assert.ok(ls.indexOf('a') < 0 && ls.indexOf('m') < 0, ci + ': ' + ls.join(','));
  }
});
