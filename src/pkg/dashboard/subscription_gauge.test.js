// Run the shipped subscription-gauge view-model against recorded
// /api/providers/headroom shapes. Pure function: no DOM, timers or network.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
// Values built inside the vm realm carry its prototypes; compare plain copies.
const plain = value => JSON.parse(JSON.stringify(value));

function loadModel() {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/subscription-gauge.js'), 'utf8');
  const found = src.match(/function subscriptionGaugeModel\([^\n]*\) \{[\s\S]*?\n    \}/);
  assert.ok(found, 'subscriptionGaugeModel');
  const ctx = vm.createContext({});
  vm.runInContext(found[0] + '\nthis.subscriptionGaugeModel = subscriptionGaugeModel;', ctx);
  return ctx.subscriptionGaugeModel;
}
const model = loadModel();

const NOW = Date.parse('2026-11-13T18:12:00Z');
const CAPTURED = '2026-11-13T18:09:00Z';
const ZERO = '0001-01-01T00:00:00Z';
function limit(id, kind, left, mins, extra) {
  return Object.assign({ id, kind, percent_used: 100 - left, pct_remaining: left, resets_at: '2026-11-16T07:00:00Z', duration_mins: mins }, extra || {});
}
function resp(anthropic, others) {
  return { providers: (others || []).concat(anthropic ? [Object.assign({ provider: 'anthropic', available: true, captured_at: CAPTURED }, anthropic)] : []), enabled: false, readings: true };
}

test('weekly + 5-hour gives two dials, weekly first, needle on the lower', () => {
  const m = model(resp({ limits: [limit('session', 'session', 30, 300), limit('weekly_all', 'weekly', 62, 10080)] }), NOW);
  assert.equal(m.state, 'reading');
  assert.deepEqual(plain(m.dials.map(d => d.label)), ['Weekly', '5-hour']);
  assert.equal(m.needle.label, '5-hour');
  assert.equal(m.needle.shortName, '5-hour');
  assert.equal(m.needle.pctLeft, 30);
});

test('weekly + 5-hour with weekly lower puts the needle on weekly with no suffix', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 40, 10080), limit('session', 'session', 90, 300)] }), NOW);
  assert.equal(m.needle.label, 'Weekly');
  assert.equal(m.needle.shortName, '');
});

test('weekly-only reading gives exactly one dial and no placeholder', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 47, 10080)] }), NOW);
  assert.equal(m.dials.length, 1);
  assert.equal(m.dials[0].label, 'Weekly');
});

test('model-specific weekly is its own labelled dial and drives the needle when lowest', () => {
  const m = model(resp({ limits: [limit('weekly_scoped', 'weekly_scoped', 22, 10080), limit('weekly_all', 'weekly', 70, 10080), limit('session', 'session', 88, 300)] }), NOW);
  assert.deepEqual(plain(m.dials.map(d => d.label)), ['Weekly', 'Weekly (model-specific)', '5-hour']);
  assert.equal(m.needle.shortName, 'model');
  assert.equal(m.needle.pctLeft, 22);
  const named = model(resp({ limits: [limit('weekly_scoped', 'weekly_scoped', 50, 10080, { scope: { model: 'Opus' } })] }), NOW);
  assert.equal(named.dials[0].label, 'Weekly (Opus)');
});

test('ties keep the needle on the longer window', () => {
  const m = model(resp({ limits: [limit('session', 'session', 50, 300), limit('weekly_all', 'weekly', 50, 10080)] }), NOW);
  assert.equal(m.needle.label, 'Weekly');
});

test('status thresholds: normal above 25, warn at 25 or less, error at 10 or less', () => {
  const st = left => model(resp({ limits: [limit('weekly_all', 'weekly', left, 10080)] }), NOW).dials[0].status;
  assert.equal(st(26), 'ok');
  assert.equal(st(25), 'warn');
  assert.equal(st(11), 'warn');
  assert.equal(st(10), 'error');
  assert.equal(st(0), 'error');
});

test('percent left matches the reading to the whole percent and is clamped', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 61.6, 10080), limit('session', 'session', 140, 300)] }), NOW);
  assert.equal(m.dials[0].pctLeft, 62);
  assert.equal(m.dials[1].pctLeft, 100);
});

test('out of date when stale, or captured more than 15 minutes ago; age from captured_at', () => {
  const fresh = model(resp({ limits: [limit('weekly_all', 'weekly', 60, 10080)] }), NOW);
  assert.equal(fresh.outOfDate, false);
  assert.equal(fresh.ageMs, 3 * 60 * 1000);
  const stale = model(resp({ stale: true, limits: [limit('weekly_all', 'weekly', 60, 10080)] }), NOW);
  assert.equal(stale.outOfDate, true);
  const old = model(resp({ captured_at: '2026-11-13T17:56:00Z', limits: [limit('weekly_all', 'weekly', 60, 10080)] }), NOW);
  assert.equal(old.outOfDate, true);
  // The response's own updated_at never decides age.
  const r = resp({ limits: [limit('weekly_all', 'weekly', 60, 10080)] });
  r.updated_at = new Date(NOW).toISOString();
  assert.equal(model(r, NOW + 20 * 60 * 1000).outOfDate, true);
});

test('zero reset and capture times are treated as unknown', () => {
  const m = model(resp({ captured_at: ZERO, limits: [limit('weekly_all', 'weekly', 60, 10080, { resets_at: ZERO })] }), NOW);
  assert.equal(m.dials[0].resetsAt, '');
  assert.equal(m.capturedAt, '');
  assert.equal(m.ageMs, null);
  assert.equal(m.outOfDate, false);
});

test('every probe cause gives a no-reading state with a reason and no percentage', () => {
  for (const cause of ['not_installed', 'no_credentials', 'rate_limited', 'timeout', 'unrecognized_schema', 'usage_unavailable', 'probe_failed']) {
    const m = model(resp({ available: true, pct_remaining: 0, probe_error_cause: cause, probe_error: 'x' }), NOW);
    assert.equal(m.state, 'no-reading', cause);
    assert.equal(m.cause, cause);
    assert.ok(m.reason.length > 0, cause);
    assert.equal(m.dials, undefined, cause);
    assert.equal(m.needle, undefined, cause);
  }
  assert.equal(model(resp({ probe_error_cause: 'no_credentials' }), NOW).shown, false);
  assert.equal(model(resp({ probe_error_cause: 'not_installed' }), NOW).shown, false);
  assert.equal(model(resp({ probe_error_cause: 'rate_limited' }), NOW).shown, true);
  // hivecommons/hive#23923: an empty usage response is not a format change.
  const empty = model(resp({ probe_error_cause: 'usage_unavailable' }), NOW);
  assert.equal(empty.shown, true);
  assert.doesNotMatch(empty.reason, /changed its usage format/);
});

test('no anthropic reading means measurement is not running and Claude is not used', () => {
  const m = model(resp(null, [{ provider: 'google', limits: [limit('gemini-weekly', 'weekly', 54, 10080)] }]), NOW);
  assert.equal(m.state, 'no-reading');
  assert.equal(m.shown, false);
  assert.match(m.reason, /not running/);
  assert.equal(model(null, NOW).state, 'no-reading');
  assert.equal(model({}, NOW).state, 'no-reading');
});

test('other providers never leak into the Claude dials', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 76, 10080)] }, [
    { provider: 'google', limits: [limit('gemini-argon-wtu-weekly', 'weekly', 1, 10080)] },
    { provider: 'openai', probe_error_cause: 'no_credentials' },
  ]), NOW);
  assert.equal(m.dials.length, 1);
  assert.equal(m.needle.pctLeft, 76);
});

test('plan name only when the reading carries one', () => {
  assert.equal(model(resp({ limits: [limit('weekly_all', 'weekly', 60, 10080)] }), NOW).planName, '');
  assert.equal(model(resp({ plan_type: 'max', limits: [limit('weekly_all', 'weekly', 60, 10080)] }), NOW).planName, 'max');
});

test('live shape from a v6 hive with rotation off (weekly + model-scoped, no 5-hour)', () => {
  const m = model(resp({ pct_remaining: 70, limits: [
    { id: 'weekly_all', kind: 'weekly', percent_used: 24, pct_remaining: 76, resets_at: '2026-11-16T07:00:00.183473Z', duration_mins: 10080 },
    { id: 'weekly_scoped', kind: 'weekly_scoped', percent_used: 30, pct_remaining: 70, resets_at: '2026-11-16T07:00:00.18362Z', duration_mins: 10080 },
  ] }), NOW);
  assert.deepEqual(plain(m.dials.map(d => [d.label, d.pctLeft])), [['Weekly', 76], ['Weekly (model-specific)', 70]]);
  assert.equal(m.needle.shortName, 'model');
  assert.equal(m.worstStatus, 'ok');
});

test('builtin source names the scoped model the way /usage does', () => {
  const m = model(resp({ limits: [
    { id: 'weekly_all', kind: 'weekly', percent_used: 59, pct_remaining: 41, resets_at: '2026-11-16T07:00:00Z', duration_mins: 10080 },
    { id: 'weekly_scoped', kind: 'weekly_scoped', percent_used: 30, pct_remaining: 70, resets_at: '2026-11-16T07:00:00Z', duration_mins: 10080, scope: { model: 'Fable' } },
  ] }), NOW);
  assert.deepEqual(plain(m.dials.map(d => d.label)), ['Weekly', 'Weekly (Fable)']);
  const id = model(resp({ limits: [limit('weekly_scoped', 'weekly_scoped', 70, 10080, { scope: { model: 'claude-fable' } })] }), NOW);
  assert.equal(id.dials[0].label, 'Weekly (claude-fable)');
});

test('ccleft source: model-specific weekly arrives as kind weekly with id seven_day_<model>', () => {
  const m = model(resp({ limits: [
    { id: 'seven_day', kind: 'weekly', percent_used: 20, pct_remaining: 80, resets_at: '2026-11-16T07:00:00Z', duration_mins: 10080 },
    { id: 'seven_day_opus', kind: 'weekly', percent_used: 85, pct_remaining: 15, resets_at: '2026-11-16T07:00:00Z', duration_mins: 10080, scope: { scope: 'opus', binding: 'false' } },
    { id: 'five_hour', kind: 'five_hour', percent_used: 10, pct_remaining: 90, resets_at: '2026-11-13T23:00:00Z', duration_mins: 300 },
  ] }), NOW);
  assert.deepEqual(plain(m.dials.map(d => d.label)), ['Weekly', 'Weekly (Opus)', '5-hour']);
  assert.equal(m.needle.shortName, 'model');
  assert.equal(m.needle.pctLeft, 15);
  assert.equal(m.worstStatus, 'warn');
  const bare = model(resp({ limits: [{ id: 'seven_day_scoped', kind: 'weekly', pct_remaining: 40, duration_mins: 10080, scope: { scope: 'scoped', binding: 'false' } }] }), NOW);
  assert.equal(bare.dials[0].label, 'Weekly (model-specific)');
});

test('credit pools and balances are not drawn as plan limits', () => {
  const m = model(resp({ limits: [
    limit('seven_day', 'weekly', 60, 10080),
    { id: 'extra_usage', kind: 'credits', pct_remaining: 5, duration_mins: 0 },
  ] }), NOW);
  assert.equal(m.dials.length, 1);
  assert.equal(m.needle.pctLeft, 60);
});

// Multi-provider: the server names, per provider, the agents that spend it.
function usedBy(map, providers) {
  return { providers: providers.map(p => Object.assign({ available: true, captured_at: CAPTURED }, p)), used_by: map, enabled: false, readings: true };
}
const COPILOT = { provider: 'github', plan_type: 'business', limits: [
  { id: 'premium_interactions', kind: 'monthly', percent_used: 88, pct_remaining: 12, resets_at: '2026-12-01T00:00:00Z', duration_mins: 43200, scope: { unit: 'requests' } },
] };
const CLAUDE = { provider: 'anthropic', limits: [limit('weekly_all', 'weekly', 40, 10080), limit('weekly_scoped', 'weekly_scoped', 70, 10080, { scope: { model: 'Fable' } })] };

test('one row per provider the agents spend, Claude first, needle on the lowest across rows', () => {
  const m = model(usedBy({ github: ['scanner', 'reviewer'], anthropic: ['fixer'] }, [COPILOT, CLAUDE]), NOW);
  assert.equal(m.shown, true);
  assert.deepEqual(plain(m.rows.map(r => [r.provider, r.name, r.usedBy])), [['anthropic', 'Claude', ['fixer']], ['github', 'Copilot', ['scanner', 'reviewer']]]);
  assert.deepEqual(plain(m.rows[1].dials.map(d => [d.label, d.pctLeft])), [['Premium requests', 12]]);
  assert.equal(m.rows[1].planName, 'business');
  assert.equal(m.name, 'Copilot');
  assert.equal(m.needle.pctLeft, 12);
  assert.equal(m.needle.shortName, 'premium');
  assert.equal(m.worstStatus, 'warn');
});

test('a Copilot-only hive shows Copilot and no Claude row, even with a Claude reading', () => {
  const m = model(usedBy({ github: ['scanner'] }, [COPILOT, CLAUDE]), NOW);
  assert.deepEqual(plain(m.rows.map(r => r.provider)), ['github']);
  assert.equal(m.name, 'Copilot');
});

test('a provider the agents spend but hive cannot read still gets a row saying why', () => {
  const m = model(usedBy({ github: ['scanner'], anthropic: ['fixer'] }, [{ provider: 'github', probe_error_cause: 'no_credentials' }, CLAUDE]), NOW);
  assert.deepEqual(plain(m.rows.map(r => [r.provider, r.state])), [['anthropic', 'reading'], ['github', 'no-reading']]);
  assert.equal(m.rows[1].reason, 'This hive is not signed in to Copilot.');
  assert.equal(m.name, 'Claude');
  const unmeasured = model(usedBy({ github: ['scanner'] }, []), NOW);
  assert.equal(unmeasured.shown, true);
  assert.equal(unmeasured.state, 'no-reading');
  assert.equal(unmeasured.reason, 'This hive does not measure Copilot usage.');
});

test('providers no agent spends stay hidden; an empty used_by shows nothing', () => {
  const m = model(usedBy({}, [COPILOT, CLAUDE]), NOW);
  assert.equal(m.shown, false);
  assert.equal(m.state, 'no-reading');
  assert.deepEqual(plain(m.rows), []);
  const empty = model(usedBy({ github: [] }, [COPILOT]), NOW);
  assert.equal(empty.shown, false);
});

test('after every agent leaves Copilot, a signed-in Copilot account with a reading keeps its row', () => {
  const r = usedBy({ anthropic: ['fixer'] }, [COPILOT, CLAUDE]);
  r.accounts = { github: { login: 'andy', id: '1' } };
  const m = model(r, NOW);
  assert.deepEqual(plain(m.rows.map(x => [x.provider, x.usedBy])), [['anthropic', ['fixer']], ['github', []]]);
  assert.equal(m.rows[1].state, 'reading');
  assert.equal(m.needle.shortName, 'premium');
});

test('an account without a reading, or a reading without an account, adds no unused row', () => {
  const noReading = usedBy({ anthropic: ['fixer'] }, [CLAUDE]);
  noReading.accounts = { github: { login: 'andy' } };
  assert.deepEqual(plain(model(noReading, NOW).rows.map(x => x.provider)), ['anthropic']);
  const noAccount = usedBy({ anthropic: ['fixer'] }, [COPILOT, CLAUDE]);
  assert.deepEqual(plain(model(noAccount, NOW).rows.map(x => x.provider)), ['anthropic']);
});

test('a one-provider hive reads exactly as before at the top level', () => {
  const m = model(usedBy({ anthropic: ['fixer'] }, [CLAUDE]), NOW);
  assert.equal(m.rows.length, 1);
  assert.equal(m.name, 'Claude');
  assert.deepEqual(plain(m.dials.map(d => d.label)), ['Weekly', 'Weekly (Fable)']);
  assert.equal(m.accountNote, 'Reflects the Claude account this hive is signed in with.');
});

// Claude's extra usage, shaped like the live /api/oauth/usage reading the
// prober serializes (2026-11-19): on, $0.00 of a $350.00 monthly cap.
const EXTRA_ON = { enabled: true, used_minor: 0, limit_minor: 35000, exponent: 2, currency: 'USD', spend_limit_reached: false };

test('extra usage on shows spent of the monthly cap', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 54, 10080)], extra_usage: EXTRA_ON }), NOW);
  assert.equal(m.credits.text, 'Usage credits: on · $0.00 of $350.00 used this month');
  assert.equal(m.credits.status, 'ok');
  assert.equal(m.rows[0].credits.text, m.credits.text);
});

test('extra usage off says off and no amounts', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 54, 10080)], extra_usage: { enabled: false, exponent: 2 } }), NOW);
  assert.equal(m.credits.text, 'Usage credits: off');
});

test('spend limit reached is a warning', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 54, 10080)], extra_usage: Object.assign({}, EXTRA_ON, { used_minor: 35000, spend_limit_reached: true }) }), NOW);
  assert.equal(m.credits.text, 'Usage credits: limit reached · $350.00 of $350.00 used this month');
  assert.equal(m.credits.status, 'warn');
});

test('no extra usage reported hides the line (never shown as 0 or off)', () => {
  for (const extra of [undefined, null, {}, { exponent: 2 }, 'on', []]) {
    const r = { limits: [limit('weekly_all', 'weekly', 54, 10080)] };
    if (extra !== undefined) r.extra_usage = extra;
    const m = model(resp(r), NOW);
    assert.equal(m.state, 'reading');
    assert.equal(m.credits, null, JSON.stringify(extra));
  }
});

test('amounts follow the stated exponent and currency', () => {
  const m = model(resp({ limits: [limit('weekly_all', 'weekly', 54, 10080)], extra_usage: { enabled: true, used_minor: 1234, limit_minor: 50000, exponent: 2, currency: 'EUR' } }), NOW);
  assert.equal(m.credits.text, 'Usage credits: on · 12.34 EUR of 500.00 EUR used this month');
});

// A login with no plan windows that spends usage credits under a monthly cap
// (hivecommons/hive#24360): the prober answers with a plan note, one monthly
// window for the cap, and the extra_usage amounts for the credits line.
function creditsOnly(over) {
  return resp(Object.assign({
    plan_type: 'usage credits (no subscription)',
    limits: [{ id: 'usage_credits', kind: 'monthly', percent_used: 25, pct_remaining: 75, resets_at: ZERO, duration_mins: 0 }],
    extra_usage: { enabled: true, used_minor: 8750, limit_minor: 35000, exponent: 2, currency: 'USD', spend_limit_reached: false },
  }, over || {}));
}

test('credits-only login reads as a plan with one monthly dial and the credits line (#24360)', () => {
  const m = model(creditsOnly(), NOW);
  assert.equal(m.state, 'reading');
  assert.deepEqual(plain(m.dials.map(d => [d.label, d.pctLeft])), [['Monthly', 75]]);
  assert.equal(m.needle.pctLeft, 75);
  assert.equal(m.needle.shortName, 'monthly');
  assert.equal(m.planName, 'usage credits (no subscription)');
  assert.equal(m.credits.text, 'Usage credits: on · $87.50 of $350.00 used this month');
  assert.equal(m.rows[0].credits.text, m.credits.text);
  assert.equal(m.rows[0].planName, m.planName);
});

test('credits-only login at the cap shows 0% left and the reached warning (#24360)', () => {
  const m = model(creditsOnly({
    limits: [{ id: 'usage_credits', kind: 'monthly', percent_used: 100, pct_remaining: 0, duration_mins: 0 }],
    extra_usage: { enabled: true, used_minor: 35000, limit_minor: 35000, exponent: 2, currency: 'USD', spend_limit_reached: true },
  }), NOW);
  assert.equal(m.state, 'reading');
  assert.equal(m.needle.pctLeft, 0);
  assert.equal(m.dials[0].status, 'error');
  assert.equal(m.credits.text, 'Usage credits: limit reached · $350.00 of $350.00 used this month');
  assert.equal(m.credits.status, 'warn');
});
