// The Throughput section's Flow panel (hivecommons/hive#28692):
// static/flow-panel.js words what `flow` of /api/stage-tracker counted.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const panel = require('./static/flow-panel.js');

const read = f => fs.readFileSync(path.join(__dirname, f), 'utf8');
const answer = control => ({
  open_issues: 31, open_prs: 53, merged: { velocity_series: [20, 22, 24] },
  flow: { produced_series: [9, 12], control: Object.assign({
    enabled: true, targets: { merges_per_hour_min: 20 }, open_items_max: 60, by_producers: 8, by_people: 4, by_unknown: 0,
    stages: { ready: 3, working: 9, ci: 12, review: 21, merging: 4, person: 6, stuck: 2 }, open_series: [80, 84],
    merged_recent: 9, recent_minutes: 20, merged_hour: 24, merged_average: 21.5, average_since: '2026-12-30T14:00:00Z',
    advice: { state: 'slower', line: '84 items are open, the target is at most 60. Run the producers one step less often.', limit: { stage: 'review', count: 21, line: 'Review: 21 pull requests are in review.' },
      changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h', reason: 'x' }] },
  }, control) },
});

test('three gauges, the limiting stage and the advice, from the answer alone', () => {
  const v = panel.view(answer());
  assert.equal(v.produced, '12 opened in the last hour');
  assert.equal(v.producedBy, '8 by producers, 4 by people');
  assert.equal(v.working, '84 open');
  assert.equal(v.workingBy, '31 issues, 53 pull requests. Checks 12, review 21, waiting for a person 6, stuck 2');
  assert.equal(v.merged, '24 merged in the last hour');
  assert.match(v.mergedBy, /^9 in the last 20 minutes\. 21\.5 per hour on average since /);
  assert.match(panel.view(answer({ average_since: undefined })).mergedBy, /21\.5 per hour on average over 24 hours$/);
  assert.equal(v.limit, 'Limiting stage: Review: 21 pull requests are in review.');
  assert.match(v.advice, /^Advice: 84 items are open/);
  assert.equal(v.changes, 'How often they would run: quality from 3h to 4h.');
  assert.deepEqual(v.lines, { produced: [9, 12], working: [80, 84], merged: [20, 22, 24] });
  assert.match(panel.view(answer({ by_unknown: 1 })).producedBy, /1 not known yet$/);
});

test('an open-items target that is not set says which number stands in', () => {
  assert.match(panel.view(answer()).openHint, /now 60, the governor.s surge threshold/);
  assert.equal(panel.view(answer({ targets: { open_items_max: 60 } })).openHint, '');
});

test('no numbers yet is a dash, never 0, and an off switch says so', () => {
  for (const d of [null, {}, { flow: {} }]) {
    const v = panel.view(d);
    assert.equal(v.produced, '– opened in the last hour');
    assert.equal(v.working, '– open');
    assert.equal(v.merged, '– merged in the last hour');
    assert.equal(v.advice, 'Reading the numbers…');
  }
  const off = panel.view(answer({ enabled: false, advice: undefined }));
  assert.equal(off.advice, 'Advice is off.');
  assert.equal(off.limit, '');
  assert.equal(off.enabled, false);
});

test('targets: empty is none, and a wrong number is refused with a plain sentence', () => {
  assert.deepEqual(panel.targetsOf({ merges_per_hour_min: '20', merges_per_hour_max: ' 30 ', open_items_max: '', waiting_for_person_max: '0' }).targets,
    { merges_per_hour_min: 20, merges_per_hour_max: 30, open_items_max: 0, waiting_for_person_max: 0 });
  for (const bad of ['-1', '2.5', 'x', '10001']) assert.match(panel.targetsOf({ open_items_max: bad }).error, /whole numbers/);
  assert.match(panel.targetsOf({ merges_per_hour_min: '30', merges_per_hour_max: '20' }).error, /below the lower/);
});

test('the page carries the loader only, and the panel uses theme variables', () => {
  const page = read('static/index.html');
  assert.ok(page.includes("const FLOW_PANEL_SCRIPT = '/flow-panel.js'"));
  assert.ok(!page.includes('.flow-gauge') && !page.includes('data-flow-line'));
  assert.doesNotMatch(read('static/flow-panel.css'), /#[0-9a-f]{3,8}\b|rgba?\(/i);
  assert.doesNotMatch(panel.markup(), /style=|\son[a-z]+=/);
});

test('the card is made once, first in the section, and drawn from the last answer when the script is in', () => {
  const src = read('static-src/js/throughput.js');
  const code = src.slice(src.indexOf("    const FLOW_PANEL_SCRIPT"), src.indexOf("    // Every stage-tracker answer and a change of the section's Repo draw it."));
  const added = [], drawn = [];
  let card = null, see;
  const element = tag => ({ tag, style: {}, addEventListener(type, fn) { this['on' + type] = fn; } });
  const counts = { parentNode: { firstChild: 'first', insertBefore(el, before) { assert.equal(before, 'first'); assert.equal(card, null); card = el; } } };
  const document = { createElement: element, head: { appendChild: el => added.push(el) }, documentElement: { getAttribute: () => 'desktop' },
    getElementById: id => id === 'flow-panel' ? card : counts };
  class IntersectionObserver { constructor(fn) { see = fn; } observe() {} disconnect() {} }
  const window = {};
  const sync = new Function('document', 'window', 'IntersectionObserver', code + '\nreturn flowPanelSync;')(document, window, IntersectionObserver);
  sync(null); sync({ flow: { n: 1 } }); sync({ flow: { n: 2 } });
  assert.equal(card.style.minHeight, '20rem');
  assert.equal(added.length, 0, 'nothing is fetched while the section is folded or off screen');
  see([{ isIntersecting: true }]);
  assert.deepEqual(added.map(el => el.href || el.src), ['/flow-panel.css', '/flow-panel.js']);
  window.HiveFlowPanel = { update: (el, d) => drawn.push([el === card, d && d.flow.n]) };
  added[1].onload();
  assert.deepEqual(drawn, [[true, 2]]);
});
