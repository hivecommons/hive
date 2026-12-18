// Drain mode UI (hivecommons/hive#22468): engage, release, the Resume alert and
// the toggle reflecting server state after a conflicting second click.
// Executes the shipped functions in a vm against a tiny fake DOM and a fake
// /api/producers/hold; no browser or Go process is started.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const fn = (file, name) => {
  const found = source(file).match(new RegExp('(?:async )?function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name);
  return found[0];
};

function makeRoot(durationValue, reasonValue) {
  const toggle = { checked: false, disabled: false };
  const until = { hidden: true, textContent: '' };
  const select = { value: durationValue };
  const reason = { value: reasonValue };
  const classes = new Set();
  const root = {
    classes, toggle, until,
    classList: { toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)) },
    querySelector: sel => ({
      '.oc-drain-toggle input': toggle, '.oc-drain-until': until,
      'select': select, 'input[type="text"]': reason,
    })[sel] || null,
  };
  toggle.closest = () => root;
  return root;
}

// server models /api/producers/hold. conflict: the next POST fails with 409.
function load() {
  const server = { state: { engaged: false, until: '', reason: '', saved_count: 0 }, posts: [], conflict: false };
  const resp = (status, body) => ({
    ok: status >= 200 && status < 300, status,
    json: async () => body, text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
  });
  const fetch = async (url, opts) => {
    assert.equal(url, '/api/producers/hold');
    if (!opts || !opts.method) return resp(200, server.state);
    const body = JSON.parse(opts.body);
    server.posts.push(body);
    if (server.conflict) { server.conflict = false; return resp(409, 'conflict'); }
    if (body.action === 'hold' && !server.state.engaged) {
      server.state = { engaged: true, until: body.for_s ? '2026-12-09T06:00:00Z' : '', reason: body.reason || '', saved_count: 8 };
    } else if (body.action === 'release') {
      server.state = { engaged: false, until: '', reason: '', saved_count: 0 };
    }
    return resp(200, server.state);
  };
  const sidebar = makeRoot('7200', ' maintenance ');
  const settings = makeRoot('0', '');
  const banner = { style: {}, innerHTML: '', querySelector: () => null };
  const toasts = [];
  const document = {
    getElementById: id => (id === 'system-alerts-banner' ? banner : null),
    querySelectorAll: sel => { assert.equal(sel, '.oc-drain'); return [sidebar, settings]; },
  };
  const ctx = vm.createContext({
    document, console, fetch, Date, parseInt, isNaN, JSON,
    window: { _drainState: null },
    sessionStorage: { getItem: () => null },
    esc: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    showToast: (m, kind) => toasts.push([kind, m]),
    formatDashboardDateTime: (d, o, iso) => 'T:' + iso,
    linkifyGitHubRefs: s => s, onboardingGuideTipHtml: () => '', stopSystemAlertLinkClicks: () => {},
    refreshStatus: () => {}, ocUpdateSidebarAgents: () => {},
  });
  vm.runInContext('let _drainStateFetchedAt = 0;', ctx);
  for (const [file, name] of [['sidebar', 'ocDrainRender'], ['sidebar', 'ocDrainFormatUntil'], ['sidebar', 'ocRefreshDrainState'],
    ['sidebar', 'toggleDrainMode'], ['sidebar', 'drainControlHtml'], ['banners', 'renderSystemAlerts'], ['banners', 'resumeProducerHold']]) {
    vm.runInContext(fn(file, name), ctx);
  }
  return { ctx, server, sidebar, settings, banner, toasts };
}

test('engage sends the selected duration and trimmed reason, then shows the server until-time inline', async () => {
  const { ctx, server, sidebar, settings, toasts } = load();
  sidebar.toggle.checked = true; // the click
  await ctx.toggleDrainMode(sidebar.toggle);
  assert.deepEqual(server.posts, [{ action: 'hold', for_s: 7200, reason: 'maintenance' }]);
  for (const root of [sidebar, settings]) {
    assert.equal(root.toggle.checked, true);
    assert.equal(root.until.hidden, false);
    assert.equal(root.until.textContent, 'until T:2026-12-09T06:00:00Z');
    assert.ok(root.classes.has('drain-engaged'));
  }
  assert.equal(sidebar.toggle.disabled, false);
  assert.deepEqual(toasts[0][0], 'success');
});

test('"until off" sends no for_s and shows "until off"', async () => {
  const { ctx, server, settings } = load();
  settings.toggle.checked = true;
  await ctx.toggleDrainMode(settings.toggle); // uses the Settings copy's own selector
  assert.deepEqual(server.posts, [{ action: 'hold' }]);
  assert.equal(settings.until.textContent, 'until off');
});

test('release clears the toggle and the until-time in both controls', async () => {
  const { ctx, server, sidebar, settings } = load();
  sidebar.toggle.checked = true;
  await ctx.toggleDrainMode(sidebar.toggle);
  settings.toggle.checked = false;
  await ctx.toggleDrainMode(settings.toggle);
  assert.deepEqual(server.posts[1], { action: 'release' });
  for (const root of [sidebar, settings]) {
    assert.equal(root.toggle.checked, false);
    assert.equal(root.until.hidden, true);
    assert.ok(!root.classes.has('drain-engaged'));
  }
});

test('producer-hold alert renders one Resume button; Resume releases and repaints', async () => {
  const { ctx, server, sidebar, banner } = load();
  ctx.renderSystemAlerts([{ id: 'producer-hold', severity: 'warning', message: 'Drain mode is on' }]);
  assert.equal((banner.innerHTML.match(/data-action="resumeProducerHold"/g) || []).length, 1);
  assert.match(banner.innerHTML, />Resume</);
  ctx.renderSystemAlerts([{ id: 'other', severity: 'warning', message: 'x' }]);
  assert.doesNotMatch(banner.innerHTML, /resumeProducerHold/);

  sidebar.toggle.checked = true;
  await ctx.toggleDrainMode(sidebar.toggle);
  await ctx.resumeProducerHold();
  assert.deepEqual(server.posts.at(-1), { action: 'release' });
  assert.equal(sidebar.toggle.checked, false);
});

test('a conflicting second click leaves the toggle on the server state, not the click', async () => {
  const { ctx, server, sidebar, settings, toasts } = load();
  // Another session already engaged; this tab still shows "off".
  server.state = { engaged: true, until: '', reason: 'other tab', saved_count: 8 };
  server.conflict = true;
  sidebar.toggle.checked = false; // user clicks to release, but the server rejects it
  await ctx.toggleDrainMode(sidebar.toggle);
  assert.equal(toasts.at(-1)[0], 'error');
  assert.equal(sidebar.toggle.checked, true, 'toggle follows the server (engaged), not the click');
  assert.equal(settings.toggle.checked, true);
  assert.equal(sidebar.until.textContent, 'until off');

  // And the reverse: user clicks engage while the server is not engaged and rejects.
  server.state = { engaged: false, until: '', reason: '', saved_count: 0 };
  server.conflict = true;
  sidebar.toggle.checked = true;
  await ctx.toggleDrainMode(sidebar.toggle);
  assert.equal(sidebar.toggle.checked, false);
  assert.equal(sidebar.until.hidden, true);
});

test('an idempotent second engage shows the first engage state', async () => {
  const { ctx, server, sidebar } = load();
  sidebar.toggle.checked = true;
  await ctx.toggleDrainMode(sidebar.toggle);
  const first = server.state;
  sidebar.toggle.checked = true;
  await ctx.toggleDrainMode(sidebar.toggle);
  assert.deepEqual(server.state, first);
  assert.equal(sidebar.until.textContent, 'until T:' + first.until);
});

test('Settings header control markup carries toggle, 2h/8h/until-off selector and reason', () => {
  const { ctx } = load();
  const html = ctx.drainControlHtml();
  assert.match(html, /data-change-action="toggleDrainMode"/);
  assert.match(html, /<option value="7200">2h<\/option><option value="28800">8h<\/option><option value="0">until off<\/option>/);
  assert.match(html, /placeholder="reason \(optional\)"/);
  assert.doesNotMatch(html, / checked/);
  ctx.window._drainState = { engaged: true, until: '2026-12-09T06:00:00Z' };
  assert.match(ctx.drainControlHtml(), /<input type="checkbox" checked /);
  assert.match(source('config-governor'), /\$\{drainControlHtml\(\)\}/);
});
