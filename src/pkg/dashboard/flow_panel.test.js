// The Throughput section's Flow panel (hivecommons/hive#28692):
// static/flow-panel.js words what `flow` of /api/stage-tracker counted.
// The upgrade card and its one button are hivecommons/hive#28744.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const panel = require('./static/flow-panel.js');

const read = f => fs.readFileSync(path.join(__dirname, f), 'utf8');
const answer = control => ({
  open_issues: 31, open_prs: 53, health: { moving: 49 }, merged: { velocity_series: [20, 22, 24] },
  flow: { produced_series: [9, 12], moving_series: [44, 47], control: Object.assign({
    enabled: true, targets: {}, targets_in_force: { merges_per_hour_min: 20, merges_per_hour_max: 30, in_work_max: 90, waiting_for_person_max: 10 },
    say: { about: 'too-much', line: 'Too much in work: 138 items against a limit of 90.', source: '138 rows the hive can move now, from the activity monitor. The limit is 90.' },
    by_producers: 8, by_people: 4, by_unknown: 0,
    stages: { ready: 3, working: 9, ci: 12, review: 21, merging: 4, person: 6, stuck: 2 }, open_series: [80, 84],
    merged_recent: 9, recent_minutes: 20, merged_hour: 24, merged_average: 21.5,
    advice: { state: 'slower', line: 'Run the producers one step less often.', limit: { stage: 'review', count: 21, line: 'Review: 21 changes are in review.' },
      id: 'abc123', changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h', reason: 'x' }] },
  }, control) },
});

test('the top level is four numbers, one sentence and one switch, with no target set', () => {
  const v = panel.view(answer());
  assert.deepEqual([v.produced, v.working, v.open, v.merged], ['12 per hour', '49 in work', '84 items', '24 per hour']);
  assert.equal(v.mergedOutside, false);
  assert.equal(v.say, 'Too much in work: 138 items against a limit of 90.');
  assert.deepEqual(v.lines, { produced: [9, 12], working: [44, 47, 49], open: [80, 84, 84], merged: [20, 22, 24] });

  const top = panel.markup().split('<details')[0];
  const count = re => (top.match(re) || []).length;
  assert.equal(count(/data-flow="say"/g), 1, 'one sentence');
  assert.equal(count(/<p[ >]/g), 1, 'and no other text line');
  assert.equal(count(/class="flow-big"/g), 4, 'four numbers');
  assert.deepEqual([...top.matchAll(/class="flow-name">([^<]*)</g)].map(m => m[1]), ['Producing', 'Open', 'Working', 'Merging'], 'in the order work goes');
  assert.equal(count(/<fieldset/g), 1, 'one switch');
  const [state, turn] = top.split('<section');
  // "Beside the sentence" starts at the sentence: the filters' Show all is
  // above it and not an action on the sentence.
  const beside = (state.split('data-flow="say"')[1] || '');
  assert.ok((state.match(/<button/g) || []).length <= 4, 'the card itself: Show all, the advice\'s Apply, Start a fix and Request upgrade, each hidden until it applies');
  assert.ok((beside.match(/<button/g) || []).length <= 3, 'beside the sentence: the advice\'s Apply, Start a fix and Request upgrade, each hidden until it applies');
  assert.equal((turn.match(/<button/g) || []).length, 2, 'Your turn: select all, approve');
  assert.deepEqual([...top.matchAll(/<select data-flow-filter="([^"]*)"/g)].map(m => m[1]), ['repo', 'workflow', 'for', 'author'], 'the four choices of what to show');
  assert.equal(count(/<select/g), 4, 'and no other');
  assert.equal(count(/<(form|textarea)|type="(number|text|checkbox)"/g), 0, 'no setting');
  assert.doesNotMatch(top, /cadence|lane|acmm|governor|bucket|github|pull request/i);
  assert.match(panel.markup(), /<details class="flow-details"><summary>/, 'Details is closed');
});

test('the merge number is marked only outside the target', () => {
  const outside = (merged, target) => panel.view(answer({ merged_hour: merged, targets_in_force: target })).mergedOutside;
  const both = { merges_per_hour_min: 20, merges_per_hour_max: 30 };
  assert.deepEqual([19, 20, 30, 31].map(n => outside(n, both)), [true, false, false, true]);
  assert.equal(outside(0, { merges_per_hour_max: 5 }), false);
  assert.equal(outside(99, { merges_per_hour_min: 50 }), false);
});

test('Details has the rest', () => {
  const text = panel.view(answer()).details.join('\n');
  assert.match(text, /8 by producers, 4 by people\./);
  assert.match(text, /31 issues and 53 changes, also those on hold or blocked\. In work 49: ready 3, being worked on 9, in checks 12, in review 21, merging 4\. Not in work: waiting for a person 6, stuck 2\./);
  assert.match(text, /9 in the last 20 minutes\. 21\.5 per hour on average over 24 hours\./);
  assert.match(panel.view(answer({ average_since: '2026-12-30T14:00:00Z' })).details.join(), /on average since /);
  assert.match(text, /What limits the flow: Review: 21/);
  assert.match(text, /How often they would run: quality from 3h to 4h\./);
  assert.match(panel.view(answer({ by_unknown: 1 })).details[1], /1 not known yet\.$/);
});

test('the forge request budget in Details: what is left, when it resets, nothing when the forge reports none', () => {
  const at = '2026-12-30T15:42:00Z';
  const budget = extra => answer({ forge_budget: Object.assign({ remaining: 1320, limit: 5000, reset_at: at }, extra) });
  assert.match(panel.view(budget()).details.join('\n'), /Forge requests: 1320 of 5000 left\. They go on at /);
  assert.match(panel.view(budget({ remaining: 0, critical: true })).details.join('\n'), /Forge requests: 0 of 5000 left\. They go on at /);
  // A forge that does not say when the window starts over: what is left, no time.
  assert.doesNotMatch(panel.view(budget({ reset_at: undefined })).details.join('\n'), /They go on at/);
  assert.match(panel.view(budget({ reset_at: undefined })).details.join('\n'), /Forge requests: 1320 of 5000 left\./);
  // A forge that reports no budget at all says nothing.
  assert.ok(!panel.view(answer()).details.join('\n').includes('Forge requests'));
});

// The "Not moving" line (#28745): one part per reason that has rows, each
// opening the activity monitor on them, and no line at all with none.
test('Not moving counts what does not move, by reason', () => {
  const nm = counts => panel.view(answer({ not_moving: counts }));
  const sample = nm({ ready_not_merging: 9, oldest_ready: 2 * 3.6e12, conflicts: 4, failed_checks: 2, ai_credit_line: 1 });
  assert.deepEqual(sample.notMoving.map(p => p.key), ['ready-not-merging', 'conflicts', 'failed-checks', 'ai-credit-line']);
  assert.deepEqual(sample.notMoving.map(p => p.words),
    ['9 ready but not merging, oldest 2 h', '4 conflicts', '2 failed checks', '1 AI credit line']);
  assert.match(sample.details.join('\n'), /^Not moving: 9 ready but not merging, oldest 2 h\. 4 conflicts\. 2 failed checks\. 1 AI credit line\.$/m);

  assert.deepEqual(nm({ ready_not_merging: 1, oldest_ready: 45 * 6e10 }).notMoving.map(p => p.words), ['1 ready but not merging, oldest 45 m']);
  assert.deepEqual(nm({ duplicates: 1, disconnected: 2 }).notMoving.map(p => p.words),
    ['1 duplicate change', '2 parked after workers disconnected']);
  // A reason with 0 is not shown; with none, the line is not there.
  for (const none of [undefined, {}, { ready_not_merging: 0, conflicts: 0 }]) {
    const v = nm(none);
    assert.deepEqual(v.notMoving, []);
    assert.ok(!v.details.some(l => l.startsWith('Not moving: ')));
  }
  // The rows behind a number ride along, so the click can open the monitor.
  const withRefs = nm({ conflicts: 2, refs: { conflicts: ['acme/console#4', 'acme/console#7'] } });
  assert.deepEqual(withRefs.notMoving.map(p => p.key), ['conflicts']);
});

test('no numbers yet is a dash, never 0, and off still says how things are', () => {
  for (const d of [null, {}, { flow: {} }]) {
    const v = panel.view(d);
    assert.deepEqual([v.produced, v.working, v.open, v.merged, v.say], ['– per hour', '– in work', '– items', '– per hour', 'Reading the numbers…']);
    assert.deepEqual([v.details, v.mergedOutside], [[], false]);
  }
  const off = panel.view(answer({ enabled: false, advice: undefined, say: { line: 'On target. Nothing needs you.' } }));
  assert.equal(off.enabled, false);
  assert.equal(off.say, 'On target. Nothing needs you.');
  assert.equal(off.apply, null, 'no button without an advice');
});

// The advice's one button and the change log it feeds (plan step 2): the
// button carries the suggestion the sentence no longer spells out.
test('the advice\'s button: one beside the sentence, only with a plan to apply', () => {
  const v = panel.view(answer());
  assert.deepEqual(v.apply, { id: 'abc123', words: 'Run producers less often' });
  assert.equal(panel.view(answer({ advice: { state: 'faster', id: 'def456', changes: [{ agent: 'quality', mode: 'busy', from: '4h', to: '3h' }] } })).apply.words, 'Run producers more often');
  // Nothing to apply, or no id the hive stands behind: no button.
  for (const advice of [undefined, { state: 'steady', line: 'Within the targets.' }, { state: 'slower', changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h' }] }, { state: 'slower', id: 'abc123', changes: [] }]) {
    assert.equal(panel.view(answer({ advice })).apply, null, String(advice && advice.state));
  }
  // The button is the whole hive's: a narrowed card does not offer it.
  assert.equal(panel.filtered(answer(), narrowed(), { repo: 'acme/buzzsaw' }).apply, null);
});

test('the change log: who asked, what moved, from, to, and whether it was undone', () => {
  const log = { changes: [
    { id: 'e2', at: '2026-12-31T10:00:00Z', who: 'local', why: '8 items are in work, the target is at most 3.', changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h' }] },
    { id: 'e1', at: '2026-12-31T09:00:00Z', who: 'local', changes: [{ agent: 'quality', mode: 'busy', from: '2h', to: '3h' }, { agent: 'scanner', mode: 'busy', from: '1h', to: '2h' }], undone: true, undone_by: 'local' },
  ] };
  const v = panel.view(answer(log));
  const clock = iso => new Date(iso).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  assert.deepEqual(v.changes.map(c => c.words), [
    'local changed quality in busy from 3h to 4h, ' + clock('2026-12-31T10:00:00Z') + '.',
    'local changed quality in busy from 2h to 3h, scanner in busy from 1h to 2h, ' + clock('2026-12-31T09:00:00Z') + '.',
  ]);
  assert.equal(v.changes[0].why, '8 items are in work, the target is at most 3.');
  assert.deepEqual([v.changes[0].undone, v.changes[1].undone, v.changes[1].undoneBy], [false, true, 'local']);
  assert.deepEqual(panel.view(answer({ changes: [] })).changes, [], 'nothing applied, no log');
});

test('targets: empty is the default, and a wrong number is refused with a plain sentence', () => {
  assert.deepEqual(panel.targetsOf({ merges_per_hour_min: '20', merges_per_hour_max: ' 30 ', in_work_max: '', waiting_for_person_max: '0' }).targets,
    { merges_per_hour_min: 20, merges_per_hour_max: 30, in_work_max: 0, waiting_for_person_max: 0 });
  for (const bad of ['-1', '2.5', 'x', '10001']) assert.match(panel.targetsOf({ in_work_max: bad }).error, /whole numbers/);
  assert.match(panel.targetsOf({ merges_per_hour_min: '30', merges_per_hour_max: '20' }).error, /below the lower/);
});

test('Details says how far the running build is behind, and unknown as unknown', () => {
  const at = '2026-12-30T14:00:00Z';
  const line = u => panel.view(Object.assign({ generated_at: at }, answer({ upgrade: u }))).details.pop();
  assert.equal(line({ state: 'behind', commits_behind: 14, fixes_behind: 3, last_upgrade_at: '2026-12-30T09:00:00Z' }),
    'Running build is 14 commits behind, 3 of them fixes. Last upgrade 5 h ago.');
  assert.equal(line({ state: 'behind', commits_behind: 14 }),
    'Running build is 14 commits behind. Last upgrade is not known.');
  assert.equal(line({ state: 'up_to_date', commits_behind: 0 }), 'Running build is up to date. Last upgrade is not known.');
  assert.equal(line({ state: 'unknown' }), 'How far the running build is behind is not known. Last upgrade is not known.');
  assert.equal(line({ state: 'paused' }), 'Upgrades are paused by the hub. Last upgrade is not known.');
  assert.equal(line({ state: 'upgrading' }), 'An upgrade of the hive is being applied.');
  assert.doesNotMatch(panel.view(answer()).details.join('\n'), /Running build|Last upgrade/,
    'no upgrade card leaves no line about the running build');
  for (const d of [null, {}]) assert.equal(panel.view(d).requestUpgrade, false);
});

// The panel is loaded a second time inside a context with a window, a document
// and a fetch, so the button's wiring (not just its texts) is testable. The
// document carries what update touches beyond the card: the Details rendering
// makes its <p> elements with createElement/createTextNode, and the ownership
// gate asks each input and button whether it is a "Not moving" number.
const fakeNode = () => ({
  textContent: '', innerHTML: '', title: '', value: '', placeholder: '', checked: false,
  disabled: false, hidden: false, open: false, style: {}, attrs: {},
  classList: { toggle() {}, add() {}, remove() {} },
  listeners: {},
  addEventListener(type, fn) { this.listeners[type] = fn; },
  contains: () => false,
  querySelector() { return fakeNode(); },
  querySelectorAll: () => [],
  appendChild() {},
  setAttribute(k, v) { this.attrs[k] = v; },
  getAttribute(k) { return this.attrs[k]; },
  hasAttribute(k) { return k in this.attrs; },
});

function loadPanel(handler) {
  const window = { addEventListener() {} };
  const posts = [];
  const fetch = (url, opts) => {
    posts.push([url, opts]);
    return Promise.resolve(handler(url, opts));
  };
  const document = { activeElement: null, createElement: fakeNode, createTextNode: t => ({ text: t }) };
  window.fetch = fetch;
  const ctx = vm.createContext({ window, document, fetch, console });
  vm.runInContext(read('static/flow-panel.js'), ctx);
  return { panel: window.HiveFlowPanel, window, posts };
}

function fakeCard() {
  const bySel = new Map();
  const mk = fakeNode;
  const card = {
    innerHTML: '',
    querySelector: sel => { if (!bySel.has(sel)) bySel.set(sel, mk()); return bySel.get(sel); },
    querySelectorAll: sel => {
      if (sel === 'input, button') return ['[data-flow-upgrade]', '[data-flow-since]'].map(s => card.querySelector(s));
      if (sel === '[name="flow-mode"]') return ['mode-off', 'mode-advise', 'mode-auto'].map(s => card.querySelector(s));
      return [];
    },
  };
  const form = card.querySelector('form');
  form.elements = {};
  for (const n of ['merges_per_hour_min', 'merges_per_hour_max', 'in_work_max', 'waiting_for_person_max']) form.elements[n] = mk();
  const autoForm = card.querySelector('form.flow-auto-form');
  autoForm.elements = {};
  for (const n of ['producers', 'cadence_min_s', 'cadence_max_s', 'wait_after_change_s', 'reviewers']) autoForm.elements[n] = mk();
  return card;
}

const okJson = body => ({ ok: true, status: 200, json: () => Promise.resolve(body) });

test('the Request upgrade button shows when the hive offers it, asks the hive once, and only the owner can press it', async () => {
  const { panel: p, window, posts } = loadPanel(() => okJson({ status: 'accepted' }));
  const card = fakeCard();
  window._hiveRole = 'owner';
  p.update(card, answer({ upgrade: { state: 'behind', request: true } }));
  const btn = card.querySelector('[data-flow-upgrade]');
  assert.equal(btn.hidden, false, 'the button shows when the hive says it may');
  assert.equal(btn.disabled, false, 'the owner may press it');

  btn.listeners.click();
  await new Promise(setImmediate);
  assert.deepEqual(posts.filter(x => x[0] === '/api/self-upgrade').map(x => [x[0], x[1].method]), [['/api/self-upgrade', 'POST']], 'it calls the existing upgrade endpoint');
  assert.match(card.querySelector('[data-flow-note]').textContent, /Requested\./);
  p.update(card, answer({ upgrade: { state: 'behind', request: true } }));
  assert.equal(btn.hidden, true, 'a request already made keeps the button away');

  // Not the owner: the button stays disabled even when the hive offers it.
  const other = fakeCard();
  window._hiveRole = 'viewer';
  p.update(other, answer({ upgrade: { state: 'behind', request: true } }));
  assert.equal(other.querySelector('[data-flow-upgrade]').hidden, false);
  assert.equal(other.querySelector('[data-flow-upgrade]').disabled, true, 'only the owner can press it');

  // Nothing to request: the button stays away.
  const quiet = fakeCard();
  p.update(quiet, answer({ upgrade: { state: 'up_to_date' } }));
  assert.equal(quiet.querySelector('[data-flow-upgrade]').hidden, true);
});

test('a hidden button of the panel is not shown', () => {
  assert.match(read('static/flow-panel.css'), /\.flow-panel \.hv-btn\[hidden\] \{ display: none; \}/);
});

test('the page carries the loader only, and the panel uses theme variables', () => {
  const page = read('static/index.html');
  assert.ok(page.includes("const FLOW_PANEL_SCRIPT = '/flow-panel.js'"));
  assert.ok(!page.includes('.flow-numbers') && !page.includes('data-flow-line'));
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
  const sync = new Function('document', 'window', 'IntersectionObserver', 'prtRepo', 'setPRThroughputRepo', code + '\nreturn flowPanelSync;')(document, window, IntersectionObserver, 'acme/console', () => {});
  sync(null); sync({ flow: { n: 1 } }); sync({ flow: { n: 2 } });
  assert.equal(card.style.minHeight, '24.5rem');
  assert.equal(added.length, 0, 'nothing is fetched while the section is folded or off screen');
  see([{ isIntersecting: true }]);
  assert.deepEqual(added.map(el => el.href || el.src), ['/flow-panel.css', '/flow-panel.js']);
  window.HiveFlowPanel = { update: (el, d, section) => drawn.push([el === card, d && d.flow.n, section.repo]) };
  added[1].onload();
  assert.deepEqual(drawn, [[true, 2, 'acme/console']]);
});

// Test data, not a record: CI fills to 49 while merges slow down.
const STAGES = ['Open', 'Actionable', 'Claimed', 'PR in progress', 'CI', 'Review', 'Merge queue'];
const saturated = () => ({
  arriving: [null, 20, 22, 25, 26], leaving: [null, 27, 26, 19, 19], stages: STAGES,
  hours: [null, [20, 30, 12, 14, 10, 12, 6], [20, 32, 12, 14, 22, 12, 5], [21, 33, 12, 15, 49, 11, 3], [21, 34, 12, 15, 49, 11, 2]]
    .map((counts, i) => ({ at: new Date(Date.UTC(2026, 11, 30, 16 + i)).toISOString(), counts })),
});

test('Open says whether the queue grew, in words and with a mark', () => {
  assert.equal(panel.view(answer({ queue: { change: 12 } })).net, '\u25B2 up 12 in the last hour');
  assert.equal(panel.view(answer({ queue: { change: -8 } })).net, '\u25BC down 8 in the last hour');
  assert.equal(panel.view(answer({ queue: { change: 0 } })).net, '\u25AC the same as an hour ago');
  assert.equal(panel.view(answer()).net, '', 'nothing to compare with says nothing');
  const v = panel.view(answer({ queue: { change: 12 } }));
  assert.match(v.netSource, /^Open items: 84 now, 72 an hour ago, from the hive.s own readings of the board/);
  assert.ok(v.details.includes(v.netSource), 'without a pointer too');
  assert.equal(panel.view(answer()).netSource, '');
});

test('the gap line fills growing and shrinking apart, and splits where the lines cross', () => {
  const svg = panel.gapSvg(saturated(), 240, 28);
  const d = cls => svg.match(new RegExp('class="' + cls + '" d="([^"]*)"'))[1];
  assert.ok(d('flow-gap-up') && d('flow-gap-down'), 'both sides are drawn');
  assert.doesNotMatch(svg, /NaN|undefined/);
  assert.match(svg, /is-leaving/, 'the two lines differ in more than colour');
  const lines = svg.match(/class="flow-gap-line" d="([^"]*)"/)[1];
  assert.equal((lines.match(/[ML]/g) || []).length, 4, 'the hour nobody recorded has no point');
  const only = panel.gapSvg({ arriving: [5, 6], leaving: [1, 1] }, 240, 28);
  assert.match(only, /class="flow-gap-down" d=""/);
});

test('the gap line stands level with the lines beside it: from 0, from edge to edge', () => {
  const svg = panel.gapSvg({ arriving: [null, null, 10, 20], leaving: [null, null, 5, 10] }, 240, 28);
  assert.match(svg, /class="flow-gap-line" d="M0 14L240 1"/, 'the first recorded hour is at the left, the highest number at the top');
  assert.match(svg, /is-leaving" d="M0 20\.5L240 14"/);
  assert.match(svg, /last 2 hours\. Latest recorded hour: 20 came in, 10 left/);
});

test('one recorded hour is no history: nothing is drawn or made up', () => {
  assert.equal(panel.gapSvg({ arriving: [null, 4], leaving: [null, 2] }, 240, 28), '');
  assert.equal(panel.gapSvg(null, 240, 28), '');
  const q = saturated();
  q.hours.forEach((h, i) => { if (i !== 2) h.counts = null; });
  assert.equal(panel.bandsSvg(q, 600), '');
});

test('a full CI stage is the thickest band', () => {
  const q = saturated(), svg = panel.bandsSvg(q, 600);
  assert.equal((svg.match(/class="flow-band"/g) || []).length, STAGES.length);
  assert.doesNotMatch(svg, /NaN|undefined/);
  const height = (hour, stage) => { let n = 0; for (let y = 0; y <= 200; y += 0.5) { const s = panel.bandAt(q, 600, 34 + hour * (600 - 42) / 4, y); if (s.stage === stage) n += 0.5; } return n; };
  const last = STAGES.map((_, n) => height(4, n));
  assert.equal(last.indexOf(Math.max(...last)), 4, 'CI: ' + last);
  assert.ok(height(4, 4) > 3 * height(1, 4), 'and it grew');
});

test('every point of the bands belongs to an hour, and an unrecorded hour says so', () => {
  const q = saturated();
  for (let x = -5; x < 610; x += 1) assert.ok(q.hours[panel.bandAt(q, 600, x, 100).hour], 'x ' + x);
  assert.match(panel.bandWords(q, { hour: 3, stage: 4 }), /: CI 49, of 144 rows\.$/);
  assert.match(panel.bandWords(q, { hour: 0, stage: -1 }), /: not recorded\.$/);
  const table = panel.bandsTable(q);
  assert.equal((table.match(/<tr>/g) || []).length, 6);
  assert.match(table, /not recorded/);
});

const turnRow = over => Object.assign({ key: 'acme/console/pr#8', repo: 'acme/console', id: '8', type: 'change', title: 'Fix the loop', author: 'rita', author_trusted: true,
  why: 'It is yours to merge.', since: '2026-12-30T12:00:00Z', revision: 'abc', selectable: true,
  recommendation: { recommendation: 'approve', reason: 'The checks pass.', revision: 'abc' } }, over);

test('a Your turn row says who, why, how long and what the adjudicator thinks', () => {
  const now = Date.parse('2026-12-30T14:30:00Z');
  const v = panel.turnView(turnRow(), now);
  assert.deepEqual([v.name, v.about, v.why, v.said, v.flagged], ['acme/console#8', 'rita · waiting 2 h', 'It is yours to merge.', 'Adjudicator: approve. The checks pass.', false]);
  const w = panel.turnView(turnRow({ recommendation: undefined, selectable: false, author_trusted: false, flags: ['Workflow files', 'Author not trusted'] }), now);
  assert.deepEqual([w.said, w.about, w.flags, w.flagged, w.selectable], ['Waiting for the adjudicator.', 'rita, not trusted · waiting 2 h', 'Workflow files · Author not trusted', true, false]);
  const c = panel.turnView(turnRow({ recommendation: { recommendation: 'close', reason: 'It is covered by #9.' } }), now);
  assert.equal(c.said, 'Adjudicator: close it. It is covered by #9.');
});

test('a recommendation on record is said in its own words, shadow mode too', () => {
  const says = 'The adjudicator would recommend: approve.';
  const v = panel.turnView(turnRow({ selectable: false, recommendation: { recommendation: 'approve', says, shadow: true, reason: 'The checks pass.', revision: 'abc' } }), 0);
  assert.equal(v.said, says + ' The checks pass.');
  assert.equal(panel.selectAllTicks(v), false);
});

test('an approval of several goes to the decision endpoint, pinned to the revision that was ticked', () => {
  assert.deepEqual(panel.approval(turnRow(), 'abc', 'flow-1'), { url: '/api/repos/acme/console/items/8/decision',
    body: { decision: 'approve', type: 'pr', comment: '', head: 'abc', bulk: 'flow-1' } });
});

test('a tick holds for the version and the flags it was given for', () => {
  const ticked = { revision: 'abc', flags: '' }, now = over => panel.untick(ticked, panel.turnView(turnRow(over), 0));
  assert.equal(now({}), '');
  assert.match(now({ revision: 'def' }), /new commits/);
  assert.match(now({ selectable: false }), /recommendation changed/);
  assert.match(now({ flags: ['Security finding'] }), /look at its flags again/);
  assert.equal(panel.untick({ revision: 'abc', flags: 'Workflow files' }, panel.turnView(turnRow({ flags: ['Workflow files'] }), 0)), '', 'ticked by hand with the flag in view');
});

test('Select all recommended ticks what the adjudicator recommends and nothing flags', () => {
  const ticks = over => panel.selectAllTicks(panel.turnView(turnRow(over), 0));
  assert.equal(ticks({}), true, 'recommended, no flag');
  assert.equal(ticks({ selectable: false }), false, 'not recommended');
  assert.equal(ticks({ flags: ['Security finding'] }), false, 'a flagged row is never ticked for you');
  assert.equal(ticks({ flags: ['Workflow files'], selectable: false }), false);
});

test('Your turn says nothing before the hive sent it, and an empty list is a list', () => {
  assert.equal(panel.view(answer()).turn, null);
  assert.deepEqual(panel.view(answer({ your_turn: [] })).turn, []);
});

test('the hourly summaries are in Details, newest first, and the card has no control for sending them (#28750)', () => {
  const hours = [
    { start: '2026-12-30T15:00:00Z', line: '15:00 to 16:00 UTC: 14 merged, under the target of 20.' },
    { start: '2026-12-30T14:00:00Z', line: '14:00 to 15:00 UTC: 22 merged, on target.' },
  ];
  const details = panel.view(answer({ hours })).details;
  const at = details.indexOf('Hour by hour, newest first:');
  assert.ok(at >= 0, 'a heading before the entries');
  assert.deepEqual(details.slice(at + 1), hours.map(h => h.line));
  assert.ok(!panel.view(answer()).details.includes('Hour by hour, newest first:'), 'no heading without entries');
  assert.doesNotMatch(panel.markup(), /flow_summary|flowSummary|notif/i);
});

// The menu's Throughput chip and the card read one number (health.moving) and
// one line, so they cannot disagree; what is open is another fact.
test('Working is the Throughput chip\u2019s middle number, and never what is open', () => {
  const src = read('static-src/js/tracker-flow.js');
  const badge = new Function('renderSparkline', 'esc', src + '\nreturn { badge: stageTrackerFlowBadge, gauges: stageTrackerFlowGauges };')(() => '', String);
  for (const [moving, issues, prs] of [[62, 142, 59], [0, 5, 0], [7, 4, 3]]) {
    const d = Object.assign(answer(), { open_issues: issues, open_prs: prs, health: { moving } });
    d.flow.produced = 19; d.flow.merged = 26;
    const v = panel.view(d);
    assert.equal(v.working, badge.badge(d).text.split('/')[1] + ' in work');
    assert.deepEqual(v.lines.working, badge.gauges(d)[1].series);
    assert.equal(v.open, issues + prs + ' items');
  }
  const none = answer(); delete none.health;
  assert.equal(panel.view(none).working, '– in work', 'never the open count instead');
});

test('the sentence and the coloured number say where they are from and when it was read', () => {
  const d = Object.assign(answer(), { generated_at: '2026-12-30T21:05:00Z' }), v = panel.view(d);
  assert.match(v.source, /^138 rows the hive can move now, from the activity monitor\. The limit is 90\. Read .+\.$/);
  assert.equal(v.details[0], 'How we know: ' + v.source, 'without a pointer too');
  assert.match(v.mergedSource, /^24 merged in the last hour, from the hive.s record of merges\. The target is 20 to 30\. Read /);
});

test('no comparative word on the card without a source', () => {
  // The sentences and their sources are Go's (TestSayFlowHasASource). Here:
  // nothing else at the top level compares.
  const top = panel.markup().split('<details')[0].replace(/ (class|data-[a-z-]+)="[^"]*"/g, '');
  assert.doesNotMatch(top, /faster|slower|above|below|usual|normal|too (much|little)|slow step|backing up/i);
});

// A step's rate, speed and what stands still, from the hive's own answer.
const trackAnswer = (over, view) => ({ generated_at: '2026-12-31T15:20:00Z', view, stages: { stages: [
  { label: 'Ready for a worker', count: 4, in: 9, out: 11, time: { minutes: 9, samples: 40, window_hours: 24, record: 'the hive\'s flow record' } },
  Object.assign({ label: 'CI', count: 32, in: 30, out: 12, old_items: 5, time: { minutes: 99, samples: 36, window_hours: 24, record: 'the hive\'s flow record' } }, over),
  { label: 'Merging', count: 3, in: 4, out: 4, old_items: 1 },
] } });

test('the track\u2019s dots follow what is measured (#28911)', () => {
  assert.deepEqual([null, 0, 1, 5, 6, 40, 400].map(panel.dotsFor), [0, 0, 1, 1, 2, 8, 8]);
  assert.deepEqual([undefined, 0, 9, 99, 1e6].map(panel.dotSeconds), [0, 3, 5, 7, 9], 'a longer time is a slower dot, 3 to 9 seconds');
  const [a, b, c] = panel.trackSteps(answer(), trackAnswer(), false);
  assert.deepEqual([a.dots, a.seconds, a.bunch, a.stopped], [3, 5, false, 0]);
  assert.deepEqual([b.dots, b.seconds, b.bunch, b.stopped], [3, 7, true, 3], 'the slowest stage of Working sets its speed, and three stopped dots are the most');
  assert.deepEqual([c.dots, c.seconds, c.bunch, c.stopped], [5, 0, false, 1], 'no time known: the dots stand still');
  assert.match(b.title, /Stopped squares are old items, 5 now\./);
  assert.match(c.title, /The stopped square is an old item\. Click/);
  assert.match(b.title, /11 items left Ready for a worker in the last hour, from .*CI takes 2 hours, the median of 36 stays in the last 24 hours, from .*more came to CI than left it in the last hour, 30 and 12, from /);
  for (const t of panel.trackSteps(answer(), undefined, false)) assert.equal(t.seconds, 0, 'before the stages are read nothing moves');
  assert.deepEqual(panel.trackSteps(null, null, false).map(t => t.dots), [0, 0, 0]);
  assert.equal(panel.trackSteps(answer(), trackAnswer({ in: null, out: null }), false)[1].bunch, false, 'not on record is not a jam');
  const css = read('static/flow-panel.css');
  assert.match(css, /prefers-reduced-motion: no-preference\) \{\s*\.flow-panel \.flow-step\.is-moving i/, 'it moves only where motion is wanted');
  assert.equal(css.match(/animation: flow-go/g).length, 1);
  assert.match(css, /\.flow-panel \.flow-step\.is-moving\.is-bunched i \{/, 'as specific as the rule it changes, or the dots never bunch');
  assert.match(panel.markup(), /data-flow-track aria-hidden="true"/);
});

const often = (value, over) => Object.assign({ value, days: 28, record: 'the hive\'s flow record', series: Array(24).fill(value) }, over);

test('a figure says how it stands against the usual, in words and with a mark (#28911)', () => {
  for (const [now, usual, words] of [
    [26, 22, '\u25B2 18% above usual'], [44, 50, '\u25BC 12% below usual'], [55, 50, '\u25AC about usual'], [45, 50, '\u25AC about usual'], [56, 50, '\u25B2 12% above usual'],
    [6, 3, '\u25B2 3 more than usual'], [1, 3.2, '\u25BC 2 fewer than usual'], [3, 3.4, '\u25AC about usual'], [0, 0, '\u25AC about usual'],
    [null, 50, ''], [5, null, ''],
  ]) assert.equal(panel.usualWords(now, often(usual)), words, now + ' against ' + usual);
  assert.equal(panel.usualWords(5, undefined), '');
  for (const line of panel.usualLines({ open: 80 }, { at: '2026-12-31T15:00:00Z', open: often(20) }, '2026-12-31T15:20:00Z').filter(l => /above|below/.test(l))) assert.match(line, /days of data, from .+ Worked out /);
  const lines = panel.usualLines({ produced: 12, open: 80, working: 49, merged: 24 }, { at: '2026-12-31T15:00:00Z', produced: { value: null, from: '2027-01-07T10:00:00Z' }, open: often(80), working: often(70), merged: often(20, { record: 'the hive\'s record of merges' }) }, '2026-12-31T15:20:00Z');
  assert.equal(lines.length, 4);
  assert.match(lines[1], /^Working, 30% below usual\. Usual: 70, the average for .+ to .+ over the last 30 days, 28 days of data, from the hive's flow record\. Worked out .+\.$/);
  assert.match(lines[3], /^Not enough history yet to say what is usual for Producing\. It is known from /);
  assert.deepEqual(panel.usualLines({}, undefined), []);
});

test('the faint line of the usual shares the hours and the scale of the figure\u2019s line', () => {
  const day = Array(24).fill(10);
  const line = panel.usualLine('merged', day, false, Array(24).fill(20));
  assert.equal(line.max, 20);
  assert.match(line.svg, /^<polyline class="flow-usual-line"/);
  for (const [name, series, usual] of [['merged', [1, 2], day], ['working', day, day], ['merged', day, undefined], ['merged', day, day.map((v, i) => i ? v : null)]])
    assert.equal(panel.usualLine(name, series, false, usual).svg, '', 'not over a line that covers other hours');
});

const stagesAnswer = over => ({ generated_at: '2026-12-31T15:20:00Z', stages: Object.assign({
  line: 'CI takes the longest: about 40 minutes each, 32 items there now, usual is 19 minutes.', source: '40 minutes in CI, median of 36 stays in the last 24 hours, from the hive\'s flow record.',
  stages: [
    { label: 'Ready for a worker', count: 2 },
    { label: 'CI', count: 32, slow: true, time: { minutes: 40, samples: 36, window_hours: 24, record: 'the hive\'s flow record' }, usual: { minutes: 19, samples: 900, window_hours: 720, record: 'the hive\'s flow record' },
      oldest: { item: 'change 12 of acme/console', since: '2026-12-31T13:20:00Z', opened: '2026-12-29T13:20:00Z' }, half_since: '2026-12-31T14:50:00Z' },
    { label: 'Review', count: 1, old: true, time: { minutes: 0.4, samples: 1, record: 'Buzzsaw' }, usual: { minutes: 15, samples: 9, window_hours: 720, record: 'the hive\'s flow record' },
      oldest: { item: 'change 3 of acme/docs', since: '2026-12-31T12:20:00Z', at_least: true }, half_since: '2026-12-31T12:20:00Z' },
  ] }, over) });

test('Working opens into the hive\u2019s stages: count, time, usual and oldest (#28911)', () => {
  const v = panel.stagesView(stagesAnswer());
  assert.equal(v.lead, 'CI takes the longest: about 40 minutes each, 32 items there now, usual is 19 minutes.');
  assert.deepEqual(v.lines.map(l => [l.label, l.count, l.words, l.mark]), [
    ['Ready for a worker', 2, 'time not known yet', ''],
    ['CI', 32, 'about 40 minutes each \u00b7 usual is 19 minutes \u00b7 oldest 2 hours', '\u25CE slowest'],
    ['Review', 1, 'under 1 minute each \u00b7 usual is 15 minutes \u00b7 oldest at least 3 hours', '\u25A0 one is old'],
  ]);
  assert.match(v.lines[1].source, /Now: 32.*activity monitor\. Time there: 40 minutes, the median of 36 stays in the last 24 hours, from the hive's flow record\. Usual: 19 minutes, the median of 900 stays over 30 days, from .*Oldest there: change 12 of acme\/console, opened 2 days ago\..*Median time here now: 30 minutes for 32 items\. Not enough history yet/);
  assert.match(v.lines[2].source, /the median of 1 stay, from Buzzsaw\./);
  const wait = stagesAnswer();
  wait.stages.stages[1].runner_wait = { repo: 'acme/console', minutes: 12, jobs: 840, window_hours: 168, record: 'Buzzsaw' };
  assert.match(panel.stagesView(wait).lines[1].source, /A job in acme\/console waits 12 minutes for a runner, the median of 840 jobs over 7 days, from Buzzsaw\./);
  assert.match(v.source, /flow record\. Time on hold, blocked or waiting for a person does not count\. Read /);
});

// Where Buzzsaw reports the split of a change's time in checks, the stop shows
// waiting for a runner and running in place of a job's wait, and says the two
// need not sum to the whole (#28911).
test('the CI stop shows the split of a change\u2019s time in checks where Buzzsaw reports it (#28911)', () => {
  const split = stagesAnswer();
  split.stages.stages[1].runner_wait = { repo: 'acme/console', minutes: 12, jobs: 840, window_hours: 168, record: 'Buzzsaw' };
  split.stages.stages[1].ci_split = { repo: 'acme/console', wall_minutes: 34, waiting_minutes: 25, running_minutes: 9, changes: 212, window_hours: 168, record: 'Buzzsaw' };
  const ci = panel.stagesView(split).lines[1];
  assert.match(ci.words, /about 40 minutes each \u00b7 usual is 19 minutes \u00b7 oldest 2 hours \u00b7 25 minutes waiting for a runner, 9 minutes running/);
  assert.match(ci.source, /In acme\/console a change spends 34 minutes in checks: 25 minutes waiting for a runner and 9 minutes running, the medians of 212 changes over 7 days, from Buzzsaw\. The two need not sum to the whole\./);
  assert.doesNotMatch(ci.source, /A job in /);
});

test('Open and Working share the age of work, with its own usual and source (#28911)', () => {
  const at = '2026-12-31T15:20:00Z', worked = '2026-12-31T15:00:00Z';
  const age = { item: 'change 7', count: 62, opened: '2026-12-25T15:20:00Z', half_opened: '2026-12-31T03:20:00Z',
    usual: often(600, { hours: 82 }) };
  const stages = { age, excluded: 80 };
  const words = panel.ageWords(stages, at, worked);
  assert.match(words, /Age of the 62 in work, without 80 outside Working.*on hold, blocked, stuck or waiting/);
  assert.match(words, /oldest, change 7, is open 6 days.*activity monitor/);
  assert.match(words, /Median age since opening: 12 hours for 62 items, ▲ 20% above usual\. Usual: 600 min, average of 82 hourly medians for .+ to .+ over the last 30 days, 28 days of data, from the hive's flow record\. Worked out .+\. Read /);
  age.usual = { value: null, from: '2027-01-07T10:00:00Z' };
  const early = panel.ageWords(stages, at, worked);
  assert.match(early, /Not enough history yet for this median\. It is known from /);
  assert.doesNotMatch(early, /above usual|below usual|about usual/);
  assert.equal(panel.ageWords({}, at, worked), '');
});

test('a stop compares time here and age since opening separately from completed stays (#28911)', () => {
  const answer = stagesAnswer();
  answer.usual = { at: '2026-12-31T15:00:00Z' };
  const ci = answer.stages.stages[1];
  ci.standing_count = 30;
  ci.usual_standing = often(60, { hours: 60 });
  ci.age = { item: 'issue 9', count: 31, opened: '2026-12-27T15:20:00Z', half_opened: '2026-12-31T14:20:00Z', usual: often(60, { hours: 61 }) };
  const source = panel.stagesView(answer).lines[1].source;
  assert.match(source, /Time there: 40 minutes, the median of 36 stays/);
  assert.match(source, /Median time here now: 30 minutes for 30 items, ▼ 50% below usual.*60 hourly medians.*Worked out /);
  assert.match(source, /Oldest since opening: issue 9, open 4 days/);
  assert.match(source, /Median age since opening: 1 hour for 31 items, ▬ about usual.*61 hourly medians.*Worked out /);
  ci.usual_standing = often(3, { hours: 60 });
  assert.match(panel.stagesView(answer).lines[1].source, /▲ 27 minutes more than usual/);
});

test('the stages say what is missing, and every comparison has its source (#28911)', () => {
  assert.match(panel.stagesView(undefined).lead, /^Reading/);
  assert.match(panel.stagesView(null).lead, /could not be read/);
  const early = panel.stagesView(stagesAnswer({ line: '', source: '', usual_from: '2027-01-07T00:00:00Z' }));
  assert.equal(early.lead, 'No stage holds enough items to be called slow.');
  assert.match(early.source, /What is usual is known from /);
  for (const l of panel.stagesView(stagesAnswer()).lines) if (/usual|oldest|slow|old/.test(l.words + l.mark)) assert.match(l.source, /from /i);
  assert.match(panel.markup(), /data-flow-stages hidden><\/div>/);
});

// The list Producing opens (#28989): where producers work now, per
// repository, from GET /api/producers/repo-weights (#28991's contract). The
// panel shows what the endpoint says and works out no share, reason or rank
// of its own.
const weightsAnswer = (repos, over) => Object.assign({
  state: 'on', message: 'Producers favour the repositories with room.', as_of: '2026-12-30T15:10:00Z',
  opened_window_minutes: 60, issues_opened: 20,
  repos: repos || [
    { repo: 'hivecommons/docs', state: 'measured', weight: 0.9, share: 0.45, held_back: false,
      reason: 'Has room: 3 items in flight.', issues_opened: 9, issues_opened_share: 0.45, open_issues: 12,
      inputs: [
        { key: 'in_flight', value: 3, unit: 'items', measure: 'open issues and changes the hive may work on', record: 'the hive\u2019s board', as_of: '2026-12-30T15:10:00Z' },
        { key: 'merges_per_hour', value: 6, unit: 'per hour', measure: 'changes merged', window_minutes: 1440, samples: 144, record: 'the hive\u2019s merge record', as_of: '2026-12-30T15:10:00Z' },
      ] },
    { repo: 'hivecommons/crux', state: 'measured', weight: 0.7, share: 0.35, held_back: false, reason: 'Has room: 2 items in flight.', open_issues: 8, inputs: [] },
    { repo: 'hivecommons/hive', state: 'measured', weight: 0.05, share: 0.003, held_back: true,
      reason: 'Held back: 170 items in flight, about 14 hours of work at 12 merged an hour; checks take 34 minutes.',
      open_issues: 109,
      inputs: [
        { key: 'checks_minutes', value: 34, unit: 'minutes', measure: 'median time a merged change spent in checks', window_minutes: 1440, samples: 57, record: 'Buzzsaw', as_of: '2026-12-30T15:05:00Z' },
        { key: 'changes_opened_at', at: '2026-12-30T09:00:00Z', measure: 'median time the open changes were opened', samples: 61, record: 'the hive\u2019s board', as_of: '2026-12-30T15:10:00Z' },
      ] },
  ],
}, over);

test('Producing and Working open, each into a list that is closed until then', () => {
  const whole = panel.markup();
  assert.deepEqual([...whole.matchAll(/data-flow-open="([^"]+)"/g)].map(m => m[1]), ['producing', 'working']);
  assert.match(whole, /<div title="[^"]*" data-flow-open="producing" role="button" tabindex="0" aria-expanded="false">/);
  // Read-only, and empty until it is opened: no switch, box or button in it.
  const list = whole.slice(whole.indexOf('data-flow-repos'), whole.indexOf('<p class="flow-say"'));
  assert.equal(list, 'data-flow-repos hidden></div>');
});

test('Producing opens into where producers work now, per repository', () => {
  const v = panel.reposView(weightsAnswer());
  assert.equal(v.heading, 'Where producers work now');
  assert.equal(v.canOpen, true);
  assert.deepEqual(v.lines.map(l => l.repo), ['hivecommons/docs', 'hivecommons/crux', 'hivecommons/hive'], 'the endpoint\u2019s own order');
  assert.deepEqual(v.lines.map(l => l.share), ['45%', '35%', 'under 1%'], 'a small share does not read as paused');
  assert.equal(panel.reposView(weightsAnswer([{ repo: 'a', share: 0, inputs: [] }, { repo: 'b', share: 1, inputs: [] }])).lines[0].share, '0%', 'a share of 0 is listed too');
  assert.equal(v.lines[2].reason, 'Held back: 170 items in flight, about 14 hours of work at 12 merged an hour; checks take 34 minutes.');
  assert.match(v.lead, /^Producers favour the repositories with room\. Worked out at /);
  assert.equal(v.more, 0);
});

test('the order is the endpoint\u2019s; the panel ranks nothing', () => {
  const given = ['b', 'a', 'c'].map((name, i) => ({ repo: name, share: [0.2, 0.5, 0.3][i], reason: 'r ' + name, inputs: [] }));
  assert.deepEqual(panel.reposView(weightsAnswer(given)).lines.map(l => l.repo), ['b', 'a', 'c']);
});

test('with one repository there is nothing to compare, so Producing does not open', () => {
  assert.equal(panel.reposView(weightsAnswer([{ repo: 'only', share: 1, reason: 'Has room.', inputs: [] }])).canOpen, false);
  assert.equal(panel.reposView(weightsAnswer([])).canOpen, false);
  // Nothing asked yet, or no answer given: it opens and says so.
  assert.equal(panel.reposView(undefined).canOpen, true);
  assert.equal(panel.reposView(null).canOpen, true);
});

test('more than five: the first five, then "and N more"', () => {
  const seven = Array.from({ length: 7 }, (_, i) => ({ repo: 'r' + i, share: 0.1, reason: 'x', inputs: [] }));
  const v = panel.reposView(weightsAnswer(seven));
  assert.equal(v.lines.length, 7);
  assert.equal(v.more, 2);
});

test('weighting off is said, and the shares are only what the weights would do', () => {
  const v = panel.reposView(weightsAnswer(null, { state: 'off', message: 'Weighting is off. Producers visit every repository in turn.' }));
  assert.match(v.lead, /^Weighting is off\. Producers visit every repository in turn\. The shares are what the weights would do\. Worked out at .+\.$/);
  assert.equal(v.lines[0].share, '45%');
});

test('the list follows the card\u2019s Repo choice, and the share stays that of the whole hive', () => {
  const v = panel.reposView(weightsAnswer(), 'HiveCommons/docs');
  assert.deepEqual(v.lines.map(l => [l.repo, l.share]), [['hivecommons/docs', '45%']]);
  assert.match(v.lead, /The share is of the whole hive\.$/);
  assert.equal(v.canOpen, true, 'the hive has others to compare with');
  const learning = panel.reposView(weightsAnswer([{ repo: 'a', reason: 'Nothing to weigh by yet.', inputs: [] }], { state: 'learning' }), 'a');
  assert.doesNotMatch(learning.lead, /share/, 'without a share nothing is said about one');
  const gone = panel.reposView(weightsAnswer(), 'hivecommons/other');
  assert.deepEqual([gone.lines, gone.lead.endsWith('There is no line for other.')], [[], true]);
});

test('not learned yet: no share is shown, and it says so', () => {
  const v = panel.reposView(weightsAnswer([
    { repo: 'a', state: 'not_measured', reason: 'Nothing to weigh by yet.', inputs: [] },
    { repo: 'b', state: 'not_measured', reason: 'Nothing to weigh by yet.', inputs: [] },
  ], { state: 'learning', message: 'Nothing was merged in the time looked at, so there is nothing to weigh by yet. Producers visit every repository in turn.', as_of: '' }));
  assert.deepEqual(v.lines.map(l => l.share), ['', ''], 'no share, never an equal one made up');
  assert.ok(v.lines.every(l => !l.share.includes('%')));
  assert.match(v.lead, /Nothing was merged/);
});

test('no answer says so, and nothing is listed', () => {
  assert.equal(panel.reposView(null).lead, 'The hive has not said where producers work yet.');
  assert.deepEqual(panel.reposView(null).lines, []);
  assert.equal(panel.reposView(undefined).lead, 'Reading where producers work\u2026');
});

test('every figure says where it is from: measure, window, samples, record, when', () => {
  const hive = panel.reposView(weightsAnswer()).lines[2].source;
  assert.match(hive, /median time a merged change spent in checks: 34 minutes over the last 24 hours, 57 samples\. From Buzzsaw, worked out at /);
  assert.match(hive, /median time the open changes were opened: at .+, 61 samples\. From the hive.s board/);
  // A figure the endpoint gives no source for says so; none is made up.
  assert.equal(panel.figureWords({ key: 'checks_minutes', value: 40, unit: 'minutes', measure: 'median time a merged change spent in checks' }),
    'median time a merged change spent in checks: source not given');
});

test('a line with a reason never lacks source text', () => {
  const answers = [weightsAnswer(), weightsAnswer([
    { repo: 'x', reason: 'Nothing to weigh by yet.', inputs: [] },
    { repo: 'y', reason: 'Nothing to weigh by yet.', inputs: [] },
  ])];
  answers.forEach(a => panel.reposView(a).lines.forEach(l => assert.ok(l.source.length, l.repo)));
  // A reason with no inputs at all says so, not nothing.
  assert.equal(panel.reposView(weightsAnswer()).lines[1].source, 'source not given');
});

test('the aim and what was opened are not told apart when they read the same', () => {
  const [line] = panel.reposView(weightsAnswer([{ repo: 'a', share: 0.003, issues_opened_share: 0.006, inputs: [] }, { repo: 'b', share: 0.997, inputs: [] }])).lines;
  assert.equal(line.share, 'under 1%');
});

test('when what was really opened differs from the aim, the line says both', () => {
  const v = panel.reposView(weightsAnswer([
    { repo: 'hivecommons/docs', share: 0.45, reason: 'Has room: 3 items in flight.', issues_opened_share: 0.45, inputs: [] },
    { repo: 'hivecommons/hive', share: 0.003, reason: 'Held back.', issues_opened_share: 0.3, inputs: [] },
  ]));
  assert.equal(v.lines[0].share, '45%', 'the aim alone when they agree');
  assert.equal(v.lines[1].share, 'aims for under 1%, 30% of the last hour\u2019s issues');
  // With weighting off nothing aims, so the share stands alone.
  const off = panel.reposView(weightsAnswer([
    { repo: 'hivecommons/hive', share: 0.003, reason: 'Held back.', issues_opened_share: 0.3, inputs: [] },
  ], { state: 'off', message: 'Weighting is off. Producers visit every repository in turn.' }));
  assert.equal(off.lines[0].share, 'under 1%');
});

// The card narrowed (hivecommons/hive#28911).
const narrowed = over => ({ generated_at: '2026-12-31T15:20:00Z', view: Object.assign({
  say: { about: 'filtered', line: 'CI holds the most: 4 of 6 items in work.', source: 'Rows the hive can move now, from the activity monitor: CI 4, Review 2.' },
  open: 9, working: 6, produced: 2, merged: 0, began: '2026-12-30T03:00:00Z',
  series: { produced: [null, 1, 2], open: [null, 8, 9], working: [null, 5, 6], merged: [null, 0, 0] },
  queue: { change: 1, arriving: [null, 2, 1], leaving: [null, 1, 0], stages: [], hours: [] } }, over) });

test('a filter is said in plain words', () => {
  assert.equal(panel.filterWords({}), '');
  assert.equal(panel.filterWords({ repo: 'acme/buzzsaw', for: 'end-user' }), 'buzzsaw, end users');
  assert.equal(panel.filterWords({ workflow: 'default@1', author: 'hive' }), 'default@1, written by the hive');
});

test('a narrowed card has the hive\u2019s numbers for the filter and no target or advice', () => {
  const v = panel.filtered(answer(), narrowed(), { repo: 'acme/buzzsaw' });
  assert.deepEqual([v.produced, v.open, v.working, v.merged], ['2 per hour', '9 items', '6 in work', '0 per hour']);
  assert.equal(v.mergedOutside, false, 'the target is for the whole hive');
  assert.equal(v.say, 'CI holds the most: 4 of 6 items in work.');
  assert.match(v.source, /activity monitor: CI 4, Review 2\. Read /);
  assert.match(v.mergedSource, /^0 merged in the last hour for buzzsaw, from the hive.s record of merges\. Read /);
  assert.deepEqual(v.lines.open, [8, 9], 'an hour that is not known is no point, and no 0');
  assert.doesNotMatch(v.details.join(), /limit|target|producers|Not enough/);
  assert.deepEqual(v.targets, panel.view(answer()).targets, 'the form keeps the hive\u2019s targets');
});

test('what is not known for a filter is said, and never filled with the whole hive\u2019s number', () => {
  const whole = answer({ your_turn: [] });
  const v = panel.filtered(whole, narrowed({ produced: null, merged: null, queue: { change: null } }), { author: 'hive' });
  assert.deepEqual([v.produced, v.merged, v.net], ['\u2013 per hour', '\u2013 per hour', '']);
  assert.match(v.details.join('\n'), /Not enough history yet for written by the hive\. The record that tells these apart began /);
  assert.deepEqual(v.turn, [], 'Your turn is not narrowed');
  for (const [failed, say] of [[false, /^Reading the numbers for buzzsaw/], [true, /could not be read/]]) {
    const none = panel.filtered(whole, null, { repo: 'acme/buzzsaw' }, failed);
    assert.deepEqual([none.produced, none.open, none.working, none.merged, none.queue, none.details], ['\u2013 per hour', '\u2013 items', '\u2013 in work', '\u2013 per hour', null, []]);
    assert.match(none.say, say);
  }
});

test('a narrowed card\u2019s track follows its filter (#28911)', () => {
  const dots = view => panel.trackSteps(answer(), trackAnswer({}, view), true).map(t => t.dots);
  assert.deepEqual(dots(narrowed().view), [1, 3, 0], 'its own rates, never the hive\u2019s');
  assert.deepEqual(dots(narrowed({ produced: null, merged: null }).view), [0, 3, 0], 'not known for the filter: no dots');
  assert.deepEqual(panel.trackSteps(answer(), null, true).map(t => t.dots), [0, 0, 0], 'still being read: no dots either');
});

// The adjudicator's half of Details (hivecommons/hive#28825): the track
// record of GET /api/adjudicator/track-record, the endpoint #28817 added.
const adjAnswer = extra => Object.assign({
  ok: true, shadow_mode: true,
  total: { made: 25, accepted: 18, overridden: 6, refused: 1, refused_facts: { check_failed: 1 }, median_wait_minutes: 26 },
  kinds: [
    { type: 'change', ask: 'Allow CI to run on this pull request?', made: 22, accepted: 15, overridden: 5, refused: 2, refused_facts: { check_failed: 1, author_not_trusted: 1 }, median_wait_minutes: 21.5 },
    { type: 'issue', ask: 'This issue waits for triage to be accepted before any work starts.', made: 3, accepted: 0, overridden: 0, refused: 0, median_wait_minutes: 90 },
  ],
  days: [
    { day: '2026-12-30', made: 5, accepted: 3, overridden: 1, refused: 1, refused_facts: { author_not_trusted: 1 }, median_wait_minutes: 12 },
    { day: '2026-12-29', made: 20, accepted: 15, overridden: 5, refused: 1, refused_facts: { check_failed: 1 }, median_wait_minutes: 4320 },
  ],
  lane: { waiting: 3, oldest_wait_s: 720, target_wait_s: 300 },
}, extra);

test('the adjudicator half answers the owner\u2019s two questions in plain words', () => {
  const v = panel.adjView(adjAnswer());
  assert.equal(v.say, 'People accepted 18 of 24 decided recommendations: 75%.');
  assert.equal(v.shadow, 'Shadow mode is on: the adjudicator recommends, nothing acts on it, and a person decides.');
  assert.equal(panel.adjView(adjAnswer({ shadow_mode: false })).shadow,
    'Shadow mode is off: a recommendation reads as the adjudicator\u2019s own. A person still decides.');
  assert.equal(v.lane, '3 items wait for a recommendation now; the oldest has waited 12 minutes. The target is 5 minutes.');
  assert.equal(panel.adjView(adjAnswer({ lane: { waiting: 0, oldest_wait_s: 0, target_wait_s: 300 } })).lane,
    'No item waits for a recommendation now.');
  assert.equal(panel.adjView(adjAnswer({ lane: { waiting: 1, oldest_wait_s: 30, target_wait_s: 300 } })).lane,
    '1 item waits for a recommendation now; the oldest has waited less than a minute. The target is 5 minutes.');
  assert.equal(panel.adjView(adjAnswer({ lane: { waiting: 2, oldest_wait_s: 7200 } })).lane,
    '2 items wait for a recommendation now; the oldest has waited 2 hours.', 'no target said when the answer has none');
  assert.equal(panel.adjView(adjAnswer({ lane: { waiting: 2, oldest_wait_s: 900000 } })).lane,
    '2 items wait for a recommendation now; the oldest has waited 10 days.');
});

test('shapes the answer may not carry whole: a kind without its ask, a refusal without its why', () => {
  const v = panel.adjView(adjAnswer({
    kinds: [{ type: 'change', made: 7, accepted: 3, overridden: 2, refused: 1, median_wait_minutes: 61 },
      { type: 'issue', ask: 'x?', made: 2, accepted: 1, overridden: 1, refused: 3, refused_facts: { red_team_item: 2, newly_added_fact: 1 }, median_wait_minutes: 0 }]
  }));
  assert.deepEqual(v.kinds.map(r => r.label), ['change', 'issue \u2014 x?']);
  assert.deepEqual(v.kinds[0].cells, ['7', '3', '2', 'not enough yet', '1', '1 h']);
  assert.deepEqual(v.kinds[1].cells, ['2', '1', '1', 'not enough yet', '3 (newly_added_fact 1, a red-team item 2)', '\u2013']);
});

test('per day and per kind: made, accepted, overridden, refused and why, and the minutes', () => {
  const v = panel.adjView(adjAnswer());
  assert.deepEqual(v.kinds.map(r => r.label),
    ['change \u2014 Allow CI to run on this pull request?', 'issue \u2014 This issue waits for triage to be accepted before any work starts.']);
  assert.deepEqual(v.kinds[0].cells, ['22', '15', '5', '75%', '2 (the author is not trusted 1, a check failed 1)', '21 m']);
  assert.deepEqual(v.kinds[1].cells, ['3', '0', '0', 'not enough yet', '0', '1 h']);
  assert.deepEqual(v.days.map(r => r.label), ['2026-12-30', '2026-12-29'], 'newest first, the order the endpoint sends');
  assert.deepEqual(v.days[0].cells, ['5', '3', '1', 'not enough yet', '1 (the author is not trusted 1)', '12 m']);
  assert.deepEqual(v.days[1].cells, ['20', '15', '5', '75%', '1 (a check failed 1)', '3 d']);
});

// The facts check.go's Check() emits beside the plain checks — the two the
// required-check refusals name — must read as words, not as their tokens.
test('the required-check refusals render in plain words, not as their tokens', () => {
  const v = panel.adjView(adjAnswer({
    kinds: [{ type: 'change', ask: 'Allow CI to run on this pull request?', made: 7, accepted: 3, overridden: 2, refused: 2,
      refused_facts: { required_checks_unread: 1, required_check_not_reported: 1 }, median_wait_minutes: 61 }]
  }));
  assert.deepEqual(v.kinds[0].cells, ['7', '3', '2', 'not enough yet',
    '2 (a check the target branch requires had not reported 1, the checks the target branch requires could not be read 1)', '1 h']);
});

test('a kind with fewer than 20 decided cases says "not enough yet", never a percentage', () => {
  const v = panel.adjView(adjAnswer());
  assert.equal(v.kinds[1].cells[3], 'not enough yet');
  // The headline holds itself to the same rule, and no recommendations is
  // said as that, not as 0%.
  assert.equal(panel.adjView(adjAnswer({ total: { made: 9, accepted: 4, overridden: 3 } })).say,
    'Not enough decided recommendations yet: 7 of the 20 that say how often people agree.');
  assert.equal(panel.adjView(adjAnswer({ total: { made: 0 } })).say, 'The adjudicator has no recommendations in the last 14 days yet.');
});

test('no answer yet, and one that could not be read', () => {
  assert.equal(panel.adjView(null).say, 'Reading how the adjudicator does\u2026');
  const v = panel.adjView({ unreadable: true });
  assert.equal(v.say, 'The adjudicator\u2019s track record could not be read; the hive\u2019s log says why.');
  assert.deepEqual([v.kinds, v.days, v.changes], [[], [], []]);
});

// The change log and the freeze switch ride on the same answer, in its tuning
// object (#28821): the mode, and every tuned kind's newest step.
test('every change self-tuning made and the freeze switch, when the answer carries them', () => {
  const ask = 'Allow CI to run on this pull request?';
  const at = new Date('2026-12-30T14:00:00Z').toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  const v = panel.adjView(adjAnswer({
    tuning: { mode: 'observe', kinds: [
      { kind: { type: 'change', ask: ask }, stance: 'cautious', step: { kind: { type: 'change', ask: ask }, from: '', to: 'cautious',
        evidence: { cases: 20, accepted: 9, overridden: 11, reversed: 0, low_end: 0.55 }, at: '2026-12-30T14:00:00Z' } },
      // A kind with no step has no change to list.
      { kind: { type: 'issue', ask: 'This issue waits for triage.' }, stance: '' }
    ] }
  }));
  assert.equal(v.tuning, 'Self-tuning is in observe: it logs what it would change and changes nothing.');
  assert.equal(v.changes.length, 1);
  assert.equal(v.changes[0].words,
    'change \u2014 ' + ask + ': from guessing to needs the owner, because people agreed in 9 of 20 decided cases (agreement at least 55%). ' + at + '.');
  // A step without evidence or a time is said as that.
  assert.equal(panel.adjView(adjAnswer({ tuning: { mode: 'on', kinds: [
    { kind: { type: 'issue' }, stance: 'confident', step: { kind: { type: 'issue' }, to: 'confident' } }] } })).changes[0].words,
    'issue: from guessing to hedging less.');
  // Evidence without the agreement range is said without it.
  assert.equal(panel.adjView(adjAnswer({ tuning: { kinds: [
    { kind: { type: 'issue' }, stance: 'confident', step: { kind: { type: 'issue' }, to: 'confident',
      evidence: { cases: 21, accepted: 21 } } }] } })).changes[0].words,
    'issue: from guessing to hedging less, because people agreed in 21 of 21 decided cases.');
  // A step on the fallback pool says so, and one put back says when.
  const putBack = new Date('2026-12-31T09:00:00Z').toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  assert.equal(panel.adjView(adjAnswer({ tuning: { kinds: [
    { kind: { type: 'change', ask: ask }, stance: '', step: { kind: { type: 'change', ask: ask }, from: 'cautious', to: '',
      evidence: { cases: 25, accepted: 24, low_end: 0.9, fell_back: true }, at: '2026-12-30T14:00:00Z', reverted_at: '2026-12-31T09:00:00Z' } }] } })).changes[0].words,
    'change \u2014 ' + ask + ': from needs the owner to guessing, because people agreed in 24 of 25 decided cases (agreement at least 90%), counted on the pool of its type and ask. ' + at + '. Put back ' + putBack + '.');
  assert.equal(panel.adjView(adjAnswer({ tuning: { mode: 'off' } })).tuning, 'Self-tuning is frozen: nothing changes by itself.');
  assert.equal(panel.adjView(adjAnswer({ tuning: { mode: 'on' } })).tuning, 'Self-tuning is on: it moves one step at a time, and every change is listed below.');
  // Nothing the answer does not carry shows anything.
  const today = panel.adjView(adjAnswer());
  assert.equal(today.tuning, '');
  assert.deepEqual(today.changes, []);
});

test('the adjudicator half draws two tables with the same columns, every word escaped', () => {
  const html = panel.adjHtml(panel.adjView(adjAnswer()));
  assert.match(html, /By kind of item, last 14 days/);
  assert.match(html, /By day/);
  assert.equal((html.match(/<table class="flow-adj-table">/g) || []).length, 2);
  assert.equal((html.match(/<th scope="col">/g) || []).length, 14, 'seven columns, two tables');
  assert.match(html, /Refused by the fact check/);
  const poisoned = panel.adjHtml(panel.adjView(adjAnswer({ tuning: { mode: 'on', kinds: [
    { kind: { type: 'change' }, stance: 'confident', step: { kind: { type: 'change', ask: '<script>x</script>' }, to: 'confident', at: 'no' } }] } })));
  assert.ok(poisoned.includes('&lt;script&gt;'));
  assert.doesNotMatch(poisoned, /<script>/);
});

test('the adjudicator half sits in Details and offers no control', () => {
  const markup = panel.markup(), at = markup.indexOf('data-flow-adj-body');
  assert.ok(at > markup.indexOf('<details'), 'inside Details');
  // It never turns shadow mode off and never selects items: that stays a
  // person's click (#28825).
  assert.doesNotMatch(markup.slice(at), /<(form|input|select|textarea|button|fieldset)\b/i);
});

test('the adjudicator half is asked for on its own, at most once a minute', async () => {
  const realFetch = globalThis.fetch;
  const asks = [];
  const bodyOf = () => { let html = '', sets = 0; return { get innerHTML() { return html; }, set innerHTML(v) { html = v; sets++; }, get sets() { return sets; } }; };
  const cardOf = () => { const body = bodyOf(); return { _flow: {}, body, querySelector: sel => (sel === '[data-flow-adj-body]' ? body : null) }; };
  globalThis.fetch = url => { asks.push(String(url)); return Promise.resolve({ ok: true, json: () => Promise.resolve(adjAnswer()) }); };
  try {
    const card = cardOf();
    await panel.adjRefresh(card);
    await panel.adjRefresh(card); // inside the minute: no second ask
    assert.deepEqual(asks, ['/api/adjudicator/track-record?days=14']);
    assert.equal(card._flow.adj && card._flow.adj.ok, true);
    assert.equal(card.body.sets, 1);
    assert.match(card.body.innerHTML, /People accepted 18 of 24 decided recommendations/);
    panel.adjDraw(card); // nothing changed: not drawn again, the page cannot move
    assert.equal(card.body.sets, 1);

    const unreadable = cardOf();
    globalThis.fetch = () => Promise.resolve({ ok: false, json: () => Promise.resolve({}) });
    await panel.adjRefresh(unreadable);
    assert.match(unreadable.body.innerHTML, /could not be read; the hive\u2019s log says why/);

    const quiet = cardOf();
    globalThis.fetch = () => Promise.reject(new Error('gone'));
    await panel.adjRefresh(quiet);
    assert.equal(quiet._flow.adj, undefined, 'a request that never arrived changes nothing');
    assert.equal(quiet._flow.adjBusy, false, 'and does not hold the next refresh back');

    // Guards: nothing is asked of a card that was not built, and a card
    // without the adjudicator's place draws nothing.
    await panel.adjRefresh({});
    panel.adjDraw({});
    assert.equal(asks.length, 1, 'no further ask');
  } finally {
    globalThis.fetch = realFetch;
  }
});

// The base branch's own failure (#28743): the sentence names the likely
// cause when the hive knows it, the button beside it starts a fix while
// none is under way, and Details says which checks, since when and what is
// being done about them.
test('a red base branch: the sentence, the button and what Details says', () => {
  // The sentence itself is the server's (SayFlow, tested in Go); the panel
  // draws the line it is given.
  const base = (extra, line) => answer({
    say: { about: 'base', line: line || 'The base branch is failing its checks, so nothing can merge until that is fixed.', source: 'A change in the primary repository fails only checks that fail on its base branch too, from the check results the hive read last.' },
    base_red: Object.assign({ repo: 'acme/console', checks: ['build', 'lint'] }, extra),
  });
  // Green base: no sentence about it, no button, nothing in Details.
  assert.equal(panel.startFixShows((answer().flow || {}).control), false);
  assert.ok(!panel.view(answer()).details.some(l => l.includes('base branch')));

  // Red, nothing else known: the button shows, Details names the checks.
  const plain = panel.view(base());
  assert.equal(plain.startFix, true);
  assert.equal(plain.say, 'The base branch is failing its checks, so nothing can merge until that is fixed.');
  assert.match(plain.details.join('\n'), /Failing on the base branch: build, lint\./);

  // Red with a likely cause: the sentence names it, Details says since when.
  const caused = panel.view(base({ since: '2026-12-30T06:16:00Z', suspect: '#123', suspect_url: 'https://github.test/acme/console/pull/123' },
    'The base branch is failing its checks, so nothing can merge until that is fixed. Probably #123.'));
  assert.equal(caused.say, 'The base branch is failing its checks, so nothing can merge until that is fixed. Probably #123.');
  assert.match(caused.details.join('\n'), /Red since /);
  assert.match(caused.details.join('\n'), /Likely cause: #123\./);

  // A fix already under way hides the button, whichever half is filed.
  for (const fix of [{ issue: 77 }, { pr: 124 }, { issue: 77, pr: 124 }]) {
    const v = panel.view(base({ fix }));
    assert.equal(v.startFix, false, 'button hides for ' + JSON.stringify(fix));
    assert.match(v.details.join('\n'), /Fix under way: /);
  }
  assert.match(panel.view(base({ fix: { issue: 77, pr: 124 } })).details.join('\n'), /Fix under way: tracking issue #77 and change #124\./);

  // A narrowed card says its own sentence, so the button is the whole card's.
  const narrowed = panel.filtered(answer(), { view: { series: {}, say: { line: 'Review is the limit.', source: 'x' } }, produced: 2, open: 9, working: 4, merged: 1, queue: { change: 0 } }, { repo: 'acme/console' });
  assert.equal(narrowed.startFix, false);

  // Three actions sit beside the sentence: the advice's Apply (plan step 2),
  // this change's Start a fix and the Request upgrade button the upgrade half
  // put there (#28888). Each is the owner's: the endpoints refuse anybody
  // else, and the sentence's subject picks the one that shows.
  const beside = panel.markup().split('data-flow="say"')[1] || '';
  assert.match(beside, /data-flow-start-fix[^>]*>Start a fix</);
  const actions = beside.split('<section')[0];
  assert.match(actions, /data-flow-upgrade[^>]*>Request upgrade</);
  assert.match(actions, /data-flow-apply[^>]*hidden></);
  assert.equal((actions.match(/<button/g) || []).length, 3, 'the apply, fix and upgrade buttons beside the sentence, nothing else');
});

// Auto, the third switch position (hivecommons/hive#28692, plan step 3): the
// switch itself, the note that stands where the advice's button was, the
// bounds in Details, and what the switch sends.
test('the switch is off, advise and auto, and Auto holds no button of its own', () => {
  const top = panel.markup().split('<details')[0];
  assert.deepEqual([...top.matchAll(/name="flow-mode" value="([a-z]+)"/g)].map(m => m[1]), ['off', 'advise', 'auto'], 'three positions');

  // The view carries the switch as the owner set it, why Auto may be held,
  // and the bounds as the form's minutes.
  const v = panel.view(answer());
  assert.equal(v.mode, 'advise');
  assert.equal(v.autoNote, '');
  const auto = panel.view(answer({ mode: 'auto', auto_bounds: { producers: ['quality'], cadence_min_s: 3600, cadence_max_s: 28800, wait_after_change_s: 3600 } }));
  assert.equal(auto.mode, 'auto');
  assert.equal(auto.autoHeld, '');
  assert.deepEqual(auto.bounds, { producers: 'quality', words: 'Auto may move quality.', cadence_min_s: 60, cadence_max_s: 480, wait_after_change_s: 60, reviewers: false });
  assert.ok(auto.details.some(l => l === 'Auto is on: the hive applies the advice itself, one step at a time, within the bounds below.'), 'Details says Auto is on');
  assert.ok(auto.details.some(l => l === 'Auto may move quality.'), 'Details names the producers');

  // Held to Advise: the switch keeps the owner's choice and Details says why.
  const held = panel.view(answer({ mode: 'auto', auto_held: 'Auto is held to Advise: the lowest level in force on the watched repositories is 4, and Auto needs 5.' }));
  assert.equal(held.mode, 'auto');
  assert.equal(held.autoHeld, 'Auto is held to Advise: the lowest level in force on the watched repositories is 4, and Auto needs 5.');
  assert.ok(held.details.some(l => l.includes('Auto is held to Advise')), 'Details carries the hold');

  // The note where the button was: what the flow controller last changed,
  // newest first, not one already undone, and nothing in Advise.
  const log = { changes: [
    { id: 'e2', at: '2026-12-31T10:00:00Z', who: 'flow controller', changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h' }] },
    { id: 'e1', at: '2026-12-31T09:00:00Z', who: 'local', changes: [{ agent: 'scanner', mode: 'busy', from: '2h', to: '3h' }] },
  ] };
  const done = panel.view(answer(Object.assign({ mode: 'auto' }, log)));
  assert.match(done.autoNote, /^flow controller changed quality in busy from 3h to 4h, [^.]+\. Undo it in Details\.$/);
  assert.equal(panel.view(answer(Object.assign({}, log))).autoNote, '', 'no note in Advise');
  const undone = panel.view(answer(Object.assign({ mode: 'auto' }, { changes: [{ id: 'e2', at: '2026-12-31T10:00:00Z', who: 'flow controller', undone: true, undone_by: 'local', changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h' }] }] })));
  assert.equal(undone.autoNote, '', 'nothing left to undo says nothing');
});

test('the bounds the form sends: minutes in, seconds out, and a refusal in words', () => {
  const got = panel.boundsOf({ producers: ' quality, scanner ', cadence_min_s: '30', cadence_max_s: '480', wait_after_change_s: '60' });
  assert.deepEqual(got, { bounds: { producers: ['quality', 'scanner'], cadence_min_s: 1800, cadence_max_s: 28800, wait_after_change_s: 3600, reviewers: false } });
  // Empty boxes are the defaults' business: 0 means not set.
  assert.deepEqual(panel.boundsOf({}), { bounds: { producers: [], cadence_min_s: 0, cadence_max_s: 0, wait_after_change_s: 0, reviewers: false } });
  assert.equal(panel.boundsOf({ cadence_min_s: 'x' }).error, 'At least every must be a number of minutes from 1 to 1440.');
  assert.equal(panel.boundsOf({ wait_after_change_s: '0' }).error, 'Wait after a change must be a number of minutes from 1 to 1440.');
});

test('the switch sends its position, and Auto hides the apply button and shows the bounds', async () => {
  const { panel: p, window, posts } = loadPanel(() => okJson({ ok: true, mode: 'auto' }));
  const card = fakeCard();
  window._hiveRole = 'owner';
  p.update(card, answer()); // wires the card
  const radio = card.querySelector('mode-auto');
  radio.value = 'auto';
  radio.listeners.change();
  await new Promise(setImmediate);
  const sent = posts.filter(x => x[0] === '/api/config/governor/flow-balance').map(x => JSON.parse(x[1].body));
  assert.deepEqual(sent, [{ mode: 'auto' }], 'the switch sends its position, not only on and off');

  // In Auto the advice's button gives way to the note of what was done, and
  // the bounds form shows; in Advise neither does.
  p.update(card, answer({ mode: 'auto', changes: [{ id: 'e2', at: '2026-12-31T10:00:00Z', who: 'flow controller', changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h' }] }] }));
  assert.equal(card.querySelector('[data-flow-apply]').hidden, true, 'no apply button in Auto');
  assert.equal(card.querySelector('form.flow-auto-form').hidden, false, 'the bounds show in Auto');
  assert.match(card.querySelector('[data-flow-fix]').textContent, /flow controller changed quality/);

  p.update(card, answer());
  assert.equal(card.querySelector('form.flow-auto-form').hidden, true, 'the bounds hide in Advise');
  assert.equal(card.querySelector('[data-flow-apply]').hidden, false, 'the owner applies in Advise');
  assert.equal(card.querySelector('[data-flow-fix]').textContent, '', 'no note in Advise');
});

// Reviewer capacity under Auto (hivecommons/hive#28692, plan step 3): its own
// box in the bounds, off by default, its words in Details, and a move of it
// in the change log and the note.
test('reviewer capacity: the bound is its own box, and a move of it reads as the most reviewers', () => {
  assert.equal(panel.boundsOf({ reviewers: true }).bounds.reviewers, true, 'the box sends the bound');
  const on = panel.boundsView({ reviewers: true });
  assert.equal(on.reviewers, true);
  assert.equal(on.words, 'Auto may move every producer the advice names. It may also add a reviewer above the most the reviewers may run while review is the limit, and take it back when nothing waits.');
  assert.equal(panel.boundsView({}).reviewers, false, 'off by default');
  assert.equal(panel.boundsView({}).words, 'Auto may move every producer the advice names.');

  const entry = { id: 'reviewers.1', at: '2026-12-31T10:00:00Z', who: 'flow controller', changes: [{ agent: 'reviewer', mode: 'reviewers', from: '4', to: '5' }] };
  assert.match(panel.changeView(entry).words, /^flow controller changed the most reviewers from 4 to 5, /);
  assert.match(panel.view(answer({ mode: 'auto', changes: [entry] })).autoNote, /^flow controller changed the most reviewers from 4 to 5, [^.]+\. Undo it in Details\.$/);

  // The box follows the hive in Auto.
  const { panel: p, window } = loadPanel(() => okJson({ ok: true }));
  const card = fakeCard();
  window._hiveRole = 'owner';
  p.update(card, answer({ mode: 'auto', auto_bounds: { reviewers: true } }));
  assert.equal(card.querySelector('form.flow-auto-form').elements.reviewers.checked, true, 'the box shows the bound in force');
});
