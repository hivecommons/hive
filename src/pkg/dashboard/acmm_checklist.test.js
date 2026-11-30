const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
const start = html.indexOf('    // Keep the current pack\'s declared requirements visible');
const end = html.indexOf('    function render(data)', start);
assert.ok(start >= 0 && end > start);
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

function harness(fetch) {
  const el = { hidden: true, innerHTML: '' };
  const overview = { visible: true, getClientRects() { return this.visible ? [{}] : []; } };
  const document = { hidden: false, getElementById: id => id === 'overview-section' ? overview : el };
  const window = { _hiveRole: 'owner' };
  const intervals = {};
  const set = (key, fn) => { intervals[key] = fn; };
  const clear = key => { delete intervals[key]; };
  const checklist = new Function('document', 'window', 'fetch', 'esc', 'DASHBOARD_INTERVALS', 'dashboardSetInterval', 'dashboardClearInterval',
    html.slice(start, end) + '\nreturn { updateACMMChecklist };')(document, window, fetch, esc, intervals, set, clear);
  return { el, overview, document, window, intervals, checklist };
}
const flush = () => new Promise(resolve => setImmediate(resolve));

test('current level checklist follows fresh preflight without a reload', async () => {
  let reply = { ready: false, unmet: [
    { reason: 'Input classifier needs an endpoint', settings: 'Security', anchor: '#config/governor/Security/ioscan.classifier' },
    { reason: 'Trajectory Review needs a reviewer', settings: 'Features', anchor: '#config/governor/Features/governor.trajectory.endpoint' },
  ] };
  const calls = [];
  const h = harness(async url => { calls.push(url); return { ok: true, json: async () => reply }; });
  h.checklist.updateACMMChecklist(5);
  await flush();
  assert.equal(h.el.hidden, false);
  assert.match(h.el.innerHTML, /Input classifier needs an endpoint/);
  assert.match(h.el.innerHTML, /Trajectory Review needs a reviewer/);
  assert.match(h.el.innerHTML, /href="#config\/governor\/Security\/ioscan.classifier"/);
  assert.match(h.el.innerHTML, /href="#config\/governor\/Features\/governor.trajectory.endpoint"/);
  reply = { ready: true, unmet: [] };
  await h.intervals['acmm-checklist']();
  assert.equal(h.el.hidden, true);
  assert.equal(h.el.innerHTML, '');
  assert.deepEqual(calls, ['/api/packs/5/preflight', '/api/packs/5/preflight']);
});

test('polling follows owner access, visibility and forbidden responses', async () => {
  let calls = 0;
  let status = 200;
  const h = harness(async () => { calls++; return { ok: status === 200, status, json: async () => ({ ready: true }) }; });
  h.window._hiveRole = 'read';
  h.checklist.updateACMMChecklist(5);
  assert.equal(calls, 0);
  assert.equal(h.intervals['acmm-checklist'], undefined);
  h.window._hiveRole = 'owner';
  h.window._hiveRoleListeners[0]();
  await flush();
  assert.equal(calls, 1);
  h.document.hidden = true;
  await h.intervals['acmm-checklist']();
  h.document.hidden = false;
  h.overview.visible = false;
  await h.intervals['acmm-checklist']();
  assert.equal(calls, 1);
  h.overview.visible = true;
  status = 403;
  await h.intervals['acmm-checklist']();
  assert.equal(calls, 2);
  assert.equal(h.intervals['acmm-checklist'], undefined);
  h.checklist.updateACMMChecklist(5);
  assert.equal(calls, 2);
  status = 200;
  h.window._hiveRoleListeners[0]();
  await flush();
  assert.equal(calls, 3);
  h.window._hiveRole = 'merger';
  h.window._hiveRoleListeners[0]();
  assert.equal(h.intervals['acmm-checklist'], undefined);
});

test('stale preflight responses cannot restore an old level', async () => {
  const pending = [];
  const h = harness(() => new Promise(resolve => pending.push(resolve)));
  h.checklist.updateACMMChecklist(5);
  h.checklist.updateACMMChecklist(6);
  pending[1]({ ok: true, json: async () => ({ ready: false, unmet: [{ reason: 'current' }] }) });
  await flush();
  pending[0]({ ok: false, status: 403 });
  await flush();
  assert.match(h.el.innerHTML, /current/);
  assert.ok(h.intervals['acmm-checklist']);
});
