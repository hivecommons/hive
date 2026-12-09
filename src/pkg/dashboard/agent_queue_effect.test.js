// Queue-effect badges, filter chips and Settings column (hivecommons/hive#22462).
// Executes the shipped helpers in a vm against a tiny fake DOM; no browser,
// polling loop or Go process is started.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const fn = (file, name) => {
  const found = source(file).match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name);
  return found[0];
};

const AGENTS = [
  { name: 'scanner', state: 'running', busy: 'idle' },
  { name: 'adjudicator', state: 'running', busy: 'idle' },
  { name: 'reviewer', state: 'running', busy: 'idle' },
  { name: 'strategist', state: 'running', busy: 'idle', offByCadence: true },
  { name: 'ci-maintainer', state: 'running', busy: 'idle', paused: true },
  { name: 'custom-bot', state: 'running', busy: 'idle', queueEffect: 'gates' },
  { name: 'mystery', state: 'running', busy: 'idle' },
];

function load(saved) {
  const store = new Map(saved === undefined ? [] : [['hive-agent-queue-effect-filter', saved]]);
  const chips = { innerHTML: '' };
  const document = { getElementById: id => (id === 'oc-agent-qe-chips' ? chips : null) };
  const ctx = vm.createContext({
    document, console,
    localStorage: { getItem: k => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)) },
    esc: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
  });
  vm.runInContext(source('agent-queue-effect'), ctx);
  vm.runInContext(`var sidebarRenders = 0; function ocUpdateSidebarAgents() { sidebarRenders++; }`, ctx);
  return { ctx, store, chips };
}

function fakeTree(agents) {
  const rows = agents.map(a => ({ dataset: { agentNav: a.name }, hidden: false }));
  return { rows, querySelectorAll: sel => { assert.equal(sel, '[data-agent-nav]'); return rows; } };
}

function visible(ctx, agents) {
  const tree = fakeTree(agents);
  const map = {};
  agents.forEach(a => { map[a.name] = a; });
  ctx.agentQueueEffectApplyFilter(tree, map);
  return tree.rows.filter(r => !r.hidden).map(r => r.dataset.agentNav);
}

test('category comes from the field first, then the role default, else none', () => {
  const { ctx } = load();
  assert.equal(ctx.agentQueueEffect({ name: 'scanner' }), 'produces');
  assert.equal(ctx.agentQueueEffect({ name: 'adjudicator' }), 'resolves');
  assert.equal(ctx.agentQueueEffect({ name: 'final-review' }), 'gates');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner-2', replicaBase: 'scanner' }), 'produces');
  assert.equal(ctx.agentQueueEffect({ name: 'x', role: 'reviewer' }), 'gates');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', queueEffect: 'resolves' }), 'resolves', 'explicit field overrides the role default');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', queue_effect: 'gates' }), 'gates', 'snake_case field is read too');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', effect: 'gates' }), 'gates', '/api/status effect field (configured queue_effect) is read first');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', effect: 'unknown' }), 'produces', 'an unknown effect falls back to the role default');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', queueEffect: 'bogus' }), 'produces', 'unknown value falls back');
  assert.equal(ctx.agentQueueEffect({ name: 'mystery' }), '');
});

test('one badge per category: glyph shown, word in tooltip and accessible name', () => {
  const { ctx } = load();
  const cases = [['scanner', 'produces', '▲'], ['adjudicator', 'resolves', '▼'], ['reviewer', 'gates', '◆']];
  for (const [name, effect, glyph] of cases) {
    const html = ctx.queueEffectBadgeHTML({ name });
    assert.match(html, new RegExp(`class="oc-nav-qe qe-${effect}"`));
    assert.match(html, new RegExp(`>${glyph}</span>$`));
    assert.match(html, new RegExp(`title="${effect} — `));
    assert.match(html, new RegExp(`aria-label="${effect}"`));
    assert.equal((html.match(/oc-nav-qe/g) || []).length, 1);
  }
  assert.equal(ctx.queueEffectBadgeHTML({ name: 'mystery' }), '', 'no category, no badge');
});

test('sidebar agent rows render the queue-effect badge, enabled and disabled', () => {
  const { ctx } = load();
  vm.runInContext(`
    var _ocSelectedAgent = null, AGENT_DESCRIPTIONS = {};
    var window = { _drainState: null };
    function agentHeldByMode(a) { return a.offByCadence === true; }
    function agentSessionDown() { return false; }
    function _agentNeedsLogin() { return false; }
    function statusAttr(s) { return s; }
    function agentOffTitle() { return ''; }
    function statusBadgeHTML() { return ''; }
    function modeEmoji() { return ''; }
  `, ctx);
  vm.runInContext(fn('sidebar', '_sidebarRenderAgent'), ctx);
  assert.match(ctx._sidebarRenderAgent({ name: 'scanner', state: 'running', busy: 'idle' }), /data-queue-effect="produces"[^>]*>▲<\/span>/);
  assert.match(ctx._sidebarRenderAgent({ name: 'reviewer', configDisabled: true }), /data-queue-effect="gates"[^>]*>◆<\/span>/);
});

test('each chip filters the agent list', () => {
  const { ctx } = load();
  assert.deepEqual(visible(ctx, AGENTS), AGENTS.map(a => a.name), 'no filter shows every agent');
  const expected = {
    produces: ['scanner', 'strategist'],
    resolves: ['adjudicator', 'ci-maintainer'],
    gates: ['reviewer', 'custom-bot'],
    paused: ['strategist', 'ci-maintainer'],
  };
  for (const [key, names] of Object.entries(expected)) {
    ctx.ocSetAgentQueueEffectFilter(key);
    assert.deepEqual(visible(ctx, AGENTS), names, key);
  }
});

test('chip row: four chips with counts, active chip pressed, clicking it again clears', () => {
  const { ctx, store, chips: chipRow } = load();
  let html = ctx.agentQueueEffectChipsHTML(AGENTS);
  const chips = [...html.matchAll(/data-queue-effect-chip="([a-z]+)"[^>]*>([^<]*)<span class="oc-qe-chip-count">(\d+)</g)]
    .map(m => [m[1], m[2].trim(), Number(m[3])]);
  assert.deepEqual(chips, [
    ['produces', '▲ Producers', 2], ['resolves', '▼ Drainers', 2], ['gates', '◆ Checkers', 2], ['paused', '⏸ Paused', 2],
  ]);
  assert.doesNotMatch(html, /aria-pressed="true"/);

  ctx.ocSetAgentQueueEffectFilter('resolves');
  assert.equal(ctx.sidebarRenders, 1, 'choosing a chip re-renders the sidebar');
  assert.equal(store.get('hive-agent-queue-effect-filter'), 'resolves');
  html = ctx.agentQueueEffectChipsHTML(AGENTS);
  assert.match(html, /class="oc-qe-chip qe-resolves active"[^>]*aria-pressed="true"/);

  ctx.ocSetAgentQueueEffectFilter('resolves');
  assert.equal(store.get('hive-agent-queue-effect-filter'), '');
  assert.equal(visible(ctx, AGENTS).length, AGENTS.length);

  ctx.agentQueueEffectRenderChips(AGENTS);
  assert.match(chipRow.innerHTML, /▲ Producers/);
});

test('saved filter is restored; an invalid saved value is ignored', () => {
  assert.deepEqual(visible(load('gates').ctx, AGENTS), ['reviewer', 'custom-bot']);
  assert.equal(visible(load('nonsense').ctx, AGENTS).length, AGENTS.length);
});

test('Settings → Agents shows the category next to mode and cadence', () => {
  const { ctx } = load();
  vm.runInContext(fn('config-governor', 'govAgentModeCadenceHtml'), ctx);
  const html = ctx.govAgentModeCadenceHtml('adjudicator', { name: 'adjudicator' }, { mode: 'holdgated', cadence: '30m' });
  assert.match(html, /<span class="gov-agent-mode" title="Mode">holdgated<\/span> · <span class="gov-agent-cadence" title="Cadence">30m<\/span> · <span class="gov-agent-qe qe-resolves" data-queue-effect="resolves"[^>]*>▼ resolves<\/span>/);
  assert.match(ctx.govAgentModeCadenceHtml('scanner', 'scanner', null), /—<\/span> · .*—<\/span> · .*▲ produces/);
  assert.match(ctx.govAgentModeCadenceHtml('mystery', {}, null), /gov-agent-qe qe-none/);
  assert.match(ctx.govAgentModeCadenceHtml('bot', { queue_effect: 'gates' }, {}), /◆ gates/);
});
