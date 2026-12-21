// The Activity Monitor's plain-language merge-train state (hivecommons/hive):
// a train member's row says what the train is doing in words beside its rail
// ("merge train · rebase possible"), not only a rail accent and a bare place.
// The phrases live in one table, STAGE_TRACKER_TRAIN_STATE_PHRASE, keyed by
// the merge_train.state slug the server sends (prstage.MergeTrainState* in
// Go); the phrase is visible text, not a tooltip. The functions are lifted
// straight out of index.html so this runs against the shipped source.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const constLine = name => {
  const m = html.match(new RegExp('^\\s*const ' + name + ' = .*$', 'm'));
  assert.ok(m, name + ' not found');
  return m[0];
};
const constBlock = name => {
  const start = html.indexOf('const ' + name + ' = ');
  assert.ok(start >= 0, name + ' not found');
  const end = html.indexOf(';\n', start);
  assert.ok(end > start, name + ' has no terminating semicolon');
  return html.slice(start, end + 1);
};
const fnSrc = name => {
  const start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
};
const src = [
  constBlock('STAGE_TRACKER_TRAIN_STATE_PHRASE'), constBlock('STAGE_TRACKER_TRAIN_STATE_PERSON'),
  constLine('STAGE_TRACKER_TRAIN_STATE_FRONT'), constLine('STAGE_TRACKER_TRAIN_ACCENTS'),
  fnSrc('stageTrackerTrain'), fnSrc('stageTrackerRowTrain'), fnSrc('stageTrackerTrainKey'),
  fnSrc('stageTrackerTrainAccentClass'), fnSrc('stageTrackerTrainStatePhrase'),
  fnSrc('stageTrackerTrainStateChipHtml'), fnSrc('stageTrackerTrainRowClass'),
].join('\n');
const api = new Function(
  'function esc(s) { return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }\n' +
  src + '\nreturn { STAGE_TRACKER_TRAIN_STATE_PHRASE, STAGE_TRACKER_TRAIN_STATE_PERSON,' +
  ' stageTrackerTrainStatePhrase, stageTrackerTrainStateChipHtml, stageTrackerTrainRowClass };'
)();

const item = (n, state, front, over) => Object.assign({
  repo: 'hivecommons/hive', number: n, kind: 'pr', title: 'PR ' + n, stage: 80,
  merge_train: Object.assign({ id: 'v6#' + front, state, front, head_number: front, position: 2, size: 3, length: 3, overlap_files: ['tracker.css'] }, over || {}),
}, {});

// Every merge-train state renders its exact phrase, as visible text.
// [state, rendered phrase, row, table template]
const cases = [
  ['front', 'merge train · front', item(101, 'front', 101, { position: 1 }), 'merge train · front'],
  ['queued-behind', 'merge train · rebase possible', item(102, 'queued-behind', 101), 'merge train · rebase possible'],
  ['rebasing', 'merge train · rebasing', item(103, 'rebasing', 101, { attempt: 1, max_attempts: 2 }), 'merge train · rebasing'],
  ['rebase-exhausted', 'merge train · rebase failed · needs a person', item(104, 'rebase-exhausted', 101, { attempt: 2, max_attempts: 2 }), 'merge train · rebase failed · needs a person'],
  ['duplicate-of', 'merge train · duplicate of #101 · needs a pick', item(105, 'duplicate-of', 101), 'merge train · duplicate of #{front} · needs a pick'],
  ['claim-conflict', 'merge train · a claim is holding the train · needs a decision', item(106, 'claim-conflict', 101), 'merge train · a claim is holding the train · needs a decision'],
  ['admitted', 'merge train · joining the next pass', item(107, 'admitted', 101), 'merge train · joining the next pass'],
];

test('each merge-train state renders its exact plain phrase', () => {
  for (const [state, phrase, it, template] of cases) {
    assert.strictEqual(api.STAGE_TRACKER_TRAIN_STATE_PHRASE[state], template, state + ' table phrase');
    assert.strictEqual(api.stageTrackerTrainStatePhrase(it.merge_train), phrase, state + ' phrased');
    const chip = api.stageTrackerTrainStateChipHtml(it);
    assert.ok(chip.includes('data-ham-train-state="' + state + '"'), state + ' chip carries its state: ' + chip);
    // The phrase is visible text, not only a title/aria attribute.
    const text = chip.replace(/<[^>]+>/g, '');
    assert.strictEqual(text, phrase, state + ' phrase is row text');
  }
});

test('duplicate-of names the front it duplicates', () => {
  const it = item(205, 'duplicate-of', 15402);
  assert.strictEqual(api.stageTrackerTrainStatePhrase(it.merge_train), 'merge train · duplicate of #15402 · needs a pick');
});

test('claim-conflict says a claim is holding the train', () => {
  const it = item(206, 'claim-conflict', 15793);
  assert.ok(/a claim is holding the train/.test(api.stageTrackerTrainStatePhrase(it.merge_train)));
});

test('a row that rides no train renders no phrase', () => {
  assert.strictEqual(api.stageTrackerTrainStatePhrase(null), '');
  assert.strictEqual(api.stageTrackerTrainStatePhrase({}), '');
  assert.strictEqual(api.stageTrackerTrainStateChipHtml({ repo: 'hivecommons/hive', number: 300, kind: 'pr', stage: 80 }), '');
  const lone = { repo: 'hivecommons/hive', number: 301, kind: 'issue', stage: 50, linked_prs: [] };
  assert.strictEqual(api.stageTrackerTrainStateChipHtml(lone), '');
});

test('the phrase comes from the single table', () => {
  // The function holds no literal: changing the table changes the words.
  const saved = api.STAGE_TRACKER_TRAIN_STATE_PHRASE['rebasing'];
  api.STAGE_TRACKER_TRAIN_STATE_PHRASE['rebasing'] = 'merge train · test words {front}';
  try {
    assert.strictEqual(api.stageTrackerTrainStatePhrase({ state: 'rebasing', front: 9 }), 'merge train · test words 9');
  } finally {
    api.STAGE_TRACKER_TRAIN_STATE_PHRASE['rebasing'] = saved;
  }
});

test('the rail still renders alongside the phrase', () => {
  const front = item(401, 'front', 401, { position: 1 });
  const member = item(402, 'queued-behind', 401);
  assert.strictEqual(api.stageTrackerTrainRowClass(front, null, member, 0), ' ham-train ham-train-k0 ham-train-front');
  assert.strictEqual(api.stageTrackerTrainRowClass(member, front, null, 0), ' ham-train ham-train-k0 ham-train-last');
  // Both surfaces are present for the same row: the rail class and the words.
  assert.ok(api.stageTrackerTrainRowClass(member, front, null, 0).includes('ham-train'));
  assert.ok(api.stageTrackerTrainStateChipHtml(member).includes('merge train · rebase possible'));
});

test('a state a person must resolve draws in the person colour', () => {
  for (const state of ['rebase-exhausted', 'duplicate-of', 'claim-conflict']) {
    assert.strictEqual(api.STAGE_TRACKER_TRAIN_STATE_PERSON[state], true, state);
    assert.ok(api.stageTrackerTrainStateChipHtml(item(500, state, 101)).includes('ham-train-state-person'), state);
  }
  assert.ok(!api.stageTrackerTrainStateChipHtml(item(501, 'queued-behind', 101)).includes('ham-train-state-person'));
});
