// The customers role gate: customer information is owner, merger and
// read-write only. The server refuses every customers route below
// read-write; these tests pin the page's half of the gate:
//   - the section and its nav item are hidden for a denied role by the
//     customers-role-denied class, which the user-toggleable hide-preference
//     path (dashboard-section-hidden) neither sets nor clears;
//   - a deep link for a denied role shows the explicit "not available for
//     your role" panel, never a list, a spinner or a half-rendered section;
//   - a denied role fires no request at all: no fetch, no poll;
//   - an allowed role is not falsely denied (a false deny is as bad as a
//     leak), and an unknown role fails closed until /api/role settles.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'customers.js'), 'utf8');

// Pull a top-level `[async] function name(...) {...}` out of the source by
// brace matching, and a top-level `const NAME = ...;` by regex.
function fn(name) {
  let start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  if (src.slice(start - 'async '.length, start) === 'async ') start -= 'async '.length;
  let i = src.indexOf('{', src.indexOf(')', start));
  let depth = 0;
  for (; i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}

function constant(name) {
  const m = src.match(new RegExp('const ' + name + ' = [^;]+;'));
  assert.ok(m, name + ' not found');
  return m[0];
}

const NAMES = [
  'customersIsEnabled', 'customersRoleKnown', 'customersViewerAllowed', 'customersRoleDenied', 'customersDeepLinked',
  'customersApplyVisibility', 'customersRevealDeniedPanel', 'fetchCustomers', 'customersStartPolling',
  'customersOnRoleReady', 'renderCustomers',
];

// makeEnv builds the page around one viewer: a section element with a
// class-list recorder, a nav item, the panel host, and a location. The
// dashboard helpers the gate consults are stubs that record into ctx, so
// the tests can tell the role gate from the hide-preference path apart.
function makeEnv(role, hash, opts) {
  opts = opts || {};
  const ctx = {
    scheduled: 0, intervals: 0, fetches: 0, scrolled: 0, layoutApplied: 0,
    summaries: [], hiddenPrefs: [], userHid: !!opts.userHid,
  };
  const classes = new Set();
  const section = {
    hidden: true,
    classes,
    classList: {
      toggle(name, on) { if (on) classes.add(name); else classes.delete(name); },
      contains(name) { return classes.has(name); },
    },
    scrollIntoView() { ctx.scrolled++; },
  };
  const nav = { hidden: true };
  const host = { innerHTML: '', querySelector: () => null, querySelectorAll: () => [], contains: () => false };
  const doc = {
    getElementById: (id) => (id === 'customers-section' ? section : id === 'customers-panel' ? host : null),
    querySelector: (sel) => (sel === '.oc-nav-item[data-section="customers-section"]' ? nav : null),
  };
  const win = {
    _hiveRole: role,
    _hiveRoleSettled: opts.settled !== false,
    _customersEnabled: opts.enabled === true,
  };
  const location = { hash: hash || '' };
  const fetchImpl = (url) => {
    ctx.fetches++;
    if (opts.fetchFails) return Promise.reject(new TypeError('network'));
    return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve({ enabled: true, full: true, me: null, people: [], suggestions: [] }) });
  };
  const body = [
    'let _customersData = null; let _customersError = ""; let _customersPollStarted = false;',
    'let _customersUi = { open: {}, expanded: {}, picker: "", profilePicker: false, focusRow: "", anchorRow: "", revealRow: "" };',
    constant('CUSTOMERS_ROLE_DENIED_CLASS'),
    constant('CUSTOMERS_ROLE_DENIED_OPEN_CLASS'),
    constant('CUSTOMERS_ROLE_DENIED_TEXT'),
    constant('CUSTOMERS_POLL_MS'),
    constant('CUSTOMERS_ANCHOR_MIN_DELTA_PX'),
    // The real rank table from governor-view.js, so the tier comparison is
    // the page's own, not a test re-implementation.
    'function dashboardRoleAtLeast(role, tier) { const rank = { "read": 1, "read-write": 2, "merger": 3, "owner": 4 }; return (rank[role] || 0) >= (rank[tier] || 0); }',
    'function escapeHtml(s) { return String(s == null ? "" : s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }',
    'function refreshSectionCardShell() {}',
    'function setSectionSummary(id, s) { ctx.summaries.push(s); }',
    // renderCustomers' happy-path helpers: stubbed, the tests only drive the
    // deny branch and the fetch bookkeeping.
    'function customersSummaryText() { return ""; }',
    'function customersListHtml() { return ""; }',
    'function customersRowEl() { return null; }',
    'function customersKeepRow() {}',
    'function customersRevealRow() {}',
    'function dashboardScheduleWork(name, f) { ctx.scheduled++; return Promise.resolve(); }',
    'function dashboardSetInterval(name, f, ms) { ctx.intervals++; }',
    'function dashboardApplyLayout() { ctx.layoutApplied++; }',
    'function dashboardLayoutNormalize(x) { return x; }',
    'function dashboardLayoutRead() { return { main: [] }; }',
    // The hide-preference path: what the sidebar's hide/unhide toggle uses.
    'function dashboardSectionHidden(id) { return ctx.userHid; }',
    'function dashboardSetSectionHidden(id, hidden) { ctx.hiddenPrefs.push([id, hidden]); ctx.userHid = hidden; }',
    ...NAMES.map(fn),
    'return { customersRoleKnown, customersViewerAllowed, customersRoleDenied, customersDeepLinked, customersApplyVisibility, customersRevealDeniedPanel, fetchCustomers, customersStartPolling, customersOnRoleReady, renderCustomers, state: () => ({ data: _customersData, error: _customersError, pollStarted: _customersPollStarted }) };',
  ].join('\n');
  const api = new Function('window', 'document', 'location', 'fetch', 'ctx', body)(win, doc, location, fetchImpl, ctx);
  api.section = section;
  api.nav = nav;
  api.host = host;
  return { api, ctx, section, nav, host, win };
}

const flush = () => new Promise(r => setImmediate(r));

test('a role below read-write hides the section and its nav item by the role-gated class', () => {
  for (const role of ['read', 'view-only', 'viewer', '']) {
    const { api, section, nav } = makeEnv(role, '');
    api.customersApplyVisibility();
    assert.ok(section.classList.contains('customers-role-denied'), role + ': the denied class is missing');
    assert.ok(!section.classList.contains('customers-role-denied-open'), role + ': not deep-linked, so no reveal class');
    assert.strictEqual(section.hidden, true, role + ': the section must be hidden');
    assert.strictEqual(nav.hidden, true, role + ': the nav item must be hidden');
  }
});

test('the role gate is independent of the layout hide-preference path', () => {
  // The viewer had hidden the section through the sidebar toggle
  // (dashboard-section-hidden). The role gate does not read or clear that
  // preference, and the preference cannot unhide a denied section.
  const { api, ctx, section, nav } = makeEnv('read', '', { userHid: true });
  api.customersApplyVisibility();
  assert.ok(section.classList.contains('customers-role-denied'), 'the denied class is missing with the hide-preference on');
  assert.strictEqual(section.hidden, true, 'the hide-preference path unhid a denied section');
  assert.strictEqual(ctx.hiddenPrefs.length, 0, 'applying visibility wrote to the hide-preference store');
  // The viewer unhides the section from the sidebar (the preference path
  // alone): the role gate keeps the section hidden.
  ctx.userHid = false;
  api.customersApplyVisibility();
  assert.ok(section.classList.contains('customers-role-denied'), 'the denied class is gone after the preference toggle');
  assert.strictEqual(section.hidden, true, 'toggling the hide-preference revealed a denied section');
  assert.strictEqual(nav.hidden, true, 'toggling the hide-preference revealed the nav item');
  // The denied class is never the preference class.
  assert.ok(!section.classList.contains('dashboard-section-hidden'), 'the gate must not reuse the preference class');
});

test('a deep link for a denied role shows the explicit panel, not a list or a spinner', () => {
  const { api, ctx, section, host } = makeEnv('read', '#section-customers-section', { userHid: true });
  assert.strictEqual(api.customersDeepLinked(), true, 'the hash is the deep link');
  api.customersOnRoleReady();
  assert.strictEqual(section.hidden, false, 'the section was not shown on an explicit visit');
  assert.ok(section.classList.contains('customers-role-denied'), 'the denied class is missing');
  assert.ok(section.classList.contains('customers-role-denied-open'), 'the reveal class is missing');
  assert.ok(host.innerHTML.includes('Customers are not available for your role.'), 'the panel does not say why: ' + host.innerHTML);
  assert.ok(host.innerHTML.startsWith('<p class="empty-dashed">'), 'the panel is not the one explicit line: ' + host.innerHTML);
  assert.ok(!host.innerHTML.includes('customers-card'), 'the panel rendered list markup');
  assert.ok(!host.innerHTML.includes('Loading'), 'the panel left a spinner up');
  assert.ok(ctx.summaries.includes('unavailable'), 'the section summary counts or names something: ' + ctx.summaries);
  assert.strictEqual(ctx.scrolled, 1, 'the panel was not brought into view');
  assert.strictEqual(ctx.fetches, 0, 'the visit fired a request');
  // The viewer's own hide-preference is cleared, exactly like ocNavigate
  // unhides a section it is asked to show.
  assert.ok(ctx.hiddenPrefs.some(([id, hidden]) => id === 'customers-section' && hidden === false), 'the hide-preference was left in place: ' + JSON.stringify(ctx.hiddenPrefs));
});

test('a deep link without the query string still counts, with a query it still counts', () => {
  assert.strictEqual(makeEnv('read', '#section-customers-section?x=1').api.customersDeepLinked(), true, 'a query after the route must not break the deep link');
  assert.strictEqual(makeEnv('read', '#section-review-queue-section').api.customersDeepLinked(), false, 'another section is not the customers deep link');
  assert.strictEqual(makeEnv('read', '').api.customersDeepLinked(), false, 'no hash is not a deep link');
});

test('a denied role fires no request: no fetch, no poll', async () => {
  const { api, ctx } = makeEnv('read', '');
  api.customersStartPolling();
  assert.strictEqual(ctx.scheduled, 0, 'the work was scheduled for a denied role');
  assert.strictEqual(ctx.intervals, 0, 'the poll interval was armed for a denied role');
  api.customersOnRoleReady();
  assert.strictEqual(ctx.scheduled, 0, 'role ready scheduled work for a denied role');
  await api.fetchCustomers();
  assert.strictEqual(ctx.fetches, 0, 'fetchCustomers asked the server for a denied role');
  assert.strictEqual(api.state().pollStarted, false, 'the poll flag was set for a denied role');
});

test('an allowed role is not falsely denied', async () => {
  for (const role of ['read-write', 'merger', 'owner']) {
    const { api, ctx, section, nav } = makeEnv(role, '', { enabled: true });
    assert.strictEqual(api.customersViewerAllowed(), true, role + ' is falsely denied');
    api.customersOnRoleReady();
    assert.strictEqual(ctx.scheduled, 1, role + ': the work was not scheduled');
    assert.strictEqual(ctx.intervals, 1, role + ': the poll interval was not armed');
    await api.fetchCustomers();
    assert.strictEqual(ctx.fetches, 1, role + ': the fetch was not made');
    assert.strictEqual(section.hidden, false, role + ': the section stayed hidden after the feature answered on');
    assert.strictEqual(nav.hidden, false, role + ': the nav item stayed hidden');
    assert.ok(!section.classList.contains('customers-role-denied'), role + ': the denied class is set');
    assert.strictEqual(api.state().error, '', role + ': a spurious error was recorded');
  }
});

test('an unknown role fails closed until /api/role settles', () => {
  const unknown = makeEnv(undefined, '', { settled: true }); // role resolution gave up
  assert.strictEqual(unknown.api.customersRoleKnown(), true, 'a settled failure must count as known');
  assert.strictEqual(unknown.api.customersViewerAllowed(), false, 'an unresolved role must not pass');
  unknown.api.customersApplyVisibility();
  assert.ok(unknown.section.classList.contains('customers-role-denied'), 'an unresolved role was not denied');

  const pending = makeEnv(undefined, '', { settled: false }); // still loading
  assert.strictEqual(pending.api.customersRoleKnown(), false, 'the role counted as known before it settled');
  pending.api.customersApplyVisibility();
  assert.strictEqual(pending.section.hidden, true, 'the section showed before the role settled');
  assert.ok(!pending.section.classList.contains('customers-role-denied'), 'the denied class was set before the role settled');
  assert.strictEqual(pending.api.customersViewerAllowed(), false, 'a pending role must not pass');
});
