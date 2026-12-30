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
  assert.equal(ctx.agentQueueEffect({ name: 'scanner' }), 'resolves');
  assert.equal(ctx.agentQueueEffect({ name: 'adjudicator' }), 'resolves');
  assert.equal(ctx.agentQueueEffect({ name: 'final-review' }), 'gates');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner-2', replicaBase: 'scanner' }), 'resolves');
  assert.equal(ctx.agentQueueEffect({ name: 'x', role: 'reviewer' }), 'gates');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', queueEffect: 'resolves' }), 'resolves', 'explicit field overrides the role default');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', queue_effect: 'gates' }), 'gates', 'snake_case field is read too');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', effect: 'gates' }), 'gates', '/api/status effect field (configured queue_effect) is read first');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', effect: 'unknown' }), 'resolves', 'an unknown effect falls back to the role default');
  assert.equal(ctx.agentQueueEffect({ name: 'scanner', queueEffect: 'bogus' }), 'resolves', 'unknown value falls back');
  assert.equal(ctx.agentQueueEffect({ name: 'mystery' }), '');
});

test('one badge per category: glyph shown, word in tooltip and accessible name', () => {
  const { ctx } = load();
  const cases = [['scanner', 'resolves', '▼'], ['strategist', 'produces', '▲'], ['reviewer', 'gates', '◆']];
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
  assert.match(ctx._sidebarRenderAgent({ name: 'scanner', state: 'running', busy: 'idle' }), /data-queue-effect="resolves"[^>]*>▼<\/span>/);
  assert.match(ctx._sidebarRenderAgent({ name: 'reviewer', configDisabled: true }), /data-queue-effect="gates"[^>]*>◆<\/span>/);
});

test('each chip filters the agent list', () => {
  const { ctx } = load();
  assert.deepEqual(visible(ctx, AGENTS), AGENTS.map(a => a.name), 'no filter shows every agent');
  const expected = {
    produces: ['strategist'],
    resolves: ['scanner', 'adjudicator', 'ci-maintainer'],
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
    ['produces', '▲ Producers', 1], ['resolves', '▼ Drainers', 3], ['gates', '◆ Checkers', 2], ['paused', '⏸ Paused', 2],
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
  assert.match(ctx.govAgentModeCadenceHtml('scanner', 'scanner', null), /—<\/span> · .*—<\/span> · .*▼ resolves/);
  assert.match(ctx.govAgentModeCadenceHtml('mystery', {}, null), /gov-agent-qe qe-none/);
  assert.match(ctx.govAgentModeCadenceHtml('bot', { queue_effect: 'gates' }, {}), /◆ gates/);
});

// Drain mode in the roster (hivecommons/hive#26131). The server marks each
// producer the hold is what pauses with pauseSource 'drain'; the chips count
// those apart from manual pauses, and a hive agent row carries the marker.
const DRAIN_UNTIL = '2026-12-22T16:30:00Z';
const DRAINED_AGENTS = [
  { name: 'scanner', state: 'running', busy: 'idle' },
  { name: 'reviewer', state: 'running', busy: 'idle' },
  // Two producers Drain mode is holding: their cadence is a pause, so
  // offByCadence is true too, and they must not be counted as manual.
  { name: 'strategist', state: 'running', busy: 'idle', offByCadence: true, pauseSource: 'drain', pauseUntil: DRAIN_UNTIL },
  { name: 'quality', state: 'running', busy: 'idle', offByCadence: true, pauseSource: 'drain', pauseUntil: DRAIN_UNTIL },
  // A producer the operator paused by hand before the hold: no mark.
  { name: 'telemetry', state: 'running', busy: 'idle', paused: true },
  // A drainer paused by hand.
  { name: 'ci-maintainer', state: 'running', busy: 'idle', paused: true },
];
const DRAINED_CLANKERS = [
  { login: 'octocat', role: 'sec-check', pauseSource: 'drain', pauseUntil: DRAIN_UNTIL },
  { login: 'octocat', role: 'redteam', pauseSource: 'drain', pauseUntil: DRAIN_UNTIL },
  { login: 'octocat', role: 'redteam', pauseSource: 'drain', pauseUntil: DRAIN_UNTIL },
  { login: 'octocat', role: 'scanner' },
];

function chipHTML(html, key) {
  const found = html.match(new RegExp('<button[^>]*data-queue-effect-chip="' + key + '"[\\s\\S]*?</button>'));
  assert.ok(found, key + ' chip');
  return found[0];
}

test('drain: the Paused chip counts drained producers apart from manual pauses', () => {
  const { ctx } = load();
  const html = ctx.agentQueueEffectChipsHTML(DRAINED_AGENTS, DRAINED_CLANKERS);
  const paused = chipHTML(html, 'paused');
  // 2 manual (telemetry, ci-maintainer) + 5 by drain (2 hive agents, 3 Clanker rows).
  assert.match(paused, /<span class="oc-qe-chip-count">2 \+ 5 by drain<\/span>/);
  assert.match(paused, /data-drain-paused="5"/);
  assert.match(paused, /data-manual-paused="2"/);
});

test('drain: the Producers chip shows its producers as paused; Drainers and Checkers do not', () => {
  const { ctx } = load();
  const html = ctx.agentQueueEffectChipsHTML(DRAINED_AGENTS, DRAINED_CLANKERS);
  const producers = chipHTML(html, 'produces');
  assert.match(producers, /class="oc-qe-chip qe-produces drain-paused"/);
  assert.match(producers, /<span class="oc-qe-chip-drain">⏸ 5 paused<\/span>/);
  // The category count itself is unchanged: three hive producers.
  assert.match(producers, /<span class="oc-qe-chip-count">3<\/span>/);
  for (const key of ['resolves', 'gates']) {
    const chip = chipHTML(html, key);
    assert.doesNotMatch(chip, /drain-paused/, key);
    assert.doesNotMatch(chip, /oc-qe-chip-drain/, key);
  }
});

test('drain: with no drain marks the chips are exactly what they were', () => {
  const { ctx } = load();
  const released = DRAINED_AGENTS.map(a => ({ ...a, pauseSource: undefined, pauseUntil: undefined, offByCadence: false }));
  const html = ctx.agentQueueEffectChipsHTML(released, DRAINED_CLANKERS.map(c => ({ login: c.login, role: c.role })));
  assert.doesNotMatch(html, /by drain|drain-paused|oc-qe-chip-drain|data-drain-paused|Drain mode/, 'no drain count, class or attribute once the marks are gone');
  // The manual pauses that existed before the hold are still counted.
  assert.match(chipHTML(html, 'paused'), /<span class="oc-qe-chip-count">2<\/span>/);
});

test('drain: the Paused filter shows drained producers and manual pauses, and nothing else', () => {
  const { ctx } = load();
  ctx.ocSetAgentQueueEffectFilter('paused');
  assert.deepEqual(visible(ctx, DRAINED_AGENTS), ['strategist', 'quality', 'telemetry', 'ci-maintainer']);
});

test('drain: the row marker says paused by drain, until when and why, and is absent without the mark', () => {
  const { ctx } = load();
  vm.runInContext(`
    var window = { _lastStatus: { governor: { producer_hold: { engaged: true, reason: 'backlog <400>' } } }, _drainState: null };
    function formatDashboardDateTime(d, opts, iso) { return opts.hour === '2-digit' && opts.minute === '2-digit' && !opts.month ? 'HH:MM' : 'WRONG'; }
  `, ctx);
  const marker = ctx.drainPauseMarkerHTML(DRAINED_AGENTS[2]);
  assert.match(marker, /data-pause-source="drain"/);
  assert.ok(marker.includes('⏸'), 'pause glyph');
  // Time of day only, and the reason escaped.
  assert.ok(marker.includes('paused by drain until HH:MM (backlog &lt;400&gt;)'), marker);

  assert.equal(ctx.drainPauseMarkerHTML(DRAINED_AGENTS[4]), '', 'a manual pause gets no drain marker');
  assert.equal(ctx.drainPauseMarkerHTML(DRAINED_AGENTS[0]), '', 'a drainer gets no drain marker');
  assert.equal(ctx.drainPauseMarkerHTML(null), '');

  // No deadline, no reason, and the reason falls back to the Drain control's state.
  vm.runInContext(`window = { _lastStatus: null, _drainState: { engaged: true, reason: 'from control' } };`, ctx);
  assert.equal(ctx.drainPauseLabel({ pauseSource: 'drain' }), 'paused by drain until turned off (from control)');
  vm.runInContext(`window = { _lastStatus: null, _drainState: { engaged: false, reason: 'stale' } };`, ctx);
  assert.equal(ctx.drainPauseLabel({ pauseSource: 'drain', pauseUntil: 'not-a-date' }), 'paused by drain until not-a-date',
    'the old reason of a released control is not shown');
});

test('drain: a hive producer row renders the marker and loses it when the mark clears', () => {
  const { ctx } = load();
  const sidebarSource = source('sidebar');
  const start = sidebarSource.indexOf('function _sidebarRenderAgent(a) {');
  const end = sidebarSource.indexOf('\n    }\n', start);
  assert.ok(start !== -1 && end !== -1, '_sidebarRenderAgent');
  vm.runInContext(`
    var window = { _lastStatus: null, _drainState: null };
    var _ocSelectedAgent = '';
    var AGENT_DESCRIPTIONS = {};
    function formatDashboardDateTime() { return '16:30'; }
    function agentHeldByMode(a) { return a.offByCadence === true; }
    function agentSessionDown() { return false; }
    function _agentNeedsLogin() { return false; }
    function statusAttr(s) { return s; }
    function agentOffTitle() { return 'off'; }
    function statusBadgeHTML() { return ''; }
    function modeEmoji() { return ''; }
  `, ctx);
  vm.runInContext(sidebarSource.slice(start, end + 6), ctx);

  const held = ctx._sidebarRenderAgent(DRAINED_AGENTS[2]);
  assert.match(held, /class="oc-nav-item drain-paused" data-agent-nav="strategist"/);
  assert.match(held, /data-pause-source="drain"/);
  assert.ok(held.includes('paused by drain until 16:30'), held);

  // The same agent on the next status frame, after Drain mode ended.
  const resumed = ctx._sidebarRenderAgent({ name: 'strategist', state: 'running', busy: 'idle' });
  assert.doesNotMatch(resumed, /drain/, 'no marker, class or wording once the mark is gone');

  // A producer paused by hand is not drawn as drained, during or after.
  const manual = ctx._sidebarRenderAgent(DRAINED_AGENTS[4]);
  assert.doesNotMatch(manual, /drain/);
  assert.match(manual, /oc-agent-dot paused/);
});

// guide and operations are producers (hivecommons/hive#26131); the client's
// fallback table agrees with the server's, and brainstorm has no class.
test('drain: guide and operations default to producers; brainstorm has no class', () => {
  const { ctx } = load();
  assert.equal(ctx.agentQueueEffect({ name: 'guide' }), 'produces');
  assert.equal(ctx.agentQueueEffect({ name: 'operations' }), 'produces');
  assert.equal(ctx.agentQueueEffect({ name: 'x', role: 'guide' }), 'produces');
  assert.equal(ctx.agentQueueEffect({ name: 'architect' }), 'produces');
  assert.equal(ctx.agentQueueEffect({ name: 'brainstorm' }), '');
  // An exempt agent arrives without the mark, so it gets no marker even
  // when the server classes it a producer.
  assert.equal(ctx.drainPauseMarkerHTML({ name: 'brainstorm', effect: 'produces' }), '');
});

// dedupe and adjudicator are drain class (hivecommons/hive#26131): they count
// under Drainers, and Drain mode never marks them.
test('drain: dedupe and adjudicator are Drainers and carry no drain marker', () => {
  const { ctx } = load();
  assert.equal(ctx.agentQueueEffect({ name: 'dedupe' }), 'resolves');
  assert.equal(ctx.agentQueueEffect({ name: 'adjudicator' }), 'resolves');
  // The packs run the adjudicator with role reviewer; its name still decides.
  assert.equal(ctx.agentQueueEffect({ name: 'adjudicator', role: 'reviewer', effect: 'resolves' }), 'resolves');
  const agents = [
    { name: 'dedupe', state: 'running', busy: 'idle', effect: 'resolves' },
    { name: 'adjudicator', state: 'running', busy: 'idle', effect: 'resolves' },
    { name: 'quality', state: 'running', busy: 'idle', effect: 'produces', offByCadence: true, pauseSource: 'drain' },
  ];
  const html = ctx.agentQueueEffectChipsHTML(agents, [{ login: 'octocat', role: 'dedupe' }]);
  assert.match(chipHTML(html, 'resolves'), /<span class="oc-qe-chip-count">2<\/span>/);
  assert.doesNotMatch(chipHTML(html, 'resolves'), /drain-paused|oc-qe-chip-drain/);
  assert.match(chipHTML(html, 'paused'), /<span class="oc-qe-chip-count">0 \+ 1 by drain<\/span>/);
  assert.equal(ctx.drainPauseMarkerHTML(agents[0]), '');
  assert.equal(ctx.drainPauseMarkerHTML(agents[1]), '');
  ctx.ocSetAgentQueueEffectFilter('resolves');
  assert.deepEqual(visible(ctx, agents), ['dedupe', 'adjudicator']);
});

// redteam is a producer, not a consumer: it counts under Producers and never
// under Drainers, by the fallback table and by the server's field alike.
test('drain: redteam is a Producer and never a Drainer', () => {
  const { ctx } = load();
  assert.equal(ctx.agentQueueEffect({ name: 'redteam' }), 'produces');
  assert.equal(ctx.agentQueueEffect({ name: 'x', role: 'redteam' }), 'produces');
  const agents = [{ name: 'redteam', state: 'running', busy: 'idle' }, { name: 'scanner', state: 'running', busy: 'idle' }];
  const html = ctx.agentQueueEffectChipsHTML(agents, []);
  assert.match(chipHTML(html, 'produces'), /<span class="oc-qe-chip-count">1<\/span>/);
  assert.match(chipHTML(html, 'resolves'), /<span class="oc-qe-chip-count">1<\/span>/);
  ctx.ocSetAgentQueueEffectFilter('resolves');
  assert.deepEqual(visible(ctx, agents), ['scanner']);
});

// ── Governor cadence of a Clanker-run role (hivecommons/hive#26195) ─────────
// The server decides the cadence per role (status.clankerRoleCadences); the
// roster only words it. These are the server's own entries.
const ROLE_CADENCES = [
  { role: 'quality', mode: 'busy', queue_effect: 'produces', enforced: true, cadence: '30m', source: 'mode_cadence', paused: false, due: false,
    refusal: 'governor_cadence', reason: 'the governor cadence for role quality in busy mode is 30m', next_allowed_at: '2026-12-22T15:30:00Z',
    last_turn: { turn_id: 'quality-1', by: 'octocat', started_at: '2026-12-22T15:00:00Z', finished_at: '2026-12-22T15:12:00Z', status: 'ok', issues_filed: 2, issues_verified: 2, reported: true } },
  { role: 'strategist', mode: 'surge', queue_effect: 'produces', enforced: true, cadence: 'pause', source: 'mode_policy', paused: true, due: false,
    refusal: 'governor_paused', reason: 'the governor pauses role strategist in surge mode' },
  { role: 'telemetry', mode: 'busy', queue_effect: 'produces', enforced: true, cadence: '1h', source: 'mode_policy', paused: false, due: true,
    last_turn: { turn_id: 'telemetry-1', started_at: '2026-12-22T13:00:00Z', status: 'running', issues_filed: 0, reported: false } },
  { role: 'scanner', mode: 'busy', queue_effect: 'resolves', enforced: false, cadence: '15m', source: 'idle_cadence', paused: false, due: true },
  { role: 'outreach', mode: 'busy', queue_effect: 'produces', enforced: true, cadence: '', source: 'unset', paused: false, due: true },
  { role: 'redteam', mode: 'busy', enforced: true, cadence: 'sometimes', source: 'mode_cadence', due: false, refusal: 'governor_cadence_invalid' },
];

function loadCadence() {
  const loaded = load();
  vm.runInContext(`function formatDashboardDateTime(d, opts, iso) { return opts.hour === '2-digit' && opts.minute === '2-digit' && !opts.month ? 'HH:MM<' + iso + '>' : 'WRONG'; }`, loaded.ctx);
  return loaded.ctx;
}

test('cadence: a role is found by name, case-insensitively, and absent otherwise', () => {
  const ctx = loadCadence();
  assert.equal(ctx.roleCadenceFor(ROLE_CADENCES, 'Quality').role, 'quality');
  assert.equal(ctx.roleCadenceFor(ROLE_CADENCES, 'nonesuch'), null);
  assert.equal(ctx.roleCadenceFor(ROLE_CADENCES, ''), null);
  assert.equal(ctx.roleCadenceFor(undefined, 'quality'), null, 'an older hive sends no list');
  assert.equal(ctx.roleCadenceFor([null, { role: 'quality' }], 'quality').role, 'quality');
});

test('cadence: each decision reads as its own state and sentence', () => {
  const ctx = loadCadence();
  const by = role => ctx.roleCadenceFor(ROLE_CADENCES, role);
  const cases = [
    ['quality', 'waiting', '30m (busy mode) · next HH:MM<2026-12-22T15:30:00Z>'],
    ['strategist', 'paused', 'paused by governor (surge mode)'],
    ['telemetry', 'due', '1h (busy mode) · due now'],
    ['scanner', 'info', '15m (busy mode) · not enforced'],
    ['outreach', '', ''],
    ['redteam', 'invalid', 'governor cadence invalid (busy mode)'],
  ];
  for (const [role, state, label] of cases) {
    assert.equal(ctx.roleCadenceState(by(role)), state, role + ' state');
    assert.equal(ctx.roleCadenceLabel(by(role)), label, role + ' label');
  }
  assert.equal(ctx.roleCadenceState(null), '');
  assert.equal(ctx.roleCadenceState({ role: 'x' }), '', 'an entry with no mode is not drawn');
  assert.equal(ctx.roleCadenceState({ mode: 'busy', enforced: false, cadence: '' }), '', 'an unenforced role with no cadence has nothing to show');
  assert.equal(ctx.roleCadenceLabel({ mode: 'busy', enforced: true, cadence: '30m', refusal: 'governor_cadence' }), '30m (busy mode) · next turn pending',
    'a wait with no time still says it is waiting');
  // The cadence lane's own minimum: a wait even with no cadence, or one not enforced.
  for (const over of [{ enforced: true, cadence: '' }, { enforced: true, cadence: 'continuous' }, { enforced: false, cadence: '2h' }]) {
    const held = { mode: 'idle', refusal: 'cadence_lane_min_interval', next_allowed_at: '2026-12-22T15:30:00Z', ...over };
    assert.equal(ctx.roleCadenceState(held), 'waiting');
    assert.equal(ctx.roleCadenceLabel(held), 'lane minimum · next HH:MM<2026-12-22T15:30:00Z>');
  }
});

test('cadence: the marker carries the state, the wait reason and a hover with the last turn', () => {
  const ctx = loadCadence();
  const waiting = ctx.roleCadenceMarkerHTML(ctx.roleCadenceFor(ROLE_CADENCES, 'quality'));
  assert.match(waiting, /class="oc-nav-role-cadence rc-waiting"/);
  assert.match(waiting, /data-role-cadence="waiting"/);
  assert.match(waiting, /data-cadence-wait="governor_cadence"/);
  assert.ok(waiting.includes('⏳'), 'waiting glyph');
  assert.ok(waiting.includes('30m (busy mode) · next HH:MM&lt;2026-12-22T15:30:00Z&gt;'), waiting);

  const paused = ctx.roleCadenceMarkerHTML(ctx.roleCadenceFor(ROLE_CADENCES, 'strategist'));
  assert.match(paused, /rc-paused/);
  assert.match(paused, /data-cadence-wait="governor_paused"/);
  assert.ok(paused.includes('⏸'), 'pause glyph');

  const due = ctx.roleCadenceMarkerHTML(ctx.roleCadenceFor(ROLE_CADENCES, 'telemetry'));
  assert.match(due, /rc-due/);
  assert.doesNotMatch(due, /data-cadence-wait/, 'a due role is not waiting on anything');
  assert.match(ctx.roleCadenceMarkerHTML(ctx.roleCadenceFor(ROLE_CADENCES, 'redteam')), /rc-invalid/);
  assert.match(ctx.roleCadenceMarkerHTML(ctx.roleCadenceFor(ROLE_CADENCES, 'scanner')), /rc-info/);

  assert.equal(ctx.roleCadenceMarkerHTML(ctx.roleCadenceFor(ROLE_CADENCES, 'outreach')), '', 'no cadence, no marker');
  assert.equal(ctx.roleCadenceMarkerHTML(null), '');

  const tip = ctx.roleCadenceTip(ctx.roleCadenceFor(ROLE_CADENCES, 'quality'));
  assert.deepEqual(tip.split('\n'), [
    'Governor mode: busy',
    'Cadence: 30m (mode_cadence)',
    'Last turn: started HH:MM<2026-12-22T15:00:00Z>, finished HH:MM<2026-12-22T15:12:00Z>, ok, 2 issues filed, by octocat',
    'Next allowed: HH:MM<2026-12-22T15:30:00Z>',
    'Waiting: the governor cadence for role quality in busy mode is 30m',
  ]);
  const running = ctx.roleCadenceTip(ctx.roleCadenceFor(ROLE_CADENCES, 'telemetry'));
  assert.ok(running.includes('Last turn: started HH:MM<2026-12-22T13:00:00Z>, running (allowed by the hive; the worker did not report it)'), running);
  assert.doesNotMatch(running, /issues filed|Next allowed|Waiting/, 'a running turn has no outcome and a due role no wait');
  const unenforced = ctx.roleCadenceTip(ctx.roleCadenceFor(ROLE_CADENCES, 'scanner'));
  assert.ok(unenforced.includes('Cadence: 15m (idle_cadence) - not enforced for this class'), unenforced);
  assert.ok(unenforced.includes('Last turn: none recorded'), unenforced);
  assert.ok(ctx.roleCadenceTip(ctx.roleCadenceFor(ROLE_CADENCES, 'outreach')).includes('Cadence: none set (unset)'));
  assert.equal(ctx.roleCadenceTip(null), '');
  assert.equal(ctx.roleCadenceTimeText(''), '');
  assert.equal(ctx.roleCadenceTimeText('not-a-date'), 'not-a-date');
});

test('last turn: says when it ended and what it came to, from what the hive stores', () => {
  const ctx = loadCadence();
  const text = (turn, effect) => ctx.roleLastTurnText({ queue_effect: effect || 'produces', last_finished_turn: { finished_at: 'T', transport: 'one_shot', ...turn } })
    .replace(/HH:MM<[^>]*>|^last turn T/, 'last turn').replace('last turn last turn', 'last turn');
  assert.equal(text({ status: 'ok', issues_filed: 1 }), 'last turn: filed 1 issue');
  assert.equal(text({ status: 'filed', issues_filed: 3 }), 'last turn: filed 3 issues');
  assert.equal(text({ status: 'ok', issues_filed: 0 }), 'last turn: filed nothing');
  assert.equal(text({ status: 'no_work_needed', transport: 'lane', reason: 'all covered' }), 'last turn: filed nothing (no work needed): all covered');
  assert.equal(text({ status: 'turn_timeout', issues_filed: 1 }), 'last turn: filed 1 issue (turn timeout)');
  assert.equal(text({ status: 'ok', transport: 'relay' }), 'last turn: finished', 'a relay task reports no issue count');
  assert.equal(text({ status: 'completed', transport: 'lane' }, 'resolves'), 'last turn: finished', 'a drainer is not expected to file');
  assert.equal(ctx.roleLastTurnText(null), '');
  assert.equal(ctx.roleLastTurnText({ last_finished_turn: { started_at: 'T' } }), '');
  assert.equal(ctx.roleLastTurnHTML({}), '');
  assert.match(ctx.roleLastTurnHTML({ last_finished_turn: { finished_at: '2026-12-22T15:12:00Z', reason: '<b>' } }), /oc-nav-role-last-turn" title="last turn HH:MM&lt;2026-12-22T15:12:00Z&gt;: finished: &lt;b&gt;"/);

  const tip = turnId => ctx.roleCadenceTip({ mode: 'busy', queue_effect: 'produces', last_turn: { turn_id: 'b', started_at: 'T', status: 'running' },
    last_finished_turn: { turn_id: turnId, finished_at: '2026-12-22T15:12:00Z', status: 'ok', issues_filed: 1 } });
  assert.ok(tip('a').includes('\nLast turn HH:MM<2026-12-22T15:12:00Z>: filed 1 issue'), 'the turn before the running one is named');
  assert.doesNotMatch(tip('b'), /filed 1 issue/, 'the same turn is not told twice');
});
