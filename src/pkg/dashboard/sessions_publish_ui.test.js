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
// what the fake sessionsApi answers; prompt is what the name dialog returns;
// confirm is what hiveConfirm returns for sending hand-off instructions.
function load(data, opts) {
  const o = opts || {};
  const toasts = [];
  const calls = [];
  const prompts = [];
  const confirms = [];
  const alerts = [];
  const queueRefreshes = [];
  const opened = [];
  const body = html.slice(helpersStart, helpersEnd) + '\n' + html.slice(headStart, headEnd) + '\n' + html.slice(publishStart, publishEnd)
    + '\nreturn { sessionsCanPublish, sessionsCheckPublishName, sessionsPublishResultText, sessionsHeaderHtml, sessionsPublish, sessionsPublishRequestNames, sessionsPublishEmptyDialog, sessionsPublishGuidanceQueuedText,'
    + ' setData: (d) => { _sessionsData = d; }, setRole: (r, u) => { _sessionsRole = r; _sessionsUser = u; } };';
  const win = { open: (url, target, features) => opened.push([url, target, features]) };
  const sleeps = [];
  // Deterministic attempt ids starting with ATTEMPT and an instant timer, so a resolve loop
  // runs without waiting and its waits are counted.
  let nextByte = 0xab;
  const fakeCrypto = { getRandomValues: (a) => { a.fill(nextByte++); return a; } };
  const fakeTimeout = (cb, ms) => { sleeps.push(ms); cb(); };
  const fn = new Function('window', 'esc', 'showToast', 'hivePrompt', 'hiveConfirm', 'hiveAlert', 'sessionsRefreshQueueUI', 'sessionsApi', 'crypto', 'setTimeout', body);
  const h = fn(win, esc,
    (msg, type, extra) => toasts.push({ msg, type, extra }),
    (cfg) => {
      prompts.push(cfg);
      const v = o.prompt === undefined ? 'my-spec' : o.prompt;
      if (!v || !cfg.select) return Promise.resolve(v);
      return Promise.resolve({ value: v, select: o.select === undefined ? cfg.select.value : o.select });
    },
    (cfg) => { confirms.push(cfg); return Promise.resolve(!!o.confirm); },
    (msg, title) => { alerts.push({ msg, title }); return Promise.resolve(); },
    (s) => { queueRefreshes.push(s); },
    (p, method, b) => { calls.push([p, method, b]); return o.api ? o.api(p, method, b) : Promise.resolve({ ok: true, requests: ['my-spec'], publish: {} }); },
    fakeCrypto, fakeTimeout);
  h.setData(data);
  h.setRole(o.role === undefined ? 'read-write' : o.role, o.user === undefined ? 'alice' : o.user);
  return { h, toasts, calls, prompts, confirms, alerts, queueRefreshes, opened, sleeps };
}

const ATTEMPT = 'ab'.repeat(16);
// httpError is what sessionsApi throws for a non-2xx answer.
const httpError = (status, data) => Object.assign(new Error(data.error), { status, data });

const S = (extra) => Object.assign({ id: 'abc123', name: 'spec', group: '', vendor: 'claude', creator: 'alice', status: 'running', workspace_repo: 'org/repo' }, extra || {});
const D = (publish, sessions) => ({ enabled: true, sessions: sessions || [S()], vendors: [], limits: {}, workspace: {}, publish });

test('enabled: the session menu offers Publish spec, which calls publish-request and shows the RFC', async () => {
  const filed = { repo: 'org/repo', push: { branch: 'hive-session/abc123', commit: 'deadbeef' }, rfc: { number: 42, url: 'https://github.com/org/repo/issues/42', existed: false }, children: [{ number: 43 }, { number: 44 }] };
  const env = load(D(true), { api: (p, method) => Promise.resolve(method === 'GET' ? { ok: true, requests: ['my-spec', 'other-spec'] } : { ok: true, publish: filed }) });
  assert.match(env.h.sessionsHeaderHtml(S()), /data-action="sessionsPublish" data-arg0="abc123"[^>]*>Publish spec…</);

  await env.h.sessionsPublish('abc123');
  assert.strictEqual(env.prompts.length, 1);
  assert.strictEqual(env.prompts[0].validate('ok-name'), true);
  assert.deepStrictEqual(env.prompts[0].choices, [{ value: 'my-spec', label: 'my-spec' }, { value: 'other-spec', label: 'other-spec' }]);
  assert.strictEqual(env.prompts[0].options, undefined, 'no free-text suggestions');
  assert.strictEqual(env.prompts[0].defaultValue, undefined);
  assert.strictEqual(env.prompts[0].select.value, 'rfc', 'a session saved before the choice defaults to RFC');
  assert.deepStrictEqual(env.prompts[0].select.options.map((k) => k.value), ['rfc', 'feature']);
  assert.deepStrictEqual(env.calls, [['/abc123/publish-requests', 'GET', undefined], ['/abc123/publish-request', 'POST', { name: 'my-spec', kind: 'rfc', attempt: ATTEMPT }]]);
  assert.strictEqual(env.toasts.length, 1);
  assert.strictEqual(env.toasts[0].type, 'success');
  assert.strictEqual(env.toasts[0].msg, 'Published to org/repo: RFC #42 and 2 child issues; pushed hive-session/abc123.');
  assert.strictEqual(env.toasts[0].extra.actionLabel, 'Open RFC');
  env.toasts[0].extra.onAction();
  assert.deepStrictEqual(env.opened, [['https://github.com/org/repo/issues/42', '_blank', 'noopener']]);
});

test('RFC children require confirmation before publishing; an RFC plan does not', async () => {
  for (const [preview, confirm, posts, warning] of [
    [{ children: 2, tasks: 0 }, false, false, /3 issues.*before.*approval/i],
    [{ children: 2, tasks: 0 }, true, true, /3 issues.*before.*approval/i],
    [{ children: 0, tasks: 2 }, false, true, null],
  ]) {
    const env = load(D(true), { confirm, api: (_p, method) => Promise.resolve(
      method === 'GET' ? { requests: ['my-spec'], previews: { 'my-spec': preview } } : { publish: {} }
    ) });
    await env.h.sessionsPublish('abc123');
    assert.match(env.prompts[0].choices[0].label, preview.children ? /3 issues now/ : /1 issue now/);
    if (warning) assert.match(env.confirms[0].message, warning);
    else assert.deepStrictEqual(env.confirms, []);
    assert.strictEqual(env.calls.some(([, method]) => method === 'POST'), posts);
    if (posts) assert.strictEqual(env.calls[1][2].immediate_issues, 1 + preview.children);
  }
});

test('feature preview accounts for the selected kind and only files children for a multi-task plan', async () => {
  for (const tasks of [1, 2]) {
    const env = load(D(true), { select: 'feature', api: (_p, method) => Promise.resolve(
      method === 'GET' ? { requests: ['my-spec'], previews: { 'my-spec': { children: 0, tasks } } } : { publish: {} }
    ) });
    await env.h.sessionsPublish('abc123');
    assert.match(env.prompts[0].choices[0].label, tasks === 1 ? /Feature: 1 issue now/ : /Feature: 3 issues now/);
    assert.deepStrictEqual(env.confirms, []);
    assert.strictEqual(env.calls[1][2].immediate_issues, tasks === 1 ? 1 : 3);
  }
});

test('enabled: a refusal or failure toasts the server error; a cancelled prompt posts nothing', async () => {
  const env = load(D(true), { api: (p, method) => method === 'GET' ? Promise.resolve({ ok: true, requests: ['my-spec'] }) : Promise.reject(httpError(400, { ok: false, error: 'no publish request "my-spec" in this session' })) });
  await env.h.sessionsPublish('abc123');
  assert.deepStrictEqual(env.toasts.map((t) => [t.msg, t.type]), [['Could not publish: no publish request "my-spec" in this session', 'error']]);
  assert.strictEqual(env.calls.length, 2, 'a refusal from the hive is final: no attempt lookup');
  assert.deepStrictEqual(env.prompts[0].choices, [{ value: 'my-spec', label: 'my-spec' }]);

  const cancelled = load(D(true), { prompt: null });
  await cancelled.h.sessionsPublish('abc123');
  assert.deepStrictEqual(cancelled.calls, [['/abc123/publish-requests', 'GET', undefined]]);
  assert.deepStrictEqual(cancelled.toasts, []);
});

test('enabled: no handed-over request shows the schema without citing old guidance, and lets a running session send hand-off instructions', async () => {
  const declined = load(D(true), { api: () => Promise.resolve({ ok: true, requests: [] }), confirm: false });
  await declined.h.sessionsPublish('abc123');
  assert.deepStrictEqual(declined.prompts, []);
  assert.deepStrictEqual(declined.alerts, []);
  assert.deepStrictEqual(declined.calls, [['/abc123/publish-requests', 'GET', undefined]]);
  assert.strictEqual(declined.confirms.length, 1);
  assert.strictEqual(declined.confirms[0].confirmLabel, 'Send hand-off instructions');
  assert.strictEqual(declined.confirms[0].danger, false);
  assert.match(declined.confirms[0].message, /has not handed over a spec yet/);
  assert.match(declined.confirms[0].message, /\.hive\/outbound\/publish-<name>\.json/);
  assert.match(declined.confirms[0].message, /\{"kind":"rfc","rfc":\{"title":"RFC: Widget export","body":"The spec\.\\n\\n<!-- spek:publish name=widget-export artifact_id=hive\/spec\/widget-export target=github -->"\}/);
  assert.match(declined.confirms[0].message, /"kind" is one string: "rfc" \(the default\)/);
  assert.match(declined.confirms[0].message, /at most 20 tasks/);
  assert.doesNotMatch(declined.confirms[0].message, /hand-off guidance describes/);
  assert.deepStrictEqual(declined.toasts, []);
  assert.deepStrictEqual(declined.h.sessionsPublishRequestNames({ requests: ['ok-name', 'bad name', '', '../x'] }), ['ok-name']);
  assert.deepStrictEqual(declined.h.sessionsPublishRequestNames(null), []);
  assert.deepStrictEqual(declined.h.sessionsPublishRequestNames({}), []);

  const queue = { length: 1, position: 1, items: [{ id: '1', user: 'alice', submit: true, bytes: 500, mine: true }] };
  const sent = load(D(true), {
    confirm: true,
    api: (p, method) => Promise.resolve(method === 'GET' ? { ok: true, requests: [] } : { ok: true, queued: { id: '1', position: 1 }, queue })
  });
  await sent.h.sessionsPublish('abc123');
  assert.deepStrictEqual(sent.calls, [['/abc123/publish-requests', 'GET', undefined], ['/abc123/publish-guidance', 'POST', {}]]);
  assert.strictEqual(sent.queueRefreshes.length, 1);
  assert.deepStrictEqual(sent.queueRefreshes[0].queue, queue);
  assert.deepStrictEqual(sent.toasts.map((t) => [t.msg, t.type]), [['Hand-off instructions sent to spec (delivered when the prompt is idle). Open Publish spec… again once it writes the file.', 'success']]);

  const failed = load(D(true), {
    confirm: true,
    api: (p, method) => method === 'GET' ? Promise.resolve({ ok: true, requests: [] }) : Promise.reject(new Error('session is not running'))
  });
  await failed.h.sessionsPublish('abc123');
  assert.deepStrictEqual(failed.toasts.map((t) => [t.msg, t.type]), [['Could not send hand-off instructions: session is not running', 'error']]);

  const ended = load(D(true, [S({ status: 'ended' })]), { api: () => Promise.resolve({ ok: true, requests: [] }), confirm: true });
  await ended.h.sessionsPublish('abc123');
  assert.deepStrictEqual(ended.confirms, []);
  assert.deepStrictEqual(ended.calls, [['/abc123/publish-requests', 'GET', undefined]]);
  assert.strictEqual(ended.alerts.length, 1);
  assert.match(ended.alerts[0].msg, /Resume the session/);
  assert.match(ended.alerts[0].msg, /\{"kind":"rfc","rfc":\{"title":"RFC: Widget export","body":"The spec\.\\n\\n<!-- spek:publish name=widget-export artifact_id=hive\/spec\/widget-export target=github -->"\}/);
  assert.match(ended.alerts[0].msg, /"kind" is one string: "rfc" \(the default\)/);
  assert.doesNotMatch(ended.alerts[0].msg, /hand-off guidance describes/);
});

test('a feature session defaults the dialog to feature and posts the chosen kind', async () => {
  const filed = { repo: 'org/repo', kind: 'feature', rfc: { number: 51, url: 'https://github.com/org/repo/issues/51' }, children: [{ number: 52 }, { number: 53 }] };
  const env = load(D(true, [S({ output: 'feature' })]), { api: (p, method) => Promise.resolve(method === 'GET' ? { ok: true, requests: ['my-spec'] } : { ok: true, publish: filed }) });
  await env.h.sessionsPublish('abc123');
  assert.strictEqual(env.prompts[0].select.value, 'feature');
  assert.deepStrictEqual(env.calls[1], ['/abc123/publish-request', 'POST', { name: 'my-spec', kind: 'feature', attempt: ATTEMPT }]);
  assert.strictEqual(env.toasts[0].msg, 'Published to org/repo: feature issue #51 and 2 child issues.');
  assert.strictEqual(env.toasts[0].extra.actionLabel, 'Open feature issue');

  const changed = load(D(true, [S({ output: 'rfc' })]), { select: 'feature', api: (p, method) => Promise.resolve(method === 'GET' ? { ok: true, requests: ['my-spec'] } : { ok: true, publish: filed }) });
  await changed.h.sessionsPublish('abc123');
  assert.strictEqual(changed.prompts[0].select.value, 'rfc', 'the dialog opens on the session choice');
  assert.deepStrictEqual(changed.calls[1], ['/abc123/publish-request', 'POST', { name: 'my-spec', kind: 'feature', attempt: ATTEMPT }], 'the choice can change at publish time');
});

test('the owner must confirm the named workflow files before a new publish attempt', async () => {
  const changes = { commit: 'a'.repeat(40), files: ['.github/workflows/ci.yml', '.github/workflows/release.yml'] };
  for (const confirm of [false, true]) {
    const env = load(D(true), {
      role: 'owner', confirm, select: 'feature',
      api: (_p, method, body) => {
        if (method === 'GET') return Promise.resolve({ requests: ['my-spec'], previews: { 'my-spec': { children: 0, tasks: 2 } } });
        if (body.confirm_workflows) return Promise.resolve({ publish: {} });
        return Promise.reject(httpError(409, { error: 'confirmation required', workflow_confirmation: changes }));
      }
    });
    await env.h.sessionsPublish('abc123');
    assert.strictEqual(env.confirms.length, 1);
    assert.match(env.confirms[0].message, /before review/);
    for (const value of [changes.commit, ...changes.files]) assert.ok(env.confirms[0].message.includes(value));
    const posts = env.calls.filter(([, method]) => method === 'POST').map(([, , body]) => body);
    const first = { name: 'my-spec', kind: 'feature', immediate_issues: 3, attempt: ATTEMPT };
    assert.deepStrictEqual(posts, confirm ? [first, { ...first, attempt: 'ac'.repeat(16), confirm_workflows: changes }] : [first]);
    assert.deepStrictEqual(env.toasts.map(t => t.type), confirm ? ['success'] : []);
  }
});

test('a lost refusal names the workflow files from the receipt and waits for approval', async () => {
  const changes = { commit: 'b'.repeat(40), files: ['.github/workflows/ci.yml'] };
  const env = load(D(true), {
    role: 'owner', confirm: false,
    api: (p, method) => {
      if (method === 'POST') return Promise.reject(new TypeError('Failed to fetch'));
      if (p.endsWith('/publish-requests')) return Promise.resolve({ requests: ['my-spec'] });
      return Promise.resolve({ attempt: { state: 'failed', workflow_confirmation: changes } });
    }
  });
  await env.h.sessionsPublish('abc123');
  assert.strictEqual(env.confirms.length, 1);
  assert.ok(env.confirms[0].message.includes(changes.files[0]));
  assert.strictEqual(env.calls.filter(([, method]) => method === 'POST').length, 1);
});

test('a change during confirmation stops the publish without another retry', async () => {
  const env = load(D(true), {
    role: 'owner', confirm: true,
    api: (_p, method, body) => method === 'GET' ? Promise.resolve({ requests: ['my-spec'] })
      : Promise.reject(httpError(409, { error: 'confirmation required', workflow_confirmation: {
        commit: (body.confirm_workflows ? 'b' : 'a').repeat(40), files: ['.github/workflows/ci.yml']
      } }))
  });
  await env.h.sessionsPublish('abc123');
  assert.strictEqual(env.confirms.length, 1);
  assert.strictEqual(env.calls.filter(([, method]) => method === 'POST').length, 2);
  assert.match(env.toasts[0].msg, /again to review/);
});

// #23691: the gateway answered "hive unavailable" while the hive kept filing
// a nine-task feature. The dashboard must resolve that attempt to the parent
// issue it filed, never post a second publish, and never call it a failure.
test('a lost response resolves to the attempt\'s feature issue without a second publish', async () => {
  const filed = { repo: 'org/repo', kind: 'feature', push: { branch: 'hive-session/abc123', commit: 'c0ffee' }, rfc: { number: 23679, url: 'https://github.com/org/repo/issues/23679' }, children: Array.from({ length: 9 }, (_, i) => ({ number: 23680 + i, linked: true })) };
  let polls = 0;
  const env = load(D(true, [S({ output: 'feature' })]), {
    api: (p, method) => {
      if (p === '/abc123/publish-requests') return Promise.resolve({ ok: true, requests: ['my-spec'] });
      if (method === 'POST') return Promise.reject(httpError(503, { ok: false, error: 'hive unavailable' }));
      polls++;
      if (polls === 1) return Promise.reject(httpError(503, { ok: false, error: 'hive unavailable' }));
      if (polls === 2) return Promise.resolve({ ok: true, attempt: { state: 'running' } });
      return Promise.resolve({ ok: true, attempt: { state: 'published', publish: filed } });
    }
  });
  await env.h.sessionsPublish('abc123');
  assert.deepStrictEqual(env.calls.filter((c) => c[1] === 'POST').length, 1, 'no second publish POST');
  assert.deepStrictEqual(env.calls.slice(2).map((c) => [c[0], c[1]]), Array(3).fill(['/abc123/publish-attempts/' + ATTEMPT, 'GET']));
  assert.strictEqual(env.sleeps.length, 2);
  assert.deepStrictEqual(env.toasts.map((t) => t.type), ['info', 'success']);
  assert.match(env.toasts[0].msg, /outcome is not known yet/);
  assert.doesNotMatch(env.toasts.map((t) => t.msg).join('\n'), /Could not publish/);
  assert.strictEqual(env.toasts[1].msg, 'Published to org/repo: feature issue #23679 and 9 child issues; pushed hive-session/abc123.');
  assert.strictEqual(env.toasts[1].extra.actionLabel, 'Open feature issue');
  env.toasts[1].extra.onAction();
  assert.deepStrictEqual(env.opened, [['https://github.com/org/repo/issues/23679', '_blank', 'noopener']]);
});

test('a partial publish shows what was filed and why it stopped, never success', async () => {
  const partial = { repo: 'org/repo', kind: 'feature', rfc: { number: 70, url: 'https://github.com/org/repo/issues/70' }, children: [{ number: 71 }] };
  // Resolved after a lost response.
  const lost = load(D(true), {
    api: (p, method) => p === '/abc123/publish-requests' ? Promise.resolve({ ok: true, requests: ['my-spec'] })
      : method === 'POST' ? Promise.reject(new TypeError('Failed to fetch'))
        : Promise.resolve({ ok: true, attempt: { state: 'partial', publish: partial, error: 'publishing failed: creating child 2: 502' } })
  });
  await lost.h.sessionsPublish('abc123');
  assert.deepStrictEqual(lost.toasts.map((t) => [t.msg, t.type]), [['Published only part of the spec. Published to org/repo: feature issue #70 and 1 child issue. Then it stopped: publishing failed: creating child 2: 502', 'error']]);
  assert.strictEqual(lost.toasts[0].extra.actionLabel, 'Open feature issue');
  // Answered directly by the hive's 502 with what it filed.
  const direct = load(D(true), {
    api: (p, method) => method === 'GET' ? Promise.resolve({ ok: true, requests: ['my-spec'] })
      : Promise.reject(httpError(502, { ok: false, error: 'publishing failed: creating child 2: 502', publish: partial }))
  });
  await direct.h.sessionsPublish('abc123');
  assert.strictEqual(direct.calls.length, 2, 'the hive\'s own failure answer needs no lookup');
  assert.deepStrictEqual(direct.toasts.map((t) => t.type), ['error']);
  assert.match(direct.toasts[0].msg, /^Published only part of the spec\. .*feature issue #70 and 1 child issue\. Then it stopped: publishing failed/);
});

test('an attempt the hive never started is a definitive refusal; one it never answers stays pending', async () => {
  const refused = load(D(true), {
    api: (p, method) => p === '/abc123/publish-requests' ? Promise.resolve({ ok: true, requests: ['my-spec'] })
      : method === 'POST' ? Promise.reject(httpError(503, { ok: false, error: 'this hive has no GitHub client to publish with' }))
        : Promise.resolve({ ok: true, attempt: { state: 'unknown' } })
  });
  await refused.h.sessionsPublish('abc123');
  // The first "unknown" may predate the attempt record, so it is read again
  // after one interval before the refusal is shown.
  assert.strictEqual(refused.calls.filter((c) => c[1] === 'GET' && /publish-attempts/.test(c[0])).length, 2);
  assert.deepStrictEqual(refused.toasts.map((t) => [t.msg, t.type]).slice(1), [['Could not publish: this hive has no GitHub client to publish with', 'error']]);

  // A dropped connection can poll before the hive recorded the attempt; the
  // attempt then appears and is followed to its outcome.
  let racePolls = 0;
  const race = load(D(true), {
    api: (p, method) => p === '/abc123/publish-requests' ? Promise.resolve({ ok: true, requests: ['my-spec'] })
      : method === 'POST' ? Promise.reject(new TypeError('Failed to fetch'))
        : Promise.resolve({ ok: true, attempt: ++racePolls === 1 ? { state: 'unknown' } : { state: 'published', publish: { repo: 'org/repo', rfc: { number: 9, url: 'https://github.com/org/repo/issues/9' } } } })
  });
  await race.h.sessionsPublish('abc123');
  assert.deepStrictEqual(race.toasts.map((t) => t.type), ['info', 'success']);

  // With no HTTP status, an attempt that stays unknown is not a refusal the
  // hive gave: say to check the repo, never "Could not publish".
  const dropped = load(D(true), {
    api: (p, method) => p === '/abc123/publish-requests' ? Promise.resolve({ ok: true, requests: ['my-spec'] })
      : method === 'POST' ? Promise.reject(new TypeError('Failed to fetch'))
        : Promise.resolve({ ok: true, attempt: { state: 'unknown' } })
  });
  await dropped.h.sessionsPublish('abc123');
  assert.match(dropped.toasts[dropped.toasts.length - 1].msg, /still not known.*Check org\/repo/);
  assert.doesNotMatch(dropped.toasts.map((t) => t.msg).join('\n'), /Could not publish/);

  const silent = load(D(true), {
    api: (p, method) => p === '/abc123/publish-requests' ? Promise.resolve({ ok: true, requests: ['my-spec'] })
      : Promise.reject(httpError(504, { ok: false, error: 'hive unavailable' }))
  });
  await silent.h.sessionsPublish('abc123');
  assert.strictEqual(silent.calls.filter((c) => c[1] === 'POST').length, 1);
  assert.deepStrictEqual(silent.toasts.map((t) => t.type), ['info', 'error']);
  assert.match(silent.toasts[1].msg, /still not known.*Check org\/repo for the filed issues before publishing again/);
  assert.doesNotMatch(silent.toasts[1].msg, /Could not publish/);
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
  assert.strictEqual(h.sessionsPublishResultText({ repo: 'org/repo', rfc: { number: 7 }, children: [], labels: ['v6'], labels_missing: ['release/next'] }), 'Published to org/repo: RFC #7; labelled v6; not in the repository, so left off: release/next.');
});

test('the list flag reaches the section and the user comes from /api/role', () => {
  assert.match(html, /publish: data\.publish === true,/);
  assert.match(html, /_sessionsUser = data\.user \|\| '';/);
});

test('the empty dialog hand-off example is valid JSON with one kind, a GitHub umbrella marker and resolvable depends_on (#23702)', () => {
  const { h } = load(D(true));
  for (const status of ['running', 'exited']) {
    const msg = h.sessionsPublishEmptyDialog(S({ status })).message;
    const line = msg.split('in its worktree with:\n')[1].split('\n')[0];
    const req = JSON.parse(line);
    assert.ok(req.kind === 'rfc' || req.kind === 'feature', 'kind must be one string, got ' + JSON.stringify(req.kind));
    assert.ok(Array.isArray(req.plan) && req.plan.length >= 2, 'the example shows a dependency between two tasks');
    const ids = new Set(req.plan.map((t) => t.id));
    for (const t of req.plan) {
      for (const d of t.depends_on || []) assert.ok(ids.has(d) && d !== t.id, 'depends_on ' + d + ' of ' + t.id + ' must name another task of the plan');
    }
    assert.match(req.rfc.body, /<!-- spek:publish name=\S+ artifact_id=\S+ target=github -->/);
    assert.match(msg, /"rfc"/);
    assert.match(msg, /"feature"/);
  }
});

test('enabled: the dialog offers read-only choices with the RFC title, never free text (#23881)', async () => {
  const one = load(D(true), { api: (p, method) => Promise.resolve(method === 'GET' ? { ok: true, requests: ['my-spec'], titles: { 'my-spec': 'RFC: better widgets' } } : { ok: true, publish: {} }) });
  await one.h.sessionsPublish('abc123');
  assert.deepStrictEqual(one.prompts[0].choices, [{ value: 'my-spec', label: 'RFC: better widgets (my-spec)' }]);
  assert.strictEqual(one.prompts[0].defaultValue, undefined);
  assert.strictEqual(one.prompts[0].options, undefined);
  assert.match(one.prompts[0].label, /edit the issue after publishing/);

  const many = load(D(true), { api: (p, method) => Promise.resolve(method === 'GET' ? { ok: true, requests: ['a-spec', 'b-spec'], titles: { 'a-spec': 'First' } } : { ok: true, publish: {} }) });
  await many.h.sessionsPublish('abc123');
  assert.deepStrictEqual(many.prompts[0].choices, [{ value: 'a-spec', label: 'First (a-spec)' }, { value: 'b-spec', label: 'b-spec' }]);
  assert.strictEqual(many.prompts[0].options, undefined);
});
