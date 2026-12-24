// Hive activity monitor label facets (hivecommons/hive): stage/NNN chips
// first by number then every other label alphabetically, the "+N more"
// dialog data, and the synthetic Needs human / On hold facets (stage and
// modifier predicates, hivecommons/hive#15008). Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const pick = (begin, end) => {
  const m = html.match(new RegExp('// ' + begin + '\\n([\\s\\S]*?)// ' + end));
  assert.ok(m, begin + ' not found');
  return m[1];
};
const constLine = name => {
  const m = html.match(new RegExp('^\\s*const ' + name + ' = .*$', 'm'));
  assert.ok(m, name + ' not found');
  return m[0];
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
  constLine('STAGE_TRACKER_PAGE_SIZES'), constLine('STAGE_TRACKER_DEFAULT_PAGE_SIZE'), constLine('STAGE_TRACKER_LABEL_CHIP_LIMIT'),
  constLine('STAGE_TRACKER_MS_PER_HOUR'), constLine('STAGE_TRACKER_AGE_MS'), constLine('STAGE_TRACKER_LABEL_FAMILIES'), constLine('STAGE_TRACKER_SORTS'), constLine('STAGE_TRACKER_ACTED_FILTERS'),
  constLine('STAGE_TRACKER_NEEDS_HUMAN_STAGES'), constLine('STAGE_TRACKER_NEEDS_HUMAN_AUTHOR_STAGES'), constLine('STAGE_TRACKER_NEEDS_HUMAN_MODS'),
  fnSrc('stageTrackerDefaultFilter'), fnSrc('stageTrackerNormalizeFilter'), fnSrc('stageTrackerLabelFamily'), fnSrc('stageTrackerIsStandingMeta'),
  constLine('STAGE_TRACKER_SIMPLE_MARKERS'), constLine('STAGE_TRACKER_SIMPLE_DECISION_WORD'), constLine('STAGE_TRACKER_SIMPLE_DATE_CHARS'),
  html.match(/const STAGE_TRACKER_SIMPLE_COLUMNS = \[[\s\S]*?\];/)[0],
  fnSrc('stageTrackerSimpleState'), fnSrc('stageTrackerSimpleSubject'), fnSrc('stageTrackerSimpleAge'),
  fnSrc('stageTrackerMatches'), fnSrc('stageTrackerIsReviewNote'), fnSrc('stageTrackerVisible'),fnSrc('stageTrackerRowStage'), fnSrc('stageTrackerLabelsOn'), fnSrc('stageTrackerRowSet'),
  pick('label facet helpers begin', 'label facet helpers end'),
  pick('label facet model begin', 'label facet model end'),
].join('\n');
const h = new Function(src + '; return { STAGE_TRACKER_LABEL_CHIP_LIMIT, stageTrackerDefaultFilter, stageTrackerNormalizeFilter, stageTrackerItemOnHold, stageTrackerItemNeedsHuman, stageTrackerLabelCompare, stageTrackerLabelFacets, stageTrackerLabelDialogData };')();
const F = over => Object.assign(h.stageTrackerDefaultFilter(), over);
const item = (n, labels, ownership) => ({ kind: 'issue', repo: 'a/b', number: n, labels, ownership });

test('comparator: stage/NNN numerically first, then alphabetical case-insensitive', () => {
  const labels = ['needs-kind', 'stage/100-merge-queue', 'Bug', 'stage/045-needs-decision', 'hold', 'stage/010-actionable', 'author/human', 'stage/085-needs-decision', 'needs-human'];
  assert.deepStrictEqual(labels.slice().sort(h.stageTrackerLabelCompare),
    ['stage/010-actionable', 'stage/045-needs-decision', 'stage/085-needs-decision', 'stage/100-merge-queue', 'author/human', 'Bug', 'hold', 'needs-human', 'needs-kind']);
  assert.ok(h.stageTrackerLabelCompare('stage/9-x', 'stage/10-y') < 0, 'numeric, not lexical');
  assert.ok(h.stageTrackerLabelCompare('stage/010-a', 'aaa') < 0, 'any stage label sorts before any other label');
  assert.strictEqual(h.stageTrackerLabelCompare('x', 'x'), 0);
});

test('facets are ordered, count every label and promote selected overflow labels into the row', () => {
  const items = [item(1, ['bug', 'stage/045-needs-decision']), item(2, ['stage/010-actionable', 'Bug']), item(3, ['hold'])];
  const fac = h.stageTrackerLabelFacets(items, F());
  assert.deepStrictEqual(fac.chips.map(c => [c.label, c.count]), [['bug', 2], ['hold', 1]], 'raw stage/NNN labels are not chips: the nine stages are');
  assert.strictEqual(fac.hidden, 0);
  const limit = h.STAGE_TRACKER_LABEL_CHIP_LIMIT;
  const wide = Array.from({ length: limit + 10 }, (_, i) => item(100 + i, ['z-' + String(i).padStart(3, '0')]));
  const over = h.stageTrackerLabelFacets(wide, F({ labels: ['z-' + String(limit + 9).padStart(3, '0')] }));
  assert.strictEqual(over.all.length, limit + 10, 'every label is listed for the dialog');
  assert.strictEqual(over.chips.length, limit + 1, 'the selected overflow label joins the row');
  assert.strictEqual(over.hidden, 9);
  assert.ok(over.chips[over.chips.length - 1].on);
});

test('dialog data filters by case-insensitive substring and keeps selected labels', () => {
  const items = [item(1, ['area/ui', 'kind/bug']), item(2, ['kind/feature', 'hold'])];
  const fac = h.stageTrackerLabelFacets(items, F({ labels: ['hold'] }));
  const d = h.stageTrackerLabelDialogData(fac, 'KIND');
  assert.deepStrictEqual(d.rows.map(c => c.label), ['hold', 'kind/bug', 'kind/feature']);
  assert.deepStrictEqual([d.total, d.selected, d.query], [4, 1, 'kind']);
  assert.strictEqual(h.stageTrackerLabelDialogData(fac, '').rows.length, 4);
});

test('needs-human: stage/modifier predicate, labels alone never qualify (hivecommons/hive#15008)', () => {
  const it = (n, stage, mods, extra) => Object.assign({ kind: 'issue', repo: 'a/b', number: n, stage, modifiers: mods, labels: [] }, extra || {});
  assert.strictEqual(h.stageTrackerItemNeedsHuman(it(1, 40, [], { labels: ['needs-signal'] })), false, '040 PR in progress (#14976)');
  assert.strictEqual(h.stageTrackerItemNeedsHuman(it(2, 80, ['hold'])), false, 'ready for auto merge + hold (#7563)');
  assert.strictEqual(h.stageTrackerItemOnHold(it(2, 80, ['hold'])), true);
  assert.strictEqual(h.stageTrackerItemNeedsHuman(it(3, 45, ['hold'])), false, 'hold wins over a needs-decision stage');
  for (const st of [15, 45, 85, 90]) assert.strictEqual(h.stageTrackerItemNeedsHuman(it(4, st, [])), true, 'stage ' + st);
  assert.strictEqual(h.stageTrackerItemNeedsHuman(it(5, 71, [], { author_kind: 'human' })), true);
  assert.strictEqual(h.stageTrackerItemNeedsHuman(it(6, 71, [], { author_kind: 'clanker' })), false);
  assert.strictEqual(h.stageTrackerItemNeedsHuman(it(7, 72, [], { author_kind: 'human' })), true);
  for (const m of ['needs-human', 'needs-decision', 'unauthorized']) assert.strictEqual(h.stageTrackerItemNeedsHuman(it(8, 50, [m])), true, m);
  for (const m of ['stalled', 'blocked-on-pr', 'regressed', 'draft']) assert.strictEqual(h.stageTrackerItemNeedsHuman(it(9, 60, [m])), false, m);
  assert.strictEqual(h.stageTrackerItemNeedsHuman({ kind: 'pr', number: 10, labels: ['needs-human'] }), false, 'a label without the modifier is not enough');
  assert.strictEqual(h.stageTrackerItemNeedsHuman(null), false);
});

test('your-turn counts server-marked rows and on-hold respects the ownership decision', () => {
  const yourTurn = (n) => item(n, [], { your_turn: true, reason_code: 'parked_needs_decision' });
  const waitingElsewhereHold = (n) => ({ ...item(n, [], { waiting_elsewhere: true }), modifiers: ['hold'] });
  const waitingElsewhereOther = (n) => item(n, [], { your_turn: false, waiting_elsewhere: true, reason_code: 'adjudicator_wait' });
  const notYourTurn = (n) => ({ ...item(n, [], {}), stage: 45 });
  // A hold pill on a row whose decision is neither your_turn nor
  // waiting_elsewhere (the hive's turn): still on hold — the pill must not
  // drop the row out of both chips.
  const heldHiveTurn = (n) => ({ ...item(n, [], { your_turn: false }), modifiers: ['hold'] });
  const items = [yourTurn(1), yourTurn(2), waitingElsewhereHold(3), waitingElsewhereOther(4), notYourTurn(5), heldHiveTurn(6), { ...item(7, []), waiting_on_you: true }];
  const fac = h.stageTrackerLabelFacets(items, F());
  assert.deepStrictEqual(items.filter(h.stageTrackerItemNeedsHuman).map(it => it.number), [1, 2]);
  assert.deepStrictEqual(items.filter(h.stageTrackerItemOnHold).map(it => it.number), [3, 6]);
  // The On hold chip is the row's own marker, the one the row shows.
  items[2].simple = items[5].simple = { stage: 'Open', marker: 'hold' };
  const onHold = f => h.stageTrackerLabelFacets(f ? items : [], F(f || {})).stages.find(c => c.name === 'On hold');
  // The Your turn facet counts the server's waiting_on_you set (#24141).
  assert.deepStrictEqual([fac.yourTurn.count, fac.yourTurn.on], [1, false]);
  assert.strictEqual(fac.needsHuman, undefined, 'the needs-human facet is retired');
  assert.deepStrictEqual(onHold({}), { name: 'On hold', count: 2, on: false });
  assert.deepStrictEqual(h.stageTrackerLabelFacets(items, F({ waitingOnYou: true })).yourTurn.on, true);
  assert.deepStrictEqual(onHold({ stages: ['On hold'] }).on, true);
  assert.deepStrictEqual([h.stageTrackerLabelFacets([], F()).yourTurn.count, onHold().count], [0, 0], 'chips always exist');
  assert.strictEqual(h.stageTrackerLabelDialogData(h.stageTrackerLabelFacets(items, F({ waitingOnYou: true, stages: ['On hold'] })), '').selected, 2);
  // A legacy needsHuman filter migrates to Your turn (stageTrackerNormalizeFilter).
  const mig = h.stageTrackerNormalizeFilter(F({ needsHuman: true }));
  assert.deepStrictEqual([mig.needsHuman, mig.waitingOnYou], [false, true]);
});

test('a standing meta issue (bot Dependency Dashboard, Hive Advisory Report) offers no chips and no facet counts', () => {
  const deps = Object.assign(item(52, ['needs-kind', 'triage/accepted']), { bucket: 'dependency_dashboard', stage: 85, ownership: { your_turn: false } });
  const advisory = Object.assign(item(53, ['hive/advisory']), { bucket: 'hive_advisory', ownership: { your_turn: false } });
  const fac = h.stageTrackerLabelFacets([item(1, ['bug']), deps, advisory], F());
  assert.deepStrictEqual(fac.all.map(x => x.label), ['bug']);
  assert.strictEqual(fac.yourTurn.count, 0, 'a dashboard parked at 085 is not in your turn');
});
