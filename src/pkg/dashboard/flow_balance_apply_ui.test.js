// Flow-balance Apply (hivecommons/hive#22469): rendering, apply success and the
// stale-id 409 path. Executes the shipped functions in a vm with a fake fetch.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = fs.readFileSync(path.join(__dirname, 'static-src/js/banners.js'), 'utf8');
const fn = name => {
  const found = src.match(new RegExp('(?:async )?function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name);
  return found[0];
};

function load(handler) {
  const banner = { style: {}, innerHTML: '', querySelector: () => null };
  const toasts = [];
  const posts = [];
  let gets = 0;
  const resp = (status, body) => ({
    ok: status >= 200 && status < 300, status,
    json: async () => body, text: async () => JSON.stringify(body),
  });
  const fetch = async (url, opts) => {
    if (!opts || !opts.method) { gets++; return resp(200, { id: 'fresh' }); }
    const body = JSON.parse(opts.body);
    posts.push([url, body]);
    return handler(body, resp);
  };
  const window = { _lastStatus: { systemAlerts: [] } };
  const ctx = vm.createContext({
    document: { getElementById: id => (id === 'system-alerts-banner' ? banner : null) },
    console, fetch, JSON, window,
    sessionStorage: { getItem: () => null },
    esc: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    showToast: (m, kind) => toasts.push([kind, m]),
    linkifyGitHubRefs: s => s, onboardingGuideTipHtml: () => '', stopSystemAlertLinkClicks: () => {},
    refreshStatus: () => {},
  });
  for (const name of ['renderSystemAlerts', 'applyFlowBalanceSuggestion', 'flowBalanceSuggestionMessage']) vm.runInContext(fn(name), ctx);
  return { ctx, banner, toasts, posts, window, gets: () => gets };
}

const alert = { id: 'flow-balance', severity: 'warning', message: 'Flow balance suggests x', flow_balance_id: 'sug-1' };

test('flow-balance alert renders an Apply button carrying its own suggestion id', () => {
  const { ctx, banner } = load(() => null);
  ctx.renderSystemAlerts([alert]);
  assert.equal((banner.innerHTML.match(/data-action="applyFlowBalanceSuggestion"/g) || []).length, 1);
  assert.match(banner.innerHTML, /data-arg0="sug-1"/);
});

test('apply posts the alert id without re-reading GET /api/flow-balance', async () => {
  const { ctx, posts, toasts, gets } = load((b, resp) => resp(200, { ok: true, applied: 2 }));
  await ctx.applyFlowBalanceSuggestion('sug-1');
  assert.deepEqual(posts, [['/api/flow-balance/apply', { id: 'sug-1' }]]);
  assert.equal(gets(), 0);
  assert.deepEqual(toasts[0], ['success', 'Applied 2 cadence changes']);
});

test('a stale 409 replaces the alert with the suggestion from the body', async () => {
  const sug = { id: 'sug-2', reasons: ['deep queue'], changes: [{ agent: 'scout', mode: 'normal', to: 'pause' }] };
  const { ctx, banner, window, toasts } = load((b, resp) => resp(409, { ok: false, error: 'suggestion is stale', suggestion: sug }));
  window._lastStatus.systemAlerts = [alert];
  await ctx.applyFlowBalanceSuggestion('sug-1');
  assert.equal(window._lastStatus.systemAlerts.length, 1);
  assert.equal(window._lastStatus.systemAlerts[0].flow_balance_id, 'sug-2');
  assert.match(banner.innerHTML, /data-arg0="sug-2"/);
  assert.match(banner.innerHTML, /pause scout in normal/);
  assert.equal(toasts[0][0], 'info');
});

test('a 409 with no suggestion removes the alert', async () => {
  const { ctx, banner, window } = load((b, resp) => resp(409, { ok: false, none: true }));
  window._lastStatus.systemAlerts = [alert];
  await ctx.applyFlowBalanceSuggestion('sug-1');
  assert.equal(window._lastStatus.systemAlerts.length, 0);
  assert.doesNotMatch(banner.innerHTML, /applyFlowBalanceSuggestion/);
});
