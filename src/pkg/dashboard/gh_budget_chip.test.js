// The top-bar GitHub API budget chip (#23151): calls left, the burn, and the
// threshold the burn reaches before the reset, coloured by what comes first.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function load() {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/debug-logs.js'), 'utf8');
  const names = ['debugGhRateClassFromRemainingPct', 'debugGhRateChipClassFromRemainingPct', 'debugGhRateLimitStatus',
    'ghBudgetClock', 'ghBudgetSpan', 'ghBudgetRate', 'ghBudgetModel'];
  const fns = names.map(name => {
    const m = src.match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
    assert.ok(m, name + ' found');
    return m[0];
  });
  // Times read as UTC HH:MM so the test does not depend on the runner's zone.
  const ctx = vm.createContext({ formatDashboardTime: d => d.toISOString().slice(11, 16) });
  vm.runInContext('const GH_RATE_CRITICAL_REMAINING_PCT = 10; const GH_RATE_WARN_REMAINING_PCT = 25;\n' +
    fns.join('\n') + '\nthis.model = ghBudgetModel;', ctx);
  return ctx;
}
const G = load();
const NOW = Date.parse('2026-12-11T18:00:00Z');
const at = min => new Date(NOW + min * 60000).toISOString();
const core = (remaining, resetMin) => ({ limit: 7200, remaining, reset: at(resetMin) });
const projection = over => Object.assign({ burn_per_min: 32.4, burn_span_s: 600, calls_to_conserve: 0, calls_to_critical: 0,
  conserve_at: null, critical_at: null, exhausted_at: null, lasts_until_reset: true, top_burners: [] }, over);

test('a budget that lasts is green and says when it resets', () => {
  const m = G.model({ core: core(5589, 25), api_budget: { mode: 'normal' },
    projection: projection({ top_burners: [{ caller: 'hive:automerge', per_min: 18.2 }, { caller: 'agent:scanner', per_min: 9 }] }) }, NOW);
  assert.equal(m.hidden, false);
  assert.equal(m.status, 'ok');
  assert.equal(m.label, 'GitHub API 5589/7200 (78%) · resets in 25m · ≈32/min');
  assert.match(m.title, /At this pace it lasts until the 18:25 reset\./);
  assert.match(m.title, /Top burners: hive:automerge 18\/min, agent:scanner 9\/min\./);
  assert.match(m.title, /Ran low: No conserve or critical stretch in the last 24h\./);
});

test('conserve before the reset turns the chip amber and names the time', () => {
  const m = G.model({ core: core(5589, 25), api_budget: { mode: 'normal' },
    projection: projection({ burn_per_min: 130.4, conserve_at: at(11), lasts_until_reset: false }) }, NOW);
  assert.equal(m.status, 'warn', 'still 78% free, but conserve comes before the reset');
  assert.equal(m.label, 'GitHub API 5589/7200 (78%) · ⚠ reaches conserve 18:11, before 18:25 reset · ≈130/min');
  assert.match(m.pace, /^At this pace it reaches conserve 18:11, before the 18:25 reset\.$/);
});

test('critical or running out before the reset turns it red, earliest first', () => {
  const m = G.model({ core: core(1500, 40), api_budget: { mode: 'normal' },
    projection: projection({ burn_per_min: 96, conserve_at: at(7), critical_at: at(13), exhausted_at: at(16), lasts_until_reset: false }) }, NOW);
  assert.equal(m.status, 'error');
  assert.match(m.label, /· ⚠ reaches conserve 18:07, before 18:40 reset · ≈96\/min$/);
  assert.equal(m.pace, 'At this pace it reaches conserve 18:07, reaches critical 18:13, runs out 18:16, before the 18:40 reset.');
});

test('no projection yet: the hive\'s reason, no burn, colour from what is left', () => {
  const m = G.model({ core: core(1000, 30), api_budget: { mode: 'normal' }, projection: null,
    projection_reason: 'not enough GitHub call history yet: a burn rate needs 5 min of recorded calls' }, NOW);
  assert.equal(m.status, 'warn', '14% free');
  assert.equal(m.label, 'GitHub API 1000/7200 (14%) · resets in 30m');
  assert.equal(m.burnRow, 'not measured yet');
  assert.match(m.title, /No projection yet: not enough GitHub call history yet/);
});

test('the current mode and the last day\'s stretches are shown', () => {
  const m = G.model({ core: core(1900, 20), projection: projection({ burn_per_min: 5 }), api_budget: { mode: 'conserve', recent: [
    { mode: 'conserve', entered: at(-5), left: null, duration_s: 300, remaining: 790 },
    { mode: 'critical', entered: at(-50), left: at(-48), duration_s: 125, remaining: 240 },
  ] } }, NOW);
  assert.equal(m.status, 'warn', '26% free, but the hive is in conserve mode');
  assert.equal(m.label, 'GitHub API 1900/7200 (26%) · resets in 20m · conserve mode · ≈5/min');
  assert.equal(m.recent, 'conserve from 17:55 for 5m (still on), entered with 790 calls left; critical from 17:10 for 2m, entered with 240 calls left');
});

test('hidden with no reading; a passed reset drops the stale projection', () => {
  assert.equal(G.model({}, NOW).hidden, true);
  assert.equal(G.model({ core: {} }, NOW).status, 'neutral');
  const m = G.model({ core: core(10, -1), api_budget: { mode: 'normal' }, projection: projection({ exhausted_at: at(-0.5), lasts_until_reset: false }) }, NOW);
  assert.equal(m.status, 'ok', 'the window reset, so the bucket is full again');
  assert.match(m.label, / · reset passed · ≈32\/min$/);
  assert.ok(!m.label.includes('⚠'));
});
