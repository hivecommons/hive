// The 24-hour scale sparkline on each "All agents" Clanker row
// (hivecommons/hive#28700): the row carries a fixed sparkline slot between
// the agent name and the ×N count; the SVG is a step line of the instance
// count scaled to the group's own maximum with the busy instances shaded
// under it, ending at now; the hover names the current count, the 24-hour
// minimum and maximum, and the time and size of the last change; and a
// history refresh repaints ONLY the sparklines (a version check skips
// already-painted rows, and the paint pass touches nothing but the spark
// containers). An agent with no history yet keeps an empty slot.
//
// Executes the shipped sidebar code from the generated dashboard bundle
// against a tiny fake DOM; no browser or Go process is started.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const css = fs.readFileSync(path.join(__dirname, 'static-src', 'css', 'sidebar.css'), 'utf8');

// js/charts.js is self-contained (hc* names, no other script's globals), so
// the node harness can load it alone: hiveStepSpark is the sanctioned chart
// builder the sidebar's sparkline calls (TestSVGRatchet keeps chart markup
// out of the sidebar's own sources).
const chartsWindow = {};
new Function('window', fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'charts.js'), 'utf8'))(chartsWindow);
const hiveStepSpark = chartsWindow.hiveStepSpark;

// The dashboard's preference helper as shipped (js/dashboard-prefs.js), over
// the given storage: the agent tree keeps its folds through it.
const PREFS_SRC = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'dashboard-prefs.js'), 'utf8');
function prefsOn(storage) {
  return new Function('window', PREFS_SRC + '\nreturn hivePrefs;')({ localStorage: storage, sessionStorage: storage });
}

function extractFunction(text, name) {
  const start = text.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists`);
  const brace = text.indexOf('{', start);
  let depth = 0;
  for (let i = brace; i < text.length; i++) {
    const ch = text[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return text.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

// The "All agents" tree helpers (#27652) the shipped ocUpdateSidebarAgents
// builds its sections with: one marked block of constants and functions.
function agentTreeHelpers(text) {
  const m = text.match(/\/\/ agent tree helpers begin\n([\s\S]*?)\/\/ agent tree helpers end/);
  assert.ok(m, 'agent tree helpers not found');
  return m[1];
}

// The sparkline constants the shipped code draws with. var (not const) so a
// script-scope declaration becomes a property of the vm context's global
// object, where later scripts in the same context read it back.
const SPARK_CONSTS = [
  'var CLANKER_SCALE_WINDOW_MS = 24 * 60 * 60 * 1000;',
  'var CLANKER_SPARK_W = 56;',
  'var CLANKER_SPARK_H = 14;',
  'var _clankerScale = { groups: null, version: 0, inFlight: false };',
].join('\n');

const SPARK_FUNCS = [
  extractFunction(html, 'clankerScaleKey'),
  extractFunction(html, 'clankerSparklineSteps'),
  extractFunction(html, 'clankerSparklineSVG'),
  extractFunction(html, 'clankerSparklineTitle'),
  extractFunction(html, 'clankerRosterAge'),
  extractFunction(html, 'ocPaintClankerSparklines'),
].join('\n');

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => (
    { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
  ));
}

// ── The row markup: the slot sits on the row's line, before the ×N count ──

// Renders the tree for a clanker roster, exactly as the sidebar_clanker_group
// harness does, and returns the tree HTML.
function render(clankerAgents, taskAgents) {
  const els = {};
  const el = id => (els[id] || (els[id] = {
    id, innerHTML: '', textContent: '', dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    querySelectorAll() { return []; },
  }));
  const win = { _lastAgents: [] };
  if (clankerAgents !== undefined) win._lastClankerAgents = clankerAgents;
  if (taskAgents !== undefined) win._lastClankerTaskAgents = taskAgents;
  const storage = {
    getItem() { return null; },
    setItem() {},
  };
  const ctx = {
    window: win,
    document: { getElementById: id => el(id) },
    localStorage: storage,
    hivePrefs: prefsOn(storage),
    esc,
    escapeHtml: esc,
    safeJsonParse: (s, d) => { try { return JSON.parse(s); } catch (e) { return d; } },
    _sidebarAgents: () => [],
    _sidebarBuildGroups: () => [{ name: null, agents: [] }],
    agentQueueEffectRenderChips() {},
    agentQueueEffectApplyFilter() {},
    _sidebarAttachDragHandlers() {},
    ocRefreshDrainState() {},
    ocShowDoctorDetail() {},
    navGroupsRefresh() {},
    avatarImg: () => '<img class="oc-avatar">',
    ghAvatarURL: login => 'https://avatars.example/' + login,
    formatDashboardDateTime: (d, opts, iso) => 'HH:MM<' + iso + '>',
    isNaN,
    Date,
  };
  ctx.window.document = ctx.document;
  // The shipped sparkline builder is reached through window.hiveStepSpark
  // (charts.js hangs it off window), exactly as the page loads it.
  ctx.window.hiveStepSpark = hiveStepSpark;
  vm.runInNewContext([
    'let _drainRowsDrained = false;',
    extractFunction(html, 'agentDrainPaused'),
    extractFunction(html, 'drainPauseReason'),
    extractFunction(html, 'drainPauseUntilText'),
    extractFunction(html, 'drainPauseLabel'),
    extractFunction(html, 'drainPauseMarkerHTML'),
    extractFunction(html, 'roleCadenceFor'),
    extractFunction(html, 'roleCadenceTimeText'),
    extractFunction(html, 'roleCadenceState'),
    extractFunction(html, 'roleCadenceLabel'),
    extractFunction(html, 'roleCadenceTip'),
    extractFunction(html, 'roleCadenceMarkerHTML'),
    extractFunction(html, 'roleLastTurnText'),
    extractFunction(html, 'roleLastTurnHTML'),
    extractFunction(html, 'roleLastTurnItems'),
    extractFunction(html, 'roleLastTurnItemsHTML'),
    extractFunction(html, '_clankerTurnFocus'),
    extractFunction(html, 'clankerRosterAge'),
    'function clankerRosterNowMs() { return Date.parse("2026-12-22T15:20:00Z"); }',
    'const _clankerRoster = {};',
    extractFunction(html, '_clankerRowStateWord'),
    extractFunction(html, '_clankerGroupStateText'),
    extractFunction(html, '_clankerGroupStateHTML'),
    extractFunction(html, '_sidebarRoleCadences'),
    extractFunction(html, '_clankerGroupKey'),
    extractFunction(html, '_clankerSinceMs'),
    extractFunction(html, '_clankerRowGroups'),
    extractFunction(html, '_clankerItemsText'),
    extractFunction(html, '_sidebarClankerAgents'),
    extractFunction(html, '_sidebarClankerTaskAgents'),
    agentTreeHelpers(html),
    extractFunction(html, '_sidebarUnregisteredClankerRoles'),
    extractFunction(html, '_clankerPersistKey'),
    extractFunction(html, '_clankerDomKey'),
    extractFunction(html, '_clankerSafeURL'),
    extractFunction(html, '_clankerActiveItemURL'),
    extractFunction(html, '_clankerActiveItemHTML'),
    extractFunction(html, '_clankerInstanceHTML'),
    extractFunction(html, '_sidebarDoctors'),
    extractFunction(html, '_doctorKey'),
    SPARK_CONSTS,
    SPARK_FUNCS,
    extractFunction(html, 'ocUpdateSidebarAgents'),
    extractFunction(html, 'ocUpdateSidebarDoctors'),
    'const OC_NAV_AVATAR_PX = 18;',
    'const _doctorOpen = new Set();',
    'ocUpdateSidebarAgents();',
    'ocUpdateSidebarDoctors();',
  ].join('\n'), ctx);
  return els['oc-agent-tree'].innerHTML;
}

function rows(body) {
  return body.match(/<button type="button" class="oc-nav-item oc-clanker-agent oc-clanker-group-header[^"]*"[\s\S]*?(?:ClankeR|external|🔒 [^<]*)<\/span><\/button>/g) || [];
}

function clanker(login, role, id, since, extra) {
  return Object.assign({ login, role, contributorId: id, since, admitted: true }, extra || {});
}

test('a group row carries a sparkline slot between the name and the ×N count', () => {
  const seven = [1, 2, 3, 4, 5, 6, 7].map(i => clanker('clubanderson', 'scanner', 'c-0' + i, `2026-12-1${i}T00:00:00Z`));
  const body = render(seven);
  const row = rows(body)[0];
  assert.ok(row, 'a group row rendered');
  const sparkAt = row.indexOf('class="oc-clanker-spark"');
  const countAt = row.indexOf('class="oc-clanker-count"');
  const nameAt = row.indexOf('class="oc-nav-text"');
  assert.ok(sparkAt !== -1, 'the row carries a sparkline slot: ' + row);
  assert.ok(nameAt !== -1 && nameAt < sparkAt, 'the slot sits after the agent name');
  assert.ok(countAt !== -1 && sparkAt < countAt, 'the slot sits before the ×N count');
  const roleAt = row.indexOf('data-spark-role="scanner"');
  const loginAt = row.indexOf('data-spark-login="clubanderson"');
  assert.ok(roleAt !== -1 && loginAt !== -1, 'the slot carries the group identity for the history lookup');
});

test('a single-instance row keeps the slot; a task row keys it by the empty role', () => {
  const body = render(
    [clanker('kellyaa', 'scanner', 'c-k1', '2026-12-10T00:00:00Z')],
    [clanker('kellyaa', '', 'c-k2', '2026-12-10T00:00:00Z')]
  );
  const all = rows(body);
  assert.equal(all.length, 2, 'one role row and one task row');
  const roleRow = all.find(r => r.includes('data-spark-role="scanner"'));
  const taskRow = all.find(r => r.includes('data-clanker-task='));
  assert.ok(roleRow, 'the role row keeps its slot');
  assert.ok(!roleRow.includes('oc-clanker-count"'), 'a single instance shows no ×N, but the slot stays');
  assert.ok(taskRow, 'the task row rendered');
  assert.ok(taskRow.includes('data-spark-role=""'), 'a task-driven group is keyed by the empty role the server sees, not the row\'s "task" label');
});

// ── The SVG: steps, own-maximum scale, busy area, now on the right ────────

const NOW_MS = Date.parse('2026-12-30T16:00:00Z');
const WINDOW_START = NOW_MS - 24 * 60 * 60 * 1000;

// Runs one snippet of shipped code (plus the shared constants) in a fresh
// context and returns its value; the IIFE makes a top-level return legal.
function sparkEval(src, sandbox) {
  return vm.runInNewContext('(function(){\n' + src + '\n})()', sandbox || {});
}

function svgOf(hist) {
  return sparkEval(
    SPARK_CONSTS + '\n' + SPARK_FUNCS + '\nreturn clankerSparklineSVG(' + JSON.stringify(hist) + ', ' + NOW_MS + ');',
    { Date, isNaN, Number, Math, Array, window: { hiveStepSpark } }
  );
}

function stepsOf(hist) {
  return sparkEval(
    SPARK_CONSTS + '\n' + SPARK_FUNCS + '\nreturn clankerSparklineSteps(' + JSON.stringify(hist) + ', ' + NOW_MS + ');',
    { Date, isNaN, Number, Array }
  );
}

test('the series key matches the server contract: role, NUL, lowercased login', () => {
  const key = sparkEval(SPARK_FUNCS + '\nreturn clankerScaleKey("scanner", "Alice");');
  assert.equal(key, 'scanner\u0000alice');
});

test('a step line of the instance count, scaled to the group\'s own maximum', () => {
  const hist = {
    current: 5, min: 2, max: 6,
    points: [
      { t: new Date(WINDOW_START).toISOString(), n: 2, b: 1 },
      { t: new Date(NOW_MS - 12 * 3600 * 1000).toISOString(), n: 6, b: 4 },
      { t: new Date(NOW_MS - 3600 * 1000).toISOString(), n: 5, b: 2 },
    ],
  };
  const svg = svgOf(hist);
  assert.ok(svg.includes('viewBox="0 0 56 14"'), 'fixed 56×14 viewBox: ' + svg);
  assert.ok(svg.includes('preserveAspectRatio="none"'), 'the spark stretches with its shrinking slot: ' + svg);
  assert.ok(/aria-label="[^"]+"/.test(svg), 'the chart carries its accessible summary: ' + svg);
  // y(n) = 13 - 12·n/6: 2→9, 6→1, 5→3. x: 0, 28, ~53.7, ending at 56.
  const line = /class="hc-line" d="([^"]*)"/.exec(svg)[1];
  assert.ok(line.startsWith('M0.0,9.0'), 'opens at the window\'s start value: ' + line);
  assert.ok(line.includes('H28.0V1.0'), 'steps up to the 24h maximum: ' + line);
  assert.ok(/H53\.[67]V3\.0H56$/.test(line), 'steps to the current count and ends at now on the right: ' + line);
  // The busy area runs under the line: y(1)=11, y(4)=5, y(2)=9, baseline 14.
  const busy = /class="hc-area-fill" d="([^"]*)"/.exec(svg)[1];
  assert.ok(busy.startsWith('M0.0,14 L0.0,11.0'), 'the area opens on the baseline at the busy count: ' + busy);
  assert.ok(busy.includes('V5.0') && busy.includes('V9.0'), 'the busy steps follow the busy counts: ' + busy);
  assert.ok(busy.endsWith('V14 Z'), 'the area closes on the baseline at now: ' + busy);
});

test('a ×2 and a ×30 agent are both readable: each scales to its own maximum', () => {
  const flat = n => ({
    current: n, min: n, max: n,
    points: [{ t: new Date(WINDOW_START).toISOString(), n, b: 0 }],
  });
  const two = svgOf(flat(2));
  const thirty = svgOf(flat(30));
  // A flat line is d="M0.0,<y>H56", so the y capture must not demand the
  // closing quote a multi-step line never reaches mid-attribute.
  const yOf = svg => parseFloat(/class="hc-line" d="M0\.0,([\d.]+)/.exec(svg)[1]);
  assert.ok(two.includes('H56'), 'a never-scaling agent draws one flat step to now: ' + two);
  assert.ok(!two.includes('hc-area-fill'), 'a never-busy agent draws no busy sliver: ' + two);
  assert.equal(yOf(two), yOf(thirty), 'both flat lines sit at the same height: each is scaled to its own maximum');
});

test('a count that moved since the last sample gets its step at now', () => {
  const steps = stepsOf({
    current: 5,
    points: [{ t: new Date(NOW_MS - 3600 * 1000).toISOString(), n: 2, b: 1 }],
  });
  assert.equal(steps.length, 2, 'the live current count becomes a final step');
  assert.equal(steps[1].ms, NOW_MS, 'the step lands at now');
  assert.equal(steps[1].n, 5, 'the step carries the live count');
});

test('a group with no history yet keeps an empty slot of the same width', () => {
  assert.equal(svgOf({ current: 3, min: 3, max: 3, points: [] }), '', 'no points, no SVG');
  assert.equal(svgOf({}), '', 'no series, no SVG');
  // The slot itself is CSS-fixed, so the empty space keeps the row aligned:
  // the rule must size the slot, not its contents.
  const rule = /\.oc-clanker-spark \{[^}]*\}/.exec(css);
  assert.ok(rule, 'the sparkline slot has a rule in sidebar.css');
  assert.ok(rule[0].includes('flex: 0 1 56px'), 'a fixed 56px slot: ' + rule[0]);
});

// ── The hover: current, min, max, and the last change ─────────────────────

test('the tooltip names the current count, the 24h min and max, and the last change', () => {
  const title = sparkEval(
    SPARK_CONSTS + '\n' + SPARK_FUNCS + '\nreturn clankerSparklineTitle(' + JSON.stringify({
      current: 5, min: 2, max: 6,
      last_change: { at: new Date(NOW_MS - 3600 * 1000).toISOString(), from: 6, to: 5 },
    }) + ', ' + NOW_MS + ');',
    { Date, isNaN, Number }
  );
  assert.ok(title.includes('now ×5'), 'current count: ' + title);
  assert.ok(title.includes('min ×2, max ×6'), '24h minimum and maximum: ' + title);
  assert.ok(title.includes('last change 1h ago: ×6 → ×5'), 'time and size of the last change: ' + title);
});

test('no change in the window, no last-change line', () => {
  const title = sparkEval(
    SPARK_CONSTS + '\n' + SPARK_FUNCS + '\nreturn clankerSparklineTitle(' + JSON.stringify({
      current: 3, min: 3, max: 3, last_change: { at: new Date(NOW_MS).toISOString(), from: 3, to: 3 },
    }) + ', ' + NOW_MS + ');',
    { Date, isNaN, Number }
  );
  assert.ok(!title.includes('last change'), 'a from==to change is no change: ' + title);
});

// ── The repaint: only the sparklines, and only when the data moved ────────

function sparkEl(role, login) {
  const el = {
    attrs: { 'data-spark-role': role, 'data-spark-login': login, title: 'old' },
    paints: 0,
    html: 'STALE',
    getAttribute(n) { return this.attrs[n]; },
    setAttribute(n, v) { this.attrs[n] = v; },
    removeAttribute(n) { delete this.attrs[n]; },
  };
  Object.defineProperty(el, 'innerHTML', {
    get() { return this.html; },
    set(v) { this.paints++; this.html = v; },
  });
  return el;
}

function paintContext(sparks) {
  const tree = { querySelectorAll(sel) { return sel === '.oc-clanker-spark' ? sparks : []; } };
  const ctx = {
    document: { getElementById: id => (id === 'oc-agent-tree' ? tree : null) },
    Date, isNaN, Number, Math, Array,
  };
  ctx.window = { document: ctx.document, hiveStepSpark };
  return vm.createContext(ctx);
}

test('a history refresh repaints only the sparklines, and only the stale ones', () => {
  const known = sparkEl('scanner', 'Alice');
  const unknown = sparkEl('reviewer', 'bob');
  const ctx = paintContext([known, unknown]);
  const hist = { current: 4, min: 1, max: 4, points: [{ t: new Date(WINDOW_START).toISOString(), n: 4, b: 2 }] };
  const groups = {};
  groups['scanner\u0000alice'] = hist;

  // One script declares the shipped code and its state, then paints. The
  // follow-ups run in the SAME context, like later scripts on a page: they
  // see the vars the first script declared.
  vm.runInContext(SPARK_CONSTS + '\n' + SPARK_FUNCS + '\n' +
    '_clankerScale.groups = ' + JSON.stringify(groups) + '; _clankerScale.version = 1;\nocPaintClankerSparklines();', ctx);
  assert.equal(known.paints, 1, 'the known group painted once');
  assert.ok(known.html.includes('class="hc-svg"'), 'the slot holds the sparkline SVG');
  assert.ok(known.attrs.title.includes('now ×4'), 'the slot carries its own hover');
  assert.equal(unknown.paints, 1, 'the unknown group was cleared once');
  assert.equal(unknown.html, '', 'a group with no history keeps an empty space');
  assert.ok(!('title' in unknown.attrs), 'an empty slot carries no stale hover');

  // The same data version again (a roster repaint between polls): nothing
  // is rewritten — rows are not rebuilt through the sparkline path.
  vm.runInContext('ocPaintClankerSparklines();', ctx);
  assert.equal(known.paints, 1, 'a kept row is not repainted');
  assert.equal(unknown.paints, 1, 'a kept empty slot is not repainted');

  // New data (the next history answer): only the sparkline containers move.
  vm.runInContext('_clankerScale.version = 2; ocPaintClankerSparklines();', ctx);
  assert.equal(known.paints, 2, 'a version bump repaints the sparkline in place');
  assert.equal(unknown.paints, 2, 'the empty slot is re-cleared, nothing else');
});

// ── The narrow menu: the sparkline gives way before the name or the count ──

test('in a narrow menu the sparkline gives way before the name or the count', () => {
  const spark = /\.oc-clanker-spark \{[^}]*\}/.exec(css)[0];
  assert.ok(spark.includes('flex: 0 1 56px'), 'the slot may shrink (flex-shrink 1): ' + spark);
  assert.ok(spark.includes('min-width: 0'), 'the slot shrinks to nothing: ' + spark);
  const count = /\.oc-clanker-count \{[^}]*\}/.exec(css)[0];
  assert.ok(count.includes('flex-shrink: 0'), 'the ×N count never gives way: ' + count);
  // Anchored to a rule of its own: a bare /\.oc-nav-text \{/ first matches
  // the .oc-nav-item-hidden strike-through rule, which carries no flex.
  const text = /\n    \.oc-nav-text \{[^}]*\}/.exec(css)[0];
  assert.ok(text.includes('flex: 1'), 'the name keeps its flexible basis-0 share: ' + text);
});
