// The budget card's pace line, read from GET /api/governor/budget-pace.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'budget.js'), 'utf8');
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

async function paceLine(status, { ignored = false, ok = true } = {}) {
  const ctx = {
    esc, budgetIgnored: ignored, formatDashboardDateTime: v => 'AT ' + v,
    fetch: async url => ({ ok: ok && url === '/api/governor/budget-pace', json: async () => status }),
  };
  const api = new Function(...Object.keys(ctx), src + '\nreturn { fetchBudgetPace, budgetPaceLine };')(...Object.values(ctx));
  assert.equal(api.budgetPaceLine(), '', 'nothing before the first fetch');
  await api.fetchBudgetPace();
  return api.budgetPaceLine();
}

const over = {
  mode: 'recommend', pace_ok: true,
  pace: { ratio: 2.1, used_fraction: 0.6, elapsed_fraction: 2 / 7, exhausts_before_reset: true, projected_exhaustion: '2026-12-20T08:00:00Z' },
  recommendation: { action: 'offload', role: 'reviewer', contributor: '<alice>' },
};

test('an over-pace budget shows the ratio, the run-out time and an escaped suggestion', async () => {
  const html = await paceLine(over);
  assert.match(html, /Pace: 2\.10× · 60% used, 29% of the window gone · on track to run out AT 2026-12-20T08:00:00Z/);
  assert.match(html, /text-warn/);
  assert.match(html, /&lt;alice&gt; is online and could take the reviewer role\. The hive does not move roles by itself\./);
});

test('an on-pace budget shows no run-out time', async () => {
  const html = await paceLine({ ...over, pace: { ratio: 0.9, used_fraction: 0.45, elapsed_fraction: 0.5, projected_exhaustion: '0001-01-01T00:00:00Z' }, recommendation: { action: 'none' } });
  assert.match(html, /Pace: 0\.90×/);
  assert.doesNotMatch(html, /run out AT|0001/);
  assert.match(html, /text-muted/);
});

test('the line is hidden when there is nothing to pace', async () => {
  assert.equal(await paceLine({ mode: 'recommend', pace_ok: false, no_pace_reason: 'x' }), '');
  assert.equal(await paceLine({ ...over, mode: 'off' }), '');
  assert.equal(await paceLine(over, { ignored: true }), '');
  assert.equal(await paceLine(over, { ok: false }), '');
});

test('the budget card renders the line', () => {
  assert.ok(src.includes('${budgetPaceLine()}'));
});
