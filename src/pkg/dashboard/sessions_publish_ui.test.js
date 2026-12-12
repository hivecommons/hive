// Sessions: the Publish action (#22045). With dashboard.sessions.publish on
// (GET /api/sessions -> publish: true) the session menu offers "Publish spec…",
// which posts the handed-over request's name to
// POST /api/sessions/{id}/publish-request and shows what was filed; with it
// off the action is absent. These tests drive the shipped code (cut out of the
// generated dashboard) with fakes for the API, the prompt and the toast.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const helpersStart = html.indexOf('const SESSIONS_API');
const helpersEnd = html.indexOf('// ── Storage conveniences');
assert.ok(helpersStart >= 0 && helpersEnd > helpersStart, 'sessions helper block not found in index.html');
const headStart = html.indexOf('function sessionsKeyboardHtml(');
const headEnd = html.indexOf('// The pending Send queue');
assert.ok(headStart > helpersEnd && headEnd > headStart, 'session header block not found in index.html');
const publishStart = html.indexOf('// ── Publish ──');
const publishEnd = html.indexOf('// ── Input bar ──');
assert.ok(publishStart > headEnd && publishEnd > publishStart, 'publish block not found in index.html');

const esc = (s) => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');

// load builds one sandbox from the helper, header and publish blocks. api is
// what the fake sessionsApi answers; prompt is what the name dialog returns.
function load(data, opts) {
  const o = opts || {};
  const toasts = [];
  const calls = [];
  const prompts = [];
  const opened = [];
  const body = html.slice(helpersStart, helpersEnd) + '\n' + html.slice(headStart, headEnd) + '\n' + html.slice(publishStart, publishEnd)
    + '\nreturn { sessionsCanPublish, sessionsCheckPublishName, sessionsPublishResultText, sessionsHeaderHtml, sessionsPublish, sessionsPublishRequestNames,'
    + ' setData: (d) => { _sessionsData = d; }, setRole: (r, u) => { _sessionsRole = r; _sessionsUser = u; } };';
  const win = { open: (url, target, features) => opened.push([url, target, features]) };
  const fn = new Function('window', 'esc', 'showToast', 'hivePrompt', 'sessionsApi', body);
  const h = fn(win, esc,
    (msg, type, extra) => toasts.push({ msg, type, extra }),
    (cfg) => { prompts.push(cfg); return Promise.resolve(o.prompt === undefined ? 'my-spec' : o.prompt); },
    (p, method, b) => { calls.push([p, method, b]); return o.api ? o.api(p, method, b) : Promise.resolve({ ok: true, requests: ['my-spec'], publish: {} }); });
  h.setData(data);
  h.setRole(o.role === undefined ? 'read-write' : o.role, o.user === undefined ? 'alice' : o.user);
  return { h, toasts, calls, prompts, opened };
}

const S = (extra) => Object.assign({ id: 'abc123', name: 'spec', group: '', vendor: 'claude', creator: 'alice', status: 'running', workspace_repo: 'org/repo' }, extra || {});
const D = (publish, sessions) => ({ enabled: true, sessions: sessions || [S()], vendors: [], limits: {}, workspace: {}, publish });

test('enabled: the session menu offers Publish spec, which calls publish-request and shows the RFC', async () => {
  const filed = { repo: 'org/repo', push: { branch: 'hive-session/abc123', commit: 'deadbeef' }, rfc: { number: 42, url: 'https://github.com/org/repo/issues/42', existed: false }, children: [{ number: 43 }, { number: 44 }] };
  const env = load(D(true), { api: (p, method) => Promise.resolve(method === 'GET' ? { ok: true, requests: ['my-spec', 'other-spec'] } : { ok: true, publish: filed }) });
  assert.match(env.h.sessionsHeaderHtml(S()), /data-action="sessionsPublish" data-arg0="abc123"[^>]*>Publish spec…</);

  await env.h.sessionsPublish('abc123');
  assert.strictEqual(env.prompts.length, 1);
  assert.strictEqual(env.prompts[0].validate('ok-name'), true);
  assert.deepStrictEqual(env.prompts[0].options, [{ value: 'my-spec', label: '' }, { value: 'other-spec', label: '' }]);
  assert.strictEqual(env.prompts[0].defaultValue, '');
  assert.match(env.prompts[0].label, /publish-my-spec\.json/);
  assert.match(env.prompts[0].label, /publish-other-spec\.json/);
  assert.deepStrictEqual(env.calls, [['/abc123/publish-requests', 'GET', undefined], ['/abc123/publish-request', 'POST', { name: 'my-spec' }]]);
  assert.strictEqual(env.toasts.length, 1);
  assert.strictEqual(env.toasts[0].type, 'success');
  assert.strictEqual(env.toasts[0].msg, 'Published to org/repo: RFC #42 and 2 child issues; pushed hive-session/abc123.');
  assert.strictEqual(env.toasts[0].extra.actionLabel, 'Open RFC');
  env.toasts[0].extra.onAction();
  assert.deepStrictEqual(env.opened, [['https://github.com/org/repo/issues/42', '_blank', 'noopener']]);
});

test('enabled: a refusal or failure toasts the server error; a cancelled prompt posts nothing', async () => {
  const env = load(D(true), { api: (p, method) => method === 'GET' ? Promise.resolve({ ok: true, requests: ['my-spec'] }) : Promise.reject(new Error('no publish request "my-spec" in this session')) });
  await env.h.sessionsPublish('abc123');
  assert.deepStrictEqual(env.toasts.map((t) => [t.msg, t.type]), [['Could not publish: no publish request "my-spec" in this session', 'error']]);
  assert.strictEqual(env.prompts[0].defaultValue, 'my-spec', 'a single handed-over request is prefilled');

  const cancelled = load(D(true), { prompt: null });
  await cancelled.h.sessionsPublish('abc123');
  assert.deepStrictEqual(cancelled.calls, [['/abc123/publish-requests', 'GET', undefined]]);
  assert.deepStrictEqual(cancelled.toasts, []);
});

test('enabled: no handed-over request says so plainly and posts nothing', async () => {
  const env = load(D(true), { api: () => Promise.resolve({ ok: true, requests: [] }) });
  await env.h.sessionsPublish('abc123');
  assert.deepStrictEqual(env.prompts, []);
  assert.deepStrictEqual(env.calls, [['/abc123/publish-requests', 'GET', undefined]]);
  assert.strictEqual(env.toasts.length, 1);
  assert.strictEqual(env.toasts[0].type, 'error');
  assert.match(env.toasts[0].msg, /has not handed over a spec yet/);
  assert.match(env.toasts[0].msg, /\.hive\/outbound\/publish-<name>\.json/);
  assert.deepStrictEqual(env.h.sessionsPublishRequestNames({ requests: ['ok-name', 'bad name', '', '../x'] }), ['ok-name']);
  assert.deepStrictEqual(env.h.sessionsPublishRequestNames(null), []);
  assert.deepStrictEqual(env.h.sessionsPublishRequestNames({}), []);
});

test('disabled: no Publish action in the menu and no request', async () => {
  for (const publish of [false, undefined]) {
    const env = load(D(publish));
    assert.doesNotMatch(env.h.sessionsHeaderHtml(S()), /sessionsPublish/);
    await env.h.sessionsPublish('abc123');
    assert.deepStrictEqual(env.prompts, []);
    assert.deepStrictEqual(env.calls, []);
  }
});

test('the action needs a writer who created the session and a session with a repository', () => {
  const { h } = load(D(true));
  const data = D(true);
  assert.strictEqual(h.sessionsCanPublish(data, 'owner', 'alice', S()), true);
  assert.strictEqual(h.sessionsCanPublish(data, 'read-write', '', S()), true, 'the server decides when the user is unknown');
  assert.strictEqual(h.sessionsCanPublish(data, 'read-write', 'alice', S({ status: 'ended' })), true);
  assert.strictEqual(h.sessionsCanPublish(data, 'read', 'alice', S()), false);
  assert.strictEqual(h.sessionsCanPublish(data, 'owner', 'bob', S()), false, 'owning the hive is not owning the session');
  assert.strictEqual(h.sessionsCanPublish(data, 'owner', 'alice', S({ workspace_repo: '' })), false);
  for (const status of ['preparing', 'failed', 'deleting']) assert.strictEqual(h.sessionsCanPublish(data, 'owner', 'alice', S({ status })), false);
  assert.strictEqual(h.sessionsCanPublish(D(false), 'owner', 'alice', S()), false);
  assert.strictEqual(h.sessionsCanPublish(data, 'owner', 'alice', null), false);
});

test('the name check matches the hive and the result text covers reused and branch-only publishes', () => {
  const { h } = load(D(true));
  assert.strictEqual(h.sessionsCheckPublishName('spec-1.v2_x'), true);
  for (const bad of ['', '  ', '-x', '../x', 'a/b', 'a b', 'x'.repeat(101)]) assert.strictEqual(typeof h.sessionsCheckPublishName(bad), 'string', bad);
  assert.strictEqual(h.sessionsPublishResultText({ repo: 'org/repo', rfc: { number: 7, existed: true }, children: [{}] }), 'Published to org/repo: RFC #7 (already open) and 1 child issue.');
  assert.strictEqual(h.sessionsPublishResultText(undefined), 'Published to the session\'s repository.');
});

test('the list flag reaches the section and the user comes from /api/role', () => {
  assert.match(html, /publish: data\.publish === true,/);
  assert.match(html, /_sessionsUser = data\.user \|\| '';/);
});
