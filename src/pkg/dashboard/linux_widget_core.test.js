// Linux desktop widgets (#23679): the shared logic core every KDE Plasma and
// GNOME Shell widget renders from. It is loaded from the embedded copy
// (linuxwidget/assets/shared/hive-widget-core.js) as plain script,
// exactly the unwrapped file the hive wraps for each desktop. The fixture pass (every
// built-in skin and the panel responses recorded from the real handlers) is
// driven by linux_widget_core_node_test.go through HIVE_LINUX_WIDGET_FIXTURES;
// a plain `node --test` run skips it.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const corePath = path.join(__dirname, 'linuxwidget', 'assets', 'shared', 'hive-widget-core.js');
const source = fs.readFileSync(corePath, 'utf8');
// Run in this realm (not a fresh vm context) so the core's arrays and objects
// compare structurally with the test's own.
const Core = vm.runInThisContext(source + '\n;HiveWidgetCore', { filename: corePath });

const SLOTS = ['background', 'surface', 'text', 'muted', 'border', 'ok', 'warn', 'error', 'info', 'accent'];
const QML_COLOR = /^#[0-9a-f]{8}$/;
const CSS_COLOR = /^(#[0-9a-f]{6}|rgba\(\d{1,3}, \d{1,3}, \d{1,3}, (0|1|0?\.\d+)\))$/;

const P = {
  summary: '/api/widget/summary',
  activity: '/api/widget/activity',
  detail: '/api/widget/activity-detail',
  contributors: '/api/widget/contributors',
  cost: '/api/widget/cost',
  customers: '/api/widget/customers',
  governor: '/api/widget/governor',
};

function ok(data) { return { code: 200, data }; }
function blocks(card, type) { return card.blocks.filter((b) => b.type === type); }
function texts(card) { return JSON.stringify(card.blocks); }

function assertPalette(pal, dialect, label) {
  const re = dialect === 'qml' ? QML_COLOR : CSS_COLOR;
  for (const slot of SLOTS.concat(['track'])) {
    assert.equal(typeof pal[slot], 'string', `${label}: ${slot} is a string`);
    assert.match(pal[slot], re, `${label}: ${slot} = ${pal[slot]} is a ${dialect} colour`);
  }
  assert.ok(pal.radius > 0, `${label}: radius is positive`);
  assert.ok(pal.font && pal.font.indexOf(',') === -1, `${label}: font is one family`);
}

// Seeded panel responses, shaped like the Go handlers' JSON.
const SEED = {
  [P.summary]: {
    hiveId: 'hive-1',
    history: [],
    agents: [{ name: 'scanner', state: 'running' }, { name: 'reviewer', state: 'idle' }, { name: 'fixer', state: 'paused' }],
    yourTurn: { issues: 4, prs: 2, root_issues: 3, root_prs: 1, root_cause_count: 4 },
    yourTurnHistory: [],
  },
  [P.governor]: {
    available: true, active: true, mode: 'busy', nextKick: '3m', breakerEngaged: false, breakerAgents: [],
    issues: 12, prs: 5, backlogIssues: 9, backlogPRs: 4, needsHuman: 2,
    budget: { pctUsed: 62.4, projectedPct: 91, hoursRemaining: 40, exhausted: false },
    hold: { issues: 1, prs: 1, total: 2 },
    suppressedLanes: ['fix', 'docs'], lanePauseReasons: {}, laneQueueDepths: {}, coveredLanes: {},
    usage: [{ provider: 'claude', pctLeft: 80 }, { provider: 'codex', pctLeft: 20 }, { provider: 'gemini', pctLeft: 5 }],
  },
  [P.activity]: {
    available: true, windowHours: 24, runsKnown: true, prsOpened: 7, issuesCreated: 3, merged: 5, closed: 1, bucketSeconds: 3600,
    sparkline: [0, 1, 4, 2], recentRuns: [{ title: 'fix: a very long run title that will be clipped somewhere', stage: 'review', outcome: 'merged' }, { repo: 'hive', stage: 'build' }],
  },
  [P.detail]: {
    available: true, lanes: [{ number: 0, name: 'triage' }, { number: 1, name: 'build' }, { number: 2, name: 'review' }],
    backlog: 13, backlogIssues: 9, backlogPRs: 4, needsHuman: 1, onHold: 0, moving: 3, total: 25, truncated: true,
    items: [
      { number: 12, kind: 'issue', title: 'Linux widgets', stage: 1, lane: 1, laneName: 'build', ageSeconds: 7200, needsHuman: true, needsHumanReason: 'decide' },
      { number: 13, kind: 'pr', title: '', stage: 2, lane: 2, laneName: 'review', ageSeconds: 30, needsHuman: false },
    ],
  },
  [P.contributors]: {
    available: true, registered: 10, online: 3, active: 4, abandoned: 1, totalPrs: 40,
    top: [{ login: 'alice', prs: 20, trustTier: 'trusted' }, { login: 'bob', prs: 5, trustTier: 'newcomer' }],
  },
  [P.cost]: {
    available: true, totalUsd: 1234.5, hourUsd: 1.234, dayUsd: 22, weekUsd: 150, monthUsd: 600, windowsPriced: true,
    budgetPctUsed: 88, projectedPct: 104, hoursRemaining: 12.4, tokenInput: 1, tokenOutput: 2, windowHours: 24,
    sparkline: [{ t: 1, usd: 10 }, { t: 2, usd: 10.5 }, { t: 3, usd: 11 }],
    usage: [{ provider: 'claude', pctLeft: 50 }, { provider: 'codex', pctLeft: 25 }, { provider: 'gemini', pctLeft: 10 }, { provider: 'x', pctLeft: 99 }, { provider: 'y', pctLeft: 1 }],
  },
  [P.customers]: {
    derived: true, total: 42, new7d: 3, new30d: 9, previous30d: 6, growthPct: 50, active7d: 12, active30d: 30,
    byTag: {}, satisfaction: { satisfied: 20, neutral: 10, at_risk: 2 }, pendingSuggestions: 0, sparkline: [1, 2, 3],
  },
};

function seeded(widget) {
  const out = {};
  for (const p of Core.dataPaths(widget)) out[p] = ok(SEED[p]);
  return out;
}

test('the card heading carries the hive label in both dialects', () => {
  for (const id of Core.WIDGET_IDS) {
    for (const dialect of ['css', 'qml']) {
      const card = Core.card(id, seeded(id), null, true, dialect, ' knuckle ');
      assert.equal(card.label, 'knuckle');
      assert.equal(card.heading, card.title + ' \u00b7 knuckle');
      const bare = Core.card(id, seeded(id), null, true, dialect);
      assert.equal(bare.label, '');
      assert.equal(bare.heading, bare.title);
    }
  }
});

test('the widget list and polled paths match the macOS set', () => {
  assert.deepEqual(Array.from(Core.WIDGET_IDS), ['hive-status', 'activity', 'activity-detail', 'contributors', 'cost', 'customers', 'governor']);
  assert.deepEqual(Array.from(Core.dataPaths('hive-status')), [P.summary, P.governor]);
  assert.deepEqual(Array.from(Core.dataPaths('cost')), [P.cost]);
  assert.equal(Core.dataPaths('bogus').length, 0);
  for (const id of Core.WIDGET_IDS) {
    for (const p of Core.dataPaths(id)) assert.ok(Object.values(P).includes(p), `${id} polls only widget paths`);
  }
  // The 10-minute cache is gone on purpose: the staleness bound is now one
  // minute, and a changed digest refreshes immediately (skinDue below).
  assert.equal(Core.SKIN_REFRESH_MS, 60000);
});

test('a changed skin digest refreshes on the next poll, the TTL is the fallback', () => {
  const cached = 'sha256:aaaa';
  const live = 'sha256:bbbb';
  const now = 1_000_000;
  // Nothing cached yet: read it.
  assert.equal(Core.skinDue(now, 0, '', '', 'follow'), true);
  // Following the hive and the hive reports another digest: immediate.
  assert.equal(Core.skinDue(now + 1000, now, live, cached, 'follow'), true);
  // Following, unchanged digest, inside the TTL: keep the cached palette.
  assert.equal(Core.skinDue(now + 59_000, now, cached, cached, 'follow'), false);
  // The TTL is the staleness bound even when the digest matches or is absent.
  assert.equal(Core.skinDue(now + 60_000, now, cached, cached, 'follow'), true);
  assert.equal(Core.skinDue(now + 60_000, now, '', cached, 'follow'), true);
  // The same immediate path when the mode is unset (the default is follow).
  assert.equal(Core.skinDue(now + 1000, now, live, cached, ''), true);
  // A pinned skin is never compared against the hive's digest.
  assert.equal(Core.skinDue(now + 1000, now, live, cached, 'hive/nord@1.0.0'), false);
  assert.equal(Core.skinDue(now + 60_000, now, live, cached, 'hive/nord@1.0.0'), true);
});

test('skinDigest reads the cached response digest, tolerating an absent spec', () => {
  assert.equal(Core.skinDigest({ digest: 'sha256:cccc' }), 'sha256:cccc');
  assert.equal(Core.skinDigest(null), '');
  assert.equal(Core.skinDigest({}), '');
  assert.equal(Core.skinDigest({ digest: 7 }), '');
});

test('skinPath follows or pins, per target', () => {
  assert.equal(Core.skinPath('kde', 'follow'), '/api/widget/skin?target=kde');
  assert.equal(Core.skinPath('gnome', 'hive/nord@1.0.0'), '/api/widget/skin?target=gnome&skin=hive%2Fnord%401.0.0');
});

test('no skin gives the plain palette in both dialects', () => {
  for (const dialect of ['qml', 'css']) {
    for (const dark of [true, false]) {
      const pal = Core.palette(null, dark, dialect);
      assertPalette(pal, dialect, `plain ${dialect}`);
      assert.equal(pal.skin, '');
    }
  }
  const css = Core.palette(null, true, 'css');
  assert.equal(css.text, '#e2e8f0');
  assert.equal(css.background, 'rgba(15, 15, 25, 0.88)');
  assert.equal(Core.palette(null, true, 'qml').background, '#e00f0f19');
});

test('unusable slots fall back per slot and the mode follows preferDark', () => {
  const spec = { skin: 'x', dark: { text: '#ffffff', background: 'var(--surface-0)', ok: 'linear-gradient(red, blue)' }, light: { text: '#000' }, radius: 0, fonts: { mono: "'JetBrains Mono', monospace" } };
  const dark = Core.palette(spec, true, 'css');
  assert.equal(dark.text, '#ffffff');
  assert.equal(dark.background, Core.palette(null, true, 'css').background);
  assert.equal(dark.ok, '#3fb950');
  assert.equal(dark.radius, 12);
  assert.equal(dark.font, 'JetBrains Mono');
  assert.equal(Core.palette(spec, false, 'css').text, '#000000');
});

test('colour parsing covers the forms skins use', () => {
  assert.deepEqual({ ...Core.parseColor('#abc') }, { r: 170, g: 187, b: 204, a: 1 });
  assert.equal(Core.parseColor('#11223380').a.toFixed(2), '0.50');
  assert.equal(Core.parseColor('rgb(1 2 3 / 50%)').a, 0.5);
  assert.equal(Core.parseColor('rgba(255,255,255,0.04)').a, 0.04);
  assert.equal(Core.parseColor('color-mix(in srgb, red, blue)'), null);
  assert.equal(Core.fmt.qmlColor(Core.parseColor('rgba(255, 0, 0, 0.5)')), '#80ff0000');
});

test('an unreachable hive, a refused key and other errors give a plain no-data card', () => {
  const skinSpec = { dark: { text: '#123456', background: '#000000' }, light: {}, radius: 6 };
  for (const id of Core.WIDGET_IDS) {
    const unreachable = Core.card(id, {}, skinSpec, true, 'css');
    assert.equal(unreachable.state, 'offline');
    assert.equal(unreachable.online, false);
    assert.equal(unreachable.palette.text, '#e2e8f0', `${id}: offline uses the plain palette`);
    assert.match(texts(unreachable), /no data/);
    assert.match(texts(unreachable), /could not be reached/);
    assert.equal(unreachable.compact.text, 'no data');

    for (const code of [401, 403]) {
      const results = {};
      results[Core.dataPaths(id)[0]] = { code, data: null };
      const refused = Core.card(id, results, skinSpec, true, 'qml');
      assert.equal(refused.state, 'refused');
      assert.equal(refused.palette.text, Core.palette(null, true, 'qml').text);
      assert.match(texts(refused), new RegExp(`HTTP ${code}`));
      assert.match(texts(refused), /Re-export this widget from the dashboard \(Linux widgets\)/);
      assert.doesNotMatch(texts(refused), /edit|WIDGET_TOKEN|this file/i, 'never asks the owner to edit a file');
    }

    const results = {};
    results[Core.dataPaths(id)[0]] = { code: 500, data: null };
    const failed = Core.card(id, results, skinSpec, true, 'css');
    assert.equal(failed.state, 'offline');
    assert.match(texts(failed), /HTTP 500/);
  }
  assert.equal(Core.view.offline(0).headline, 'no data');
  assert.equal(Core.view.refused(401).kind, 'refused');
});

test('available:false and customers without derived are no data', () => {
  for (const [id, data] of [['activity', { available: false }], ['cost', { available: false }], ['governor', { available: false }], ['customers', { derived: false, total: 3 }], ['contributors', { available: false }], ['activity-detail', { available: false }]]) {
    const results = {};
    results[Core.dataPaths(id)[0]] = ok(data);
    const card = Core.card(id, results, null, true, 'css');
    assert.equal(card.online, false, `${id} is offline`);
    assert.deepEqual(card.blocks.map((b) => b.text), ['no data']);
  }
});

test('every widget renders its seeded readouts in both dialects', () => {
  for (const dialect of ['qml', 'css']) {
    for (const id of Core.WIDGET_IDS) {
      const card = Core.card(id, seeded(id), null, true, dialect);
      assert.equal(card.online, true, `${id} online`);
      assert.equal(card.state, 'ok');
      assert.ok(card.blocks.length > 0, `${id} has blocks`);
      assertPalette(card.palette, dialect, id);
      assert.ok(card.compact.text, `${id} has a compact headline`);
    }
  }
});

test('cost: total, windows, budget bar and at most four usage gauges coloured by % left', () => {
  const card = Core.card('cost', seeded('cost'), null, true, 'css');
  const C = card.palette;
  assert.equal(blocks(card, 'big')[0].text, '$1.2k');
  const rows = blocks(card, 'row').map((r) => [r.label, r.value]);
  assert.deepEqual(rows, [['this hour', '$1.23'], ['today', '$22'], ['this week', '$150']]);
  const bar = blocks(card, 'bar')[0];
  assert.equal(bar.color, C.error, '88% used is past the warn line');
  assert.deepEqual(Array.from(bar.labels), ['88% budget', 'proj 104%', '12h left']);
  const gauges = blocks(card, 'gauges')[0].items;
  assert.equal(gauges.length, 4);
  assert.deepEqual(gauges.map((g) => g.label), ['50', '25', '10', '99']);
  assert.deepEqual(gauges.map((g) => g.color), [C.ok, C.warn, C.error, C.ok]);
  assert.equal(gauges[0].startDeg, 135);
  assert.equal(gauges[0].sweepDeg, 270);
  assert.equal(gauges[0].valueDeg, 135);
  const spark = blocks(card, 'spark')[0].points;
  assert.deepEqual(Array.from(spark[0]), [0, 1]);
  assert.deepEqual(Array.from(spark[2]), [1, 0]);

  const noUsage = seeded('cost');
  noUsage[P.cost] = ok({ ...SEED[P.cost], usage: [] });
  assert.equal(blocks(Core.card('cost', noUsage, null, true, 'css'), 'gauges').length, 0);
});

test('governor: status, BP split with need-you, queue, budget, gauges and paused lanes', () => {
  const card = Core.card('governor', seeded('governor'), null, true, 'css');
  const C = card.palette;
  const status = blocks(card, 'status')[0];
  assert.equal(status.text, 'ACTIVE');
  assert.equal(status.color, C.warn, 'busy mode is warn');
  assert.equal(card.compact.text, 'BUSY');
  const rows = Object.fromEntries(blocks(card, 'row').map((r) => [r.label, r.value]));
  assert.equal(rows.BP, '9/4 · 2 need you');
  assert.equal(rows.queue, '12 issues · 5 PRs');
  assert.equal(rows.hold, '2');
  assert.equal(rows['next kick'], '3m');
  assert.equal(blocks(card, 'gauges')[0].items.length, 3);
  assert.match(texts(card), /PAUSED LANES/);
  assert.match(texts(card), /"fix"/);

  // An older hive without the split shows no BP row.
  const old = { ...SEED[P.governor] };
  delete old.backlogIssues;
  delete old.backlogPRs;
  const oldCard = Core.card('governor', { [P.governor]: ok(old) }, null, true, 'css');
  assert.equal(blocks(oldCard, 'row').filter((r) => r.label === 'BP').length, 0);

  // The headline derivation follows the macOS widget.
  assert.equal(Core.governorStatus({ breakerEngaged: true, active: true }).text, 'BREAKER');
  assert.equal(Core.governorStatus({ budget: { exhausted: true }, active: true }).text, 'BUDGET PAUSED');
  assert.equal(Core.governorStatus({ active: false }).text, 'PAUSED');
});

test('activity detail: BP split, single-backlog fallback, chevrons, NH chips and +N more', () => {
  const card = Core.card('activity-detail', seeded('activity-detail'), null, true, 'css');
  const summary = blocks(card, 'summary')[0].items;
  assert.equal(summary[0].label, 'BP');
  assert.equal(summary[0].value, '9/4');
  assert.equal(card.badge.text, '1 need you');
  const items = blocks(card, 'item');
  assert.equal(items.length, 2);
  assert.equal(items[0].chevrons, 3);
  assert.equal(items[0].lane, 1);
  assert.equal(items[0].chip, 'NH');
  assert.equal(items[0].right, 'build · 2h');
  assert.equal(items[1].text, 'pr #13');
  assert.equal(items[1].chip, '');
  assert.match(texts(card), /\+23 more/);

  const old = { ...SEED[P.detail] };
  delete old.backlogIssues;
  delete old.backlogPRs;
  const oldCard = Core.card('activity-detail', { [P.detail]: ok(old) }, null, true, 'css');
  const s0 = blocks(oldCard, 'summary')[0].items[0];
  assert.equal(s0.label, 'queue');
  assert.equal(s0.value, '13');
});

test('activity, contributors and customers mirror the macOS readouts', () => {
  const act = Core.card('activity', seeded('activity'), null, true, 'css');
  assert.deepEqual(blocks(act, 'stats')[0].items.map((i) => i.value), ['5', '7', '3']);
  // Each label carries the shared window and each item the population
  // qualifier, the same wording the macOS widget renders.
  assert.deepEqual(blocks(act, 'stats')[0].items.map((i) => i.label), ['MERGES · 24h', 'PRS OPENED · 24h', 'ISSUES · 24h']);
  assert.match(blocks(act, 'stats')[0].items[0].title, /any author/);
  assert.match(blocks(act, 'stats')[0].items[1].title, /hive's agents opened/);
  assert.equal(blocks(act, 'spark')[0].title, 'Merges per hour over the trailing 24 hours');
  const runs = blocks(act, 'item');
  assert.equal(runs[0].text.length, 34);
  assert.equal(runs[0].leadColor, act.palette.ok);
  assert.equal(runs[1].text, 'hive');

  const con = Core.card('contributors', seeded('contributors'), null, true, 'css');
  assert.deepEqual(blocks(con, 'stats')[0].items.map((i) => i.value), ['10', '3', '4', '40']);
  const top = blocks(con, 'item');
  assert.equal(top[0].barPct, 100);
  assert.equal(top[1].barPct, 25);
  assert.equal(top[0].textColor, con.palette.ok);

  const cus = Core.card('customers', seeded('customers'), null, true, 'css');
  const big = blocks(cus, 'big')[0];
  assert.equal(big.text, '42');
  assert.equal(big.side, '+50% / 30d');
  assert.equal(cus.badge.text, 'DERIVED');
  assert.deepEqual(blocks(cus, 'item').map((i) => i.right), ['20', '10', '2', '0']);
  assert.match(texts(cus), /aggregates only/);
});

test('activity: the two empty run states render distinctly, never as silence', () => {
  const quiet = SEED[P.activity];
  // noteFor takes the payload as-is (no re-merge from the seed): the legacy
  // case must be able to drop runsKnown entirely, which a seed merge would
  // reinstate.
  const noteFor = (payload) => blocks(Core.card('activity', { [P.activity]: ok(payload) }, null, true, 'css'), 'note')
    .map((n) => n.text).find((t) => t.indexOf('run') >= 0);
  const note = (over) => noteFor(Object.assign({}, quiet, over));
  // A missing run-history source says the history is unavailable; a present
  // but quiet one says what is absent; neither reads as "nothing happened".
  assert.equal(note({ recentRuns: [], runsKnown: false }), 'run history unavailable');
  assert.equal(note({ recentRuns: [], runsKnown: true }), 'no agent runs in this period');
  assert.notEqual(note({ recentRuns: [], runsKnown: false }), note({ recentRuns: [], runsKnown: true }));
  // A payload from before runsKnown keeps the legacy wording.
  const legacy = Object.assign({}, quiet, { recentRuns: [] });
  delete legacy.runsKnown;
  assert.equal(noteFor(legacy), 'no recent runs');
});

test('activity: the window suffix and population titles match the macOS words', () => {
  assert.equal(Core.labels.activityWindowSuffix(24), ' · 24h');
  assert.equal(Core.labels.activityWindowSuffix(0), '');
  const titles = Core.labels.activityStatTitles(24);
  assert.match(titles.merges, /any author/);
  assert.match(titles.merges, /trailing 24 hours/);
  assert.match(titles.prs, /hive's agents opened/);
  assert.match(titles.issues, /hive filed/);
  assert.equal(Core.labels.activitySparkTitle(24), 'Merges per hour over the trailing 24 hours');
  // A payload without the window renders no suffix rather than a wrong one.
  const bare = Core.card('activity', { [P.activity]: ok(Object.assign({}, SEED[P.activity], { windowHours: 0 })) }, null, true, 'css');
  assert.deepEqual(blocks(bare, 'stats')[0].items.map((i) => i.label), ['MERGES', 'PRS OPENED', 'ISSUES']);
});

test('hive status uses only the summary and governor panels', () => {
  const card = Core.card('hive-status', seeded('hive-status'), null, true, 'css');
  assert.equal(card.compact.text, '1/3');
  assert.deepEqual(blocks(card, 'item').map((i) => [i.text, i.right]), [['scanner', 'running'], ['reviewer', 'idle'], ['fixer', 'paused']]);
  assert.equal(blocks(card, 'status')[0].right, 'BUSY');
  const rows = Object.fromEntries(blocks(card, 'row').map((r) => [r.label, r.value]));
  assert.equal(rows.queue, '12 issues · 5 PRs');
  assert.equal(rows['next kick'], '3m');
  assert.equal(rows['your turn'], '3 issues · 1 PRs');
  assert.equal(blocks(card, 'bar').length, 1);

  // The governor half is optional: a refused governor read keeps the agents.
  const partial = { [P.summary]: ok(SEED[P.summary]), [P.governor]: { code: 0, data: null } };
  const pc = Core.card('hive-status', partial, null, true, 'css');
  assert.equal(pc.online, true);
  assert.match(texts(pc), /governor: no data/);
  assert.equal(blocks(pc, 'item').length, 3);
});

test('formatting helpers', () => {
  assert.equal(Core.fmt.usd(0), '$0.00');
  assert.equal(Core.fmt.usd(9.999), '$10.00');
  assert.equal(Core.fmt.usd(12.4), '$12');
  assert.equal(Core.fmt.usd(1500), '$1.5k');
  assert.equal(Core.fmt.ageWord(59), '59s');
  assert.equal(Core.fmt.ageWord(61), '1m');
  assert.equal(Core.fmt.ageWord(3600 * 5), '5h');
  assert.equal(Core.fmt.ageWord(86400 * 2), '2d');
  assert.equal(Core.fmt.time('not a time'), '');
  assert.match(Core.fmt.time('2026-12-12T10:05:00Z'), /^\d\d:\d\d$/);
  assert.equal(Core.fmt.sparkPoints([]).length, 0);
  assert.deepEqual(Array.from(Core.fmt.sparkPoints([5]))[0], [0, 0]);
  const arc = Core.fmt.usageArc({ provider: 'p', pctLeft: 150 });
  assert.equal(arc.left, 100);
  assert.equal(arc.status, 'ok');
  assert.equal(Core.fmt.usageArc({ pctLeft: -4 }).left, 0);
});

// GNOME card opacity (#23885): the CSS dialect St parses, one rgba() per step.
test('GNOME card background is rgba() at every opacity step; text stays opaque', () => {
  const spec = { skin: 's', dark: { background: '#0f0f19', text: '#e6edf3' }, light: { background: '#ffffff' } };
  const want = {
    100: '#0f0f19', 90: 'rgba(15, 15, 25, 0.9)', 80: 'rgba(15, 15, 25, 0.8)', 70: 'rgba(15, 15, 25, 0.7)',
    60: 'rgba(15, 15, 25, 0.6)', 50: 'rgba(15, 15, 25, 0.5)', 40: 'rgba(15, 15, 25, 0.4)',
  };
  assert.deepEqual(Object.keys(want).map(Number).sort((a, b) => b - a), Core.OPACITY_STEPS);
  for (const step of Core.OPACITY_STEPS) {
    const pal = Core.palette(spec, true, 'css', step);
    assert.equal(pal.background, want[step], `step ${step}`);
    assert.match(pal.background, CSS_COLOR);
    assert.equal(pal.text, '#e6edf3', `step ${step} text`);
    assert.equal(pal.opacity, step);
    assert.equal(pal.textShadow, step < 80, `step ${step} shadow`);
  }
  // The light block scales the same way.
  assert.equal(Core.palette(spec, false, 'css', 50).background, 'rgba(255, 255, 255, 0.5)');
  // The card the extension renders carries the scaled background and the flags.
  const card = Core.card('governor', { [P.governor]: ok({}) }, spec, true, 'css', '', 60);
  assert.equal(card.palette.background, 'rgba(15, 15, 25, 0.6)');
  assert.equal(card.palette.textShadow, true);
  // A GSettings value off the steps snaps to one; below the floor stops at it.
  assert.equal(Core.palette(spec, true, 'css', 85).background, 'rgba(15, 15, 25, 0.9)');
  assert.equal(Core.palette(spec, true, 'css', 10).background, 'rgba(15, 15, 25, 0.4)');
});

test('every built-in skin and every recorded panel response (Go-driven)', (t) => {
  const fixturePath = process.env.HIVE_LINUX_WIDGET_FIXTURES;
  if (!fixturePath) return t.skip('HIVE_LINUX_WIDGET_FIXTURES not set: the Go test drives this pass');
  const fixture = JSON.parse(fs.readFileSync(fixturePath, 'utf8'));
  assert.ok(fixture.skins.length > 0, 'fixture carries skins');
  for (const spec of fixture.skins) {
    for (const dialect of ['qml', 'css']) {
      for (const dark of [true, false]) {
        const pal = Core.palette(spec, dark, dialect);
        assertPalette(pal, dialect, `${spec.skin} ${dark ? 'dark' : 'light'} ${dialect}`);
        assert.equal(pal.skin, spec.skin);
      }
    }
    // The skin's text slot (always a literal colour) is carried through.
    const parsed = Core.parseColor(spec.dark.text);
    if (parsed) assert.equal(Core.palette(spec, true, 'css').text, Core.fmt.cssColor(parsed), `${spec.skin} keeps its text colour`);
  }
  for (const id of Core.WIDGET_IDS) {
    const results = {};
    for (const p of Core.dataPaths(id)) {
      assert.ok(fixture.payloads[p], `fixture recorded ${p}`);
      results[p] = ok(fixture.payloads[p]);
    }
    for (const spec of fixture.skins) {
      const card = Core.card(id, results, spec, false, 'qml');
      assert.equal(card.state, 'ok', `${id} reads the recorded response`);
      assert.ok(Array.isArray(card.blocks) && card.blocks.length > 0, `${id} has blocks`);
      assertPalette(card.palette, 'qml', `${id} ${spec.skin}`);
      for (const b of card.blocks) assert.equal(typeof b.type, 'string');
    }
  }
});

// Card opacity (#23879; the GNOME widgets share these steps, #23885).
test('opacity steps and floor are shared constants', () => {
  assert.deepEqual(Core.OPACITY_STEPS, [100, 90, 80, 70, 60, 50, 40]);
  assert.equal(Core.OPACITY_MIN, 40);
  assert.equal(Core.normalizeOpacity(undefined), 100);
  assert.equal(Core.normalizeOpacity('junk'), 100);
  assert.equal(Core.normalizeOpacity(0), 40);
  assert.equal(Core.normalizeOpacity(73), 70);
  assert.equal(Core.normalizeOpacity(250), 100);
});

test('opacity scales the background alpha in both dialects', () => {
  const spec = { skin: 's', dark: { background: '#0f0f19' }, light: {} };
  assert.equal(Core.palette(spec, true, 'qml', 50).background, '#80' + '0f0f19');
  assert.equal(Core.palette(spec, true, 'css', 50).background, 'rgba(15, 15, 25, 0.5)');
  // 100 (or unset) leaves the skin colour untouched.
  assert.equal(Core.palette(spec, true, 'css').background, '#0f0f19');
  assert.equal(Core.palette(spec, true, 'css', 100).background, '#0f0f19');
  // the plain background already carries 0.88 alpha; opacity multiplies it.
  assert.equal(Core.palette(null, true, 'css', 50).background, 'rgba(15, 15, 25, 0.44)');
  assert.match(Core.palette(null, true, 'qml', 50).background, QML_COLOR);
  // text colours are never touched
  assert.equal(Core.palette(spec, true, 'css', 50).text, Core.palette(spec, true, 'css').text);
});

test('opacity below 80 asks for a text shadow and never drops under the floor', () => {
  assert.equal(Core.palette(null, true, 'qml', 100).textShadow, false);
  assert.equal(Core.palette(null, true, 'qml', 80).textShadow, false);
  assert.equal(Core.palette(null, true, 'qml', 70).textShadow, true);
  assert.equal(Core.palette(null, true, 'qml', 5).opacity, 40);
  const card = Core.card('cost', {}, null, true, 'qml', '', 60);
  assert.equal(card.palette.opacity, 60);
  assert.equal(card.palette.textShadow, true);
});
