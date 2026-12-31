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
    say: { about: 'too-much', line: 'Too much in work: 138 items against a limit of 90. Suggest running producers less often.', source: '138 rows the hive can move now, from the activity monitor. The limit is 90.' },
    by_producers: 8, by_people: 4, by_unknown: 0,
    stages: { ready: 3, working: 9, ci: 12, review: 21, merging: 4, person: 6, stuck: 2 }, open_series: [80, 84],
    merged_recent: 9, recent_minutes: 20, merged_hour: 24, merged_average: 21.5,
    advice: { state: 'slower', line: 'Run the producers one step less often.', limit: { stage: 'review', count: 21, line: 'Review: 21 changes are in review.' },
      changes: [{ agent: 'quality', mode: 'busy', from: '3h', to: '4h', reason: 'x' }] },
  }, control) },
});

test('the top level is four numbers, one sentence and one switch, with no target set', () => {
  const v = panel.view(answer());
  assert.deepEqual([v.produced, v.working, v.open, v.merged], ['12 per hour', '49 in work', '84 items', '24 per hour']);
  assert.equal(v.mergedOutside, false);
  assert.equal(v.say, 'Too much in work: 138 items against a limit of 90. Suggest running producers less often.');
  assert.deepEqual(v.lines, { produced: [9, 12], working: [44, 47, 49], open: [80, 84, 84], merged: [20, 22, 24] });

  const top = panel.markup().split('<details')[0];
  const count = re => (top.match(re) || []).length;
  assert.equal(count(/data-flow="say"/g), 1, 'one sentence');
  assert.equal(count(/<p[ >]/g), 1, 'and no other text line');
  assert.equal(count(/class="flow-big"/g), 4, 'four numbers');
  assert.deepEqual([...top.matchAll(/class="flow-name">([^<]*)</g)].map(m => m[1]), ['Producing', 'Open', 'Working', 'Merging'], 'in the order work goes');
  assert.equal(count(/<fieldset/g), 1, 'one switch');
  const [state, turn] = top.split('<section');
  assert.ok((state.match(/<button/g) || []).length <= 1, 'at most one action beside the sentence');
  assert.equal((turn.match(/<button/g) || []).length, 2, 'Your turn: select all, approve');
  assert.equal(count(/<(form|select|textarea)|type="(number|text|checkbox)"/g), 0, 'no setting');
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
  appendChild() {},
  setAttribute(k, v) { this.attrs[k] = v; },
  hasAttribute(k) { return k in this.attrs; },
});

function loadPanel(handler) {
  const window = {};
  const posts = [];
  const fetch = (url, opts) => {
    posts.push([url, opts]);
    return Promise.resolve(handler(url, opts));
  };
  const document = { activeElement: null, createElement: fakeNode, createTextNode: t => ({ text: t }) };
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
      if (sel === '[name="flow-mode"]') return ['mode-off', 'mode-advise'].map(s => card.querySelector(s));
      return [];
    },
  };
  const form = card.querySelector('form');
  form.elements = {};
  for (const n of ['merges_per_hour_min', 'merges_per_hour_max', 'in_work_max', 'waiting_for_person_max']) form.elements[n] = mk();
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
  assert.deepEqual(posts.map(x => [x[0], x[1].method]), [['/api/self-upgrade', 'POST']], 'it calls the existing upgrade endpoint');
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
  const top = panel.markup().split('<details')[0];
  assert.doesNotMatch(top, /faster|slower|above|below|usual|normal|too (much|little)|slow step|backing up/i);
});
