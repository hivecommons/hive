// The 24-hour scaling chart on each ClankeR row of "All agents"
// (js/agent-scale.js, hiveChart's bucket step in js/charts.js): its geometry,
// its words, and that a new history repaints the chart and nothing else.
//
// Runs the shipped functions from the generated dashboard bundle against a
// small fake DOM; no browser or Go process is started.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const source = name => fs.readFileSync(path.join(__dirname, 'static-src', 'js', name), 'utf8');

function extractFunction(text, name) {
  const start = text.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists`);
  let depth = 0;
  for (let i = text.indexOf('{', start); i < text.length; i++) {
    if (text[i] === '{') depth++;
    if (text[i] === '}') depth--;
    if (depth === 0) return text.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

function block(name) {
  const m = html.match(new RegExp('// ' + name + ' helpers begin\\n([\\s\\S]*?)// ' + name + ' helpers end'));
  assert.ok(m, name + ' helpers are in the generated page');
  return m[1];
}

const esc = s => String(s == null ? '' : s).replace(/[&<>"']/g, c => (
  { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const NOW = Date.parse('2026-12-30T12:00:00Z');
const at = clock => Date.parse('2026-12-30T' + clock + ':00Z') / 1000;

// An element made from markup. The chart boxes inside it are elements of
// their own, so a test sees which of the two was touched.
class El {
  constructor(src) { this.src = src; this.children = []; this.parent = null; this.attrs = {}; this.boxes = null; this.innerHTML = ''; this.vars = {}; this.style = { setProperty: (k, v) => { this.vars[k] = v; } }; }
  get firstElementChild() { return this.children[0] || null; }
  get firstChild() { return this.children[0] || null; }
  get nextElementSibling() { return this.parent.children[this.parent.children.indexOf(this) + 1] || null; }
  removeChild(child) { this.children.splice(this.children.indexOf(child), 1); child.parent = null; return child; }
  appendChild(child) { return this.insertBefore(child, null); }
  insertBefore(child, ref) {
    if (child.parent) child.parent.removeChild(child);
    this.children.splice(ref ? this.children.indexOf(ref) : this.children.length, 0, child);
    child.parent = this;
    return child;
  }
  replaceChild(next, old) { this.children[this.children.indexOf(old)] = next; next.parent = this; old.parent = null; return old; }
  getAttribute(name) { return name in this.attrs ? this.attrs[name] : null; }
  setAttribute(name, value) { this.attrs[name] = value; }
  addEventListener() {}
  contains() { return false; }
  querySelector() { return null; }
  querySelectorAll(selector) {
    if (selector !== '[data-agent-scale]') return [];
    if (!this.boxes) {
      this.boxes = [...this.src.matchAll(/data-agent-scale="([^"]*)"/g)].map(m => {
        const box = new El(m[0]);
        box.attrs['data-agent-scale'] = m[1];
        return box;
      });
    }
    return this.boxes.concat(...this.children.map(c => c.querySelectorAll(selector)));
  }
  all() { return [this].concat(...this.children.map(c => c.all())); }
}

const MENU_FUNCS = [
  'agentDrainPaused', 'drainPauseReason', 'drainPauseUntilText', 'drainPauseLabel', 'drainPauseMarkerHTML',
  'roleCadenceFor', 'roleCadenceTimeText', 'roleCadenceState', 'roleCadenceLabel', 'roleCadenceTip',
  'roleCadenceMarkerHTML', '_sidebarRoleCadences', '_clankerGroupKey', '_clankerSinceMs', '_clankerRowGroups',
  '_clankerItemsText', '_sidebarClankerAgents', '_sidebarClankerTaskAgents', '_sidebarUnregisteredClankerRoles',
  '_clankerPersistKey', '_clankerDomKey', '_clankerSafeURL', '_clankerActiveItemURL', '_clankerActiveItemHTML',
  '_clankerInstanceHTML', '_clankerItemMetaHTML', '_clankerInstanceMetaHTML', 'clankerRosterAge', 'clankerRosterNowMs',
  '_clankerRowStateWord', '_clankerGroupStateText', '_clankerGroupStateHTML', 'roleLastTurnText', 'roleLastTurnHTML',
  'roleLastTurnItems', 'roleLastTurnItemsHTML', '_clankerTurnFocus', '_sidebarDoctors', 'ocUpdateSidebarAgents',
];

// The menu as shipped, with the history answers the test gives. saved is the
// browser's storage: which rows are expanded.
function page(saved) {
  const tree = new El('<div id="oc-agent-tree"></div>');
  const other = { style: {}, classList: { toggle() {} } };
  const win = { _lastAgents: [], _lastDoctors: [], _lastClankerAgents: [], _lastClankerTaskAgents: [] };
  const fetches = [];
  const timers = {};
  const p = { tree, win, fetches, timers, answer: null };
  const document = {
    body: {}, activeElement: null, visibilityState: 'visible',
    getElementById: id => (id === 'oc-agent-tree' ? tree : other),
    createElement() {
      const tpl = { content: { firstElementChild: null } };
      Object.defineProperty(tpl, 'innerHTML', { set(h) { tpl.content.firstElementChild = new El(h); } });
      return tpl;
    },
  };
  const ctx = {
    window: win, document, esc, escapeHtml: esc, isNaN,
    localStorage: { getItem: k => (k === 'hive-sidebar-collapsed' ? JSON.stringify(saved || {}) : null), setItem() {} },
    hivePrefs: { get: (k, d) => d, set() {} },
    safeJsonParse: s => JSON.parse(s),
    _sidebarAgents: () => [], _sidebarBuildGroups: () => [],
    agentQueueEffectRenderChips() {}, agentQueueEffectApplyFilter() {}, _sidebarAttachDragHandlers() {},
    ocRefreshDrainState() {}, ocUpdateSidebarDoctors() {}, navGroupsRefresh() {},
    formatDashboardDateTime: (d, o) => (o.hour ? d.toISOString().slice(11, 16) : d.toISOString().slice(5, 10)),
    dashboardSetInterval(key, fn, ms) { timers[key] = { fn, ms }; },
    fetch(url) { fetches.push(url); return p.answer(); },
    Date: class extends Date {
      constructor(...args) { if (args.length) super(...args); else super(NOW); }
      static now() { return NOW; }
    },
  };
  vm.runInNewContext([
    'let _drainRowsDrained = false;',
    'const OC_NAV_AVATAR_PX = 18, CLANKER_ROSTER_HEAD_CHARS = 7, CLANKER_ROSTER_STALE_AFTER_MS = 30000;',
    'const _clankerRoster = { agents: null, taskAgents: null, generatedAtMs: 0, receivedAtMs: 0 };',
    source('charts.js'),
    MENU_FUNCS.map(n => extractFunction(html, n)).join('\n'),
    block('agent tree'), block('agent scale'),
    'this.api = { render: ocUpdateSidebarAgents, poll: agentScalePoll, start: agentScaleStart, series: agentScaleSeries,' +
    ' text: agentScaleText, chart: window.hiveChart };',
  ].join('\n'), ctx);
  p.api = ctx.api;
  p.box = key => tree.querySelectorAll('[data-agent-scale]').find(b => b.attrs['data-agent-scale'] === key);
  return p;
}

const worker = (role, state, n) => ({ login: 'Alice', role, instance: 'w-' + n, instanceId: 'w-' + n, transport: 'external', state, since: '2026-12-30T08:00:00Z' });
const workers = (role, count, busy) => Array.from({ length: count }, (_, i) => worker(role, i < busy ? 'reviewing' : 'idle', i));
const history = agents => () => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve({ start: at('11:40'), step_s: 300, agents }) });
const line = markup => /class="hc-line"[^>]* d="([^"]*)"/.exec(markup)[1];
const shade = markup => (/class="hc-area-fill" d="([^"]*)"/.exec(markup) || [])[1];

test('the line is made of steps, scaled to the agent\'s own maximum', () => {
  const { chart } = page().api;
  const draw = (values, busy) => chart('step', { values, busy }, { buckets: true, width: 40, height: 12, ariaLabel: 'words' });
  // Zero is the bottom (11), the own maximum the top (1), each value one
  // bucket wide, and the line ends at the right edge.
  assert.equal(line(draw([1, 1, 2, 1])), 'M0 6H20V1H30V6H40');
  assert.equal(line(draw([15, 15, 30, 15])), line(draw([1, 1, 2, 1])), 'a x2 and a x30 agent use the same height');
  assert.equal(line(draw([1, 1, 1, 1])), 'M0 1H40', 'an agent that never scales is a flat line');
  assert.equal(line(draw([0, 0, 0, 0])), 'M0 11H40');
  assert.equal(line(draw([2, null, null, 1])), 'M0 1H10M30 6H40', 'unrecorded buckets are a break, not a zero');
  assert.equal(draw([null, null], []), '', 'nothing recorded draws nothing');
  const markup = draw([1, 2]);
  assert.match(markup, /viewBox="0 0 40 12" role="img" aria-label="words" preserveAspectRatio="none"/);
  assert.doesNotMatch(markup, /<details|style=|#[0-9a-f]{3}/i, 'no data table inside a button, no colours of its own');
});

test('the busy part is shaded under the line, and only where it was recorded', () => {
  const { chart } = page().api;
  const draw = (values, busy) => chart('step', { values, busy }, { buckets: true, width: 40, height: 12 });
  assert.equal(shade(draw([2, 2, 2, 2], [0, 1, 1, 2])), 'M10 11V6H30V11ZM30 11V1H40V11Z');
  assert.equal(shade(draw([2, 2, 2, 2], [null, null, null, 2])), 'M30 11V1H40V11Z');
  assert.equal(shade(draw([1, 2, 2, 2], [9, 0, 0, 0])), 'M0 11V6H10V11Z', 'never more busy than there were');
  assert.equal(shade(draw([2, 2], undefined)), undefined, 'no busy history, no shade');
});

test('the last bucket is the live count, and the words say what the chart shows', () => {
  const { series, text } = page().api;
  const state = { byKey: {}, start: at('11:40'), stepSec: 300 };
  const live = { name: 'scanner', n: 30, busy: 16 };
  const entry = { n: [20, 26, 30, 30], busy: [5, 6, 7, 8], change: { at: at('10:48'), from: 26, to: 30 } };
  assert.equal(text('scanner', series(entry, live), live, state, NOW),
    'scanner, last 24 hours: 30 workers now (16 busy), lowest 20, highest 30. Last change at 10:48, from 26 to 30.');
  assert.equal(series(entry, live).busy[3], 16);
  assert.equal(entry.busy[3], 8, 'the answer itself is not changed');

  // The menu sees a change before the history does.
  const fewer = { name: 'scanner', n: 12, busy: 0 };
  assert.match(text('scanner', series(entry, fewer), fewer, state, NOW), /12 workers now \(0 busy\), lowest 12, highest 30\. Last change just now, from 30 to 12\.$/);
  // After a restart the last bucket has no reading: nothing changed that anyone saw.
  const gap = Object.assign({}, entry, { n: [20, 26, 30, -1] });
  assert.match(text('scanner', series(gap, fewer), fewer, state, NOW), /Last change at 10:48, from 26 to 30\.$/);

  const young = { n: [-1, -1, 1, 1], busy: [-1, -1, 0, 0] };
  const single = { name: 'quality', n: 1, busy: 0 };
  assert.equal(text('quality', series(young, single), single, state, NOW),
    'quality, last 24 hours: 1 worker now (0 busy), lowest 1, highest 1. No change. The history starts at 11:50.');
  const yesterday = Object.assign({}, entry, { change: { at: at('13:00') - 86400, from: 1, to: 2 } });
  assert.match(text('scanner', series(yesterday, live), live, state, NOW), /Last change at 12-29 13:00, from 1 to 2\./);

  assert.equal(series(undefined, single), null);
  assert.equal(series({ n: [-1, -1], busy: [-1, -1] }, single), null);
  assert.match(text('quality', null, single, state, NOW), /1 worker now \(0 busy\)\. No history yet\.$/);
  assert.match(text('quality', null, single, { byKey: null }, NOW), /The history has not loaded yet\.$/);
});

test('a new history repaints the charts and leaves every row, open or closed, alone', async () => {
  const p = page({ 'clanker:scanner:Alice': false });
  p.win._lastClankerAgents = workers('scanner', 3, 2).concat(workers('quality', 1, 0));
  p.win._lastClankerTaskAgents = [worker('', 'idle', 9)];
  p.api.render();
  const rows = p.tree.all();
  const sources = rows.map(el => el.src);
  const open = rows.find(el => el.src.includes('data-clanker-agent="scanner:Alice"'));
  assert.match(open.src, /aria-expanded="true"/);
  // Inline: name, contributor id, the chart's box, the count, the badge.
  assert.match(open.src, /scanner <span class="oc-clanker-owner">@Alice<\/span><\/span><span class="oc-scale-spark" data-agent-scale="scanner:alice"><\/span><\/span><span class="oc-clanker-count">×3<\/span>/);
  const box = p.box('scanner:alice');
  assert.equal(box.innerHTML, '', 'before the first answer the box is empty');
  assert.match(box.attrs.title, /3 workers now \(2 busy\)\. The history has not loaded yet/);
  assert.equal(box.vars['--oc-scale-name'], '5.6ch', 'the room the name needs, which decides when the chart goes');

  p.answer = history([
    { role: 'scanner', login: 'alice', n: [1, 1, 2, 3], busy: [0, 1, 1, 2] },
    { role: '', login: 'Alice', n: [1, 1, 1, 1], busy: [0, 0, 0, 0] },
  ]);
  await p.api.poll();
  assert.deepEqual(p.fetches, ['/api/clankers/scale-history']);
  assert.equal(line(box.innerHTML), 'M0 9H36V5H54V1H72');
  assert.equal(box.attrs['aria-label'], box.attrs.title);
  assert.match(p.box(':alice').attrs.title, /^task, last 24 hours: /, 'a session without a role has its own history');
  assert.equal(p.box('quality:alice').innerHTML, '', 'an agent without a history keeps an empty box');

  // The same answer again touches nothing, not even the chart.
  box.innerHTML = 'untouched';
  await p.api.poll();
  assert.equal(box.innerHTML, 'untouched');

  const after = p.tree.all();
  assert.equal(after.length, rows.length);
  after.forEach((el, i) => {
    assert.equal(el, rows[i], 'the same element');
    assert.equal(el.src, sources[i]);
  });

  // A menu render whose row did change draws the chart in the same pass.
  p.win._lastClankerAgents = workers('scanner', 4, 4);
  p.api.render();
  assert.match(p.box('scanner:alice').attrs.title, /4 workers now \(4 busy\), lowest 1, highest 4\. Last change just now, from 3 to 4/);
  assert.match(p.tree.all().map(el => el.src).join(''), /aria-expanded="true"[^>]*aria-controls="oc-clanker-instances-scanner-Alice"/);
});

test('a failed read keeps the charts; a hub without the route is asked once', async () => {
  const p = page();
  p.win._lastClankerAgents = workers('scanner', 2, 1);
  p.answer = history([{ role: 'scanner', login: 'Alice', n: [2, 2], busy: [1, 1] }]);
  p.api.render();
  await p.api.poll();
  const drawn = p.box('scanner:alice').innerHTML;
  assert.ok(drawn);
  for (const answer of [() => Promise.reject(new Error('down')), () => Promise.resolve({ ok: false, status: 503 })]) {
    p.answer = answer;
    await p.api.poll();
    assert.equal(p.box('scanner:alice').innerHTML, drawn);
  }
  p.answer = () => Promise.resolve({ ok: false, status: 404 });
  await p.api.poll();
  const asked = p.fetches.length;
  p.api.start();
  p.timers['agent-scale-poll'].fn();
  assert.equal(p.fetches.length, asked);
});
