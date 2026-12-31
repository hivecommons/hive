// Signed-in account identities in the dashboard UI (#20897): agent cards, the
// Overview usage rows and the mini gauge tooltip show the login and stable id
// only when the server sent them (write access and above), never on the mini
// gauge face, and never for read-only or anonymous viewers.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');
const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

function loadIdentity(globals) {
  const ctx = vm.createContext(Object.assign({ esc }, globals || {}));
  vm.runInContext(read('account-identity.js') + '\nthis.text = accountIdentityText; this.line = agentIdentityLineHtml; this.refresh = accountIdentityRefresh; this.fetchNow = accountIdentityFetch;', ctx);
  return ctx;
}

function gaugeModel() {
  const src = read('subscription-gauge.js');
  const model = src.match(/function subscriptionGaugeModel\([^\n]*\) \{[\s\S]*?\n    \}/);
  assert.ok(model, 'subscriptionGaugeModel found');
  const ctx = vm.createContext({});
  vm.runInContext(model[0] + '\nthis.model = subscriptionGaugeModel;', ctx);
  return ctx.model;
}

const IDENTITY = {
  github: { login: 'hive-app[bot]', id: '280983584' },
  providers: { anthropic: { login: 'owner@example.com', id: '8f3c' } },
  agents: {
    fixer: { github: { login: 'hive-app[bot]', id: '280983584' }, provider: 'anthropic', account: { login: 'owner@example.com', id: '8f3c' } },
    router: { github: { login: 'hive-app[bot]', id: '280983584' }, provider: 'deepseek', account: { method: 'api-key' } },
  },
};

test('identity text: login and id, an API-key sign-in, nothing for junk', () => {
  const I = loadIdentity();
  assert.equal(I.text({ login: 'owner@example.com', id: '8f3c' }), 'owner@example.com (ID 8f3c)');
  assert.equal(I.text({ login: 'octocat' }), 'octocat');
  assert.equal(I.text({ method: 'api-key' }), 'API key (no account login)');
  assert.equal(I.text({ token: 'ghu_SECRET' }), '', 'unknown fields are never shown');
  assert.equal(I.text(null), '');
});

test('agent card line: GitHub account and provider account, escaped', () => {
  const I = loadIdentity();
  const html = I.line('fixer', IDENTITY);
  assert.match(html, /GitHub: hive-app\[bot\] \(ID 280983584\)/);
  assert.match(html, /Claude: owner@example\.com \(ID 8f3c\)/);
  assert.match(I.line('router', IDENTITY), /DeepSeek: API key \(no account login\)/);
  const hostile = I.line('x', { agents: { x: { github: { login: '<img src=x onerror=alert(1)>' } } } });
  assert.ok(!hostile.includes('<img'), 'logins are escaped');
});

test('agent card line: an auth-broker sign-in names the broker host only', () => {
  const I = loadIdentity();
  assert.equal(I.text({ method: 'auth-broker', broker: 'broker.example:8765' }), 'account held by the auth broker at broker.example:8765');
  assert.equal(I.text({ method: 'auth-broker' }), 'account held by the auth broker');
  assert.equal(I.text({ method: 'api-key', broker: 'broker.example' }), 'API key (no account login)', 'broker only with method auth-broker');
  const html = I.line('omp-1', { agents: { 'omp-1': { provider: 'omp', account: { method: 'auth-broker', broker: '<b>evil' } } } });
  assert.match(html, /OMP: account held by the auth broker at &lt;b&gt;evil/);
  assert.ok(!html.includes('<b>'), 'broker host is escaped');
});

test('read-only and anonymous viewers: nothing fetched, nothing rendered', () => {
  for (const role of ['read', undefined]) {
    let fetched = 0;
    const I = loadIdentity({
      window: { _hiveRole: role },
      dashboardRoleAtLeast: (r, tier) => ({ read: 1, 'read-write': 2, merger: 3, owner: 4 }[r] || 0) >= ({ read: 1, 'read-write': 2, merger: 3, owner: 4 }[tier] || 0),
      DASHBOARD_INTERVALS: {},
      dashboardSetInterval: () => { throw new Error('no polling for ' + role); },
      dashboardClearInterval: () => {},
      fetch: () => { fetched++; return Promise.resolve({ ok: true, json: () => Promise.resolve(IDENTITY) }); },
    });
    I.refresh();
    assert.equal(fetched, 0, (role || 'anonymous') + ' never asks for identities');
    assert.equal(I.line('fixer'), '', 'no line, no placeholder');
    // The server answers a non-write viewer with {}: still nothing to render.
    assert.equal(I.line('fixer', {}), '');
  }
});

test('write and owner viewers fetch on the identity cadence and render it', async () => {
  for (const role of ['read-write', 'merger', 'owner']) {
    const intervals = {};
    const I = loadIdentity({
      window: { _hiveRole: role },
      dashboardRoleAtLeast: (r, tier) => ({ read: 1, 'read-write': 2, merger: 3, owner: 4 }[r] || 0) >= ({ read: 1, 'read-write': 2, merger: 3, owner: 4 }[tier] || 0),
      DASHBOARD_INTERVALS: intervals,
      dashboardSetInterval: (key, fn, ms) => { intervals[key] = ms; },
      dashboardClearInterval: () => {},
      fetch: (url) => { assert.equal(url, '/api/agents/identity'); return Promise.resolve({ ok: true, json: () => Promise.resolve(IDENTITY) }); },
    });
    I.refresh();
    assert.equal(intervals['account-identity'], 5 * 60 * 1000);
    await I.fetchNow();
    assert.match(I.line('fixer'), /owner@example\.com/, role + ' sees the identity');
  }
});

test('the usage gauge model carries each provider account, cleaned', () => {
  const model = gaugeModel();
  const m = model({
    used_by: { anthropic: ['fixer'], github: ['scanner'] },
    providers: [{ provider: 'anthropic', captured_at: '2026-12-01T17:59:00Z', limits: [{ id: 'weekly_all', kind: 'weekly', pct_remaining: 40, duration_mins: 10080 }] }],
    accounts: { anthropic: { login: 'owner@example.com', id: '8f3c', token: 'sk-SECRET' } },
  }, Date.parse('2026-12-01T18:00:00Z'));
  assert.deepEqual(JSON.parse(JSON.stringify(m.rows[0].account)), { login: 'owner@example.com', id: '8f3c', method: '' });
  assert.equal(m.rows[1].account, null, 'no account sent, none shown');
  const none = model({ used_by: { anthropic: ['fixer'] }, providers: [] }, Date.now());
  assert.equal(none.rows[0].account, null, 'a viewer the server sent no accounts to sees none');
});

function fakeEl(tag) {
  return { tag, attrs: {}, dataset: {}, children: [], textContent: '', className: '',
    setAttribute(n, v) { this.attrs[n] = String(v); }, appendChild(c) { this.children.push(c); return c; } };
}
const walk = (el, out = []) => { out.push(el); (el.children || []).forEach(c => walk(c, out)); return out; };

test('mini gauge: the account appears only inside the tooltip, never on the face', () => {
  const I = loadIdentity();
  // The gauges are drawn into #usage-mini-gauges, the only part a refresh
  // rebuilds; the host carries them and the drag/collapse controls (#28602).
  const gauges = { kids: [], contains: () => false, replaceChildren(...k) { this.kids = k; } };
  const host = { hidden: true, kids: [gauges], addEventListener() {}, style: { setProperty() {}, removeProperty() {} }, classList: { add() {}, toggle() {} },
    contains: () => false, replaceChildren(...k) { this.kids = k; }, getBoundingClientRect: () => ({ left: 0, top: 0, width: 0, height: 0, bottom: 0 }) };
  const ctx = vm.createContext({
    document: { activeElement: null, getElementById: id => (id === 'usage-mini' ? host : id === 'usage-mini-gauges' ? gauges : null), querySelector: () => null,
      createElement: fakeEl, createElementNS: (ns, tag) => fakeEl(tag), createTextNode: t => ({ textContent: t }) },
    window: { innerHeight: 900, addEventListener() {}, matchMedia: () => ({ matches: true }) },
    subscriptionGaugeOwner: () => true,
    subscriptionGaugeOverviewEnabled: () => true,
    subscriptionGaugeCurrentModel: () => ({ shown: true, rows: [{ provider: 'anthropic', name: 'Claude', state: 'reading',
      account: { login: 'owner@example.com', id: '8f3c', method: '' },
      dials: [{ id: 'weekly_all', shortName: '', label: 'Weekly', pctLeft: 12, resetsAt: '' }] }] }),
    accountIdentityText: I.text,
  });
  vm.runInContext(read('usage-mini-place.js') + '\n' + read('usage-mini.js') + '\nrenderUsageMini();', ctx);
  const btn = gauges.kids[0];
  const tip = btn.children.find(c => c.className === 'usage-mini__tip');
  const inTip = new Set(walk(tip));
  const face = walk(btn).filter(n => !inTip.has(n)).map(n => n.textContent || '').join('');
  assert.ok(!face.includes('owner@example.com'), 'never on the gauge face');
  assert.ok(walk(tip).some(n => n.className === 'usage-mini__account' && n.textContent === 'owner@example.com (ID 8f3c)'), 'in the tooltip');
});
// The mini gauge tooltip (operator layout): "Claude · 63% remaining · resets
// …" on one line, the account login and ID on the next. The account rides on
// the same headroom response as the Overview rows: the server includes
// `accounts` only for owner and write-access viewers, so a read-only or
// anonymous viewer's response has none and the tooltip has no account line
// and no placeholder.
function miniTooltip(headroom) {
  const I = loadIdentity();
  const model = gaugeModel();
  const gauges = { kids: [], contains: () => false, replaceChildren(...k) { this.kids = k; } };
  const host = { hidden: true, kids: [gauges], addEventListener() {}, style: { setProperty() {}, removeProperty() {} }, classList: { add() {}, toggle() {} },
    contains: () => false, replaceChildren(...k) { this.kids = k; }, getBoundingClientRect: () => ({ left: 0, top: 0, width: 0, height: 0, bottom: 0 }) };
  const ctx = vm.createContext({
    document: { activeElement: null, getElementById: id => (id === 'usage-mini' ? host : id === 'usage-mini-gauges' ? gauges : null), querySelector: () => null,
      createElement: fakeEl, createElementNS: (ns, tag) => fakeEl(tag), createTextNode: t => ({ textContent: t }) },
    window: { innerHeight: 900, addEventListener() {}, matchMedia: () => ({ matches: true }) },
    subscriptionGaugeOwner: () => true,
    subscriptionGaugeOverviewEnabled: () => true,
    subscriptionGaugeCurrentModel: () => model(headroom, Date.parse('2026-12-01T18:00:00Z')),
    formatDashboardDateTime: iso => 'at ' + iso.slice(0, 10),
    accountIdentityText: I.text,
  });
  vm.runInContext(read('usage-mini-place.js') + '\n' + read('usage-mini.js') + '\nrenderUsageMini();', ctx);
  const tip = gauges.kids[0].children.find(c => c.className === 'usage-mini__tip');
  const lineText = (n) => walk(n).filter(x => !(x.children && x.children.length)).map(x => x.textContent || '').join('');
  return tip.children.map(lineText);
}

const MINI_HEADROOM = {
  used_by: { anthropic: ['fixer'] },
  providers: [{ provider: 'anthropic', captured_at: '2026-12-01T17:59:00Z', limits: [
    { id: 'weekly_all', kind: 'weekly', pct_remaining: 63, duration_mins: 10080, resets_at: '2026-12-04T22:59:00Z' }] }],
};

test('mini tooltip: owner and write viewers get the account on the line under the usage line', () => {
  for (const viewer of ['owner', 'write']) {
    const lines = miniTooltip(Object.assign({ accounts: { anthropic: { login: 'owner@example.com', id: '8f3c' } } }, MINI_HEADROOM));
    assert.deepEqual(lines, ['Claude · 63% remaining · resets at 2026-12-04', 'owner@example.com (ID 8f3c)'], viewer);
  }
});

test('mini tooltip: read-only and anonymous viewers get no account line and no placeholder', () => {
  for (const viewer of ['read-only', 'anonymous']) {
    const lines = miniTooltip(MINI_HEADROOM);
    assert.deepEqual(lines, ['Claude · 63% remaining · resets at 2026-12-04'], viewer);
  }
});

// #20967: CLI backends hive does not measure show their own sign-in, and
// gateway agents show their route and the labels hive's config records.
test('agent card line: CLI backend sign-ins and gateway routes', () => {
  const I = loadIdentity();
  const gh = { login: 'hive-app[bot]', id: '280983584' };
  const data = {
    agents: {
      oc: { github: gh, provider: 'opencode', account: { login: 'oc@example.com', id: 'acct-oc-1' } },
      gooser: { github: gh, provider: 'goose', account: { method: 'api-key' } },
      corp: { github: gh, gateway: { name: 'corp', kind: 'openrouter', host: 'openrouter.ai', model: 'anthropic/claude-sonnet-4', label: 'Team key', token: 'sk-or-SECRET' } },
      wx: { github: gh, gateway: { name: 'wx', kind: 'watsonx', model: 'ibm/granite-3', project: 'proj-1' } },
      lite: { github: gh, gateway: { name: 'litellm', kind: 'litellm' } },
      bad: { github: gh, gateway: { kind: 'vllm', host: '<img src=x onerror=alert(1)>' } },
      hostile: { gateway: { name: '<img src=x onerror=alert(1)>' } },
    },
  };
  assert.match(I.line('oc', data), /OpenCode: oc@example\.com \(ID acct-oc-1\)/);
  assert.match(I.line('gooser', data), /Goose: API key \(no account login\)/);
  const corp = I.line('corp', data);
  assert.match(corp, /Gateway: corp \(openrouter\), model anthropic\/claude-sonnet-4 at openrouter\.ai, key Team key/);
  assert.ok(!corp.includes('SECRET'), 'unknown gateway fields are never shown');
  assert.match(I.line('wx', data), /Gateway: wx \(watsonx\), model ibm\/granite-3, project proj-1/);
  assert.match(I.line('lite', data), /Gateway: litellm</, 'a kind equal to the name is not repeated');
  assert.ok(!I.line('bad', data).includes('Gateway'), 'a gateway without a name shows nothing');
  assert.ok(!I.line('hostile', data).includes('<img'), 'gateway fields are escaped');
});
