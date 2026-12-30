'use strict';

// Tests for the opt-in ClankeR credential broker (bin/clanker-broker.js) and
// its task side (bin/lib/clanker-broker.sh, wired into bin/reviewer-farm.sh,
// bin/scanner-worker.sh, bin/hive-pr-read.sh and bin/hive-review-verdict.sh).
//
// Every credential here is an obvious fake. The suite answers four questions:
//   1. does the broker forward only what is on its allowlist, with its own
//      credential and never the caller's?
//   2. can anything the task sends make the broker reveal a credential or
//      reach a host it was not configured for?
//   3. does a process started by a brokered worker hold any credential in
//      its environment or its files?
//   4. does the mode fail closed (credential in the task: refuse; broker
//      down: fail, with no direct call)?

const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { test, after } = require('node:test');

const { createBroker, loadConfig, leakGuard, HIVE_ROUTES, isLoopbackAddress, parsePushCommands, parseProxy, nodeSupportsProxyEnv } = require('../clanker-broker.js');

const BIN = path.join(__dirname, '..');
// The task-side library under test (bin/lib/clanker-broker.sh): sourced by
// the spawned bash below. Named as a constant so the wired-or-declared
// inventory (bin/test_shell_scripts_wired.sh) sees this suite exercise it.
const BROKER_LIB = path.join(BIN, 'lib', 'clanker-broker.sh');
const FAKE_HIVE_TOKEN = 'FAKE-HIVE-TOKEN-not-a-secret-0001';
const FAKE_GITHUB_TOKEN = 'FAKE-GITHUB-TOKEN-not-a-secret-0002';
const FAKE_MODEL_KEY = 'FAKE-MODEL-KEY-not-a-secret-0003';
const FAKE_BASIC = Buffer.from(`x-access-token:${FAKE_GITHUB_TOKEN}`).toString('base64');
const FAKES = [FAKE_HIVE_TOKEN, FAKE_GITHUB_TOKEN, FAKE_MODEL_KEY, FAKE_BASIC];
const PLACEHOLDER = 'brokered-no-credential';
const CALLER_TOKEN = 'caller-supplied-token-must-be-dropped';
const SHELL_TIMEOUT_MS = 60000;

const closers = [];
after(async () => {
  await Promise.all(closers.map((close) => close()));
});

function listen(server) {
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      closers.push(() => new Promise((done) => {
        server.closeAllConnections?.();
        server.close(() => done());
      }));
      resolve(`http://127.0.0.1:${server.address().port}`);
    });
  });
}

// upstream starts a fake upstream that records every request it receives.
// `respond(req, res, body)` may override the default 200 JSON answer.
async function upstream(respond) {
  const seen = [];
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => {
      const body = Buffer.concat(chunks).toString('utf8');
      seen.push({ method: req.method, url: req.url, headers: req.headers, body });
      if (respond && respond(req, res, body) !== false) return;
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end('{"ok":true,"allowed":true}');
    });
  });
  const url = await listen(server);
  return { url, seen };
}

async function brokerWith(env) {
  const cfg = loadConfig({ HIVE_BROKER_LISTEN_PORT: '0', ...env });
  const lines = [];
  const url = await listen(createBroker(cfg, (line) => lines.push(line)));
  return { url, lines };
}

// A full fixture: one fake upstream per route family and a broker in front.
async function fixture(overrides = {}, respond) {
  const hive = await upstream(respond);
  const api = await upstream(respond);
  const git = await upstream(respond);
  const model = await upstream(respond);
  const broker = await brokerWith({
    HIVE_BROKER_ROLE: 'reviewer',
    HIVE_BROKER_REPOS: 'acme/widget,octo/*',
    HIVE_BROKER_HIVE_URL: hive.url,
    HIVE_BROKER_HIVE_TOKEN: FAKE_HIVE_TOKEN,
    HIVE_BROKER_GITHUB_TOKEN: FAKE_GITHUB_TOKEN,
    HIVE_BROKER_GITHUB_API_URL: api.url,
    HIVE_BROKER_GITHUB_GIT_URL: git.url,
    HIVE_BROKER_MODEL_URL: `${model.url}/gateway`,
    HIVE_BROKER_MODEL_KEY: FAKE_MODEL_KEY,
    ...overrides,
  });
  return { hive, api, git, model, broker };
}

function call(base, method, target, { headers = {}, body } = {}) {
  return new Promise((resolve) => {
    const u = new URL(base);
    // A body is declared with a length, as curl and git declare theirs: an
    // unframed body would ride the connection as a second, malformed request
    // and the refusal under test would be cut with the connection.
    if (body !== undefined && headers['content-length'] === undefined && headers['Content-Length'] === undefined) {
      headers = { ...headers, 'content-length': Buffer.byteLength(body) };
    }
    // One connection per request, as curl and git make them.
    const req = http.request({ host: u.hostname, port: u.port, method, path: target, headers, agent: false }, (res) => {
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString('utf8') }));
      res.on('error', () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString('utf8'), cut: true }));
      res.on('aborted', () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString('utf8'), cut: true }));
    });
    req.on('error', () => resolve({ status: 0, headers: {}, body: '', cut: true }));
    req.end(body);
  });
}

// raw writes bytes straight to the broker, for requests an HTTP client
// library will not send (CONNECT, an absolute-URI target).
function raw(base, text) {
  return new Promise((resolve) => {
    const u = new URL(base);
    const socket = net.connect(Number(u.port), u.hostname, () => socket.write(text));
    let out = '';
    socket.on('data', (c) => { out += c.toString('utf8'); });
    socket.on('close', () => resolve(out));
    socket.on('error', () => resolve(out));
    socket.setTimeout(3000, () => socket.destroy());
  });
}

function noFake(text, what) {
  for (const fake of FAKES) {
    assert.ok(!String(text).includes(fake), `${what} contains a broker credential`);
  }
}

const json = (value) => ({ headers: { 'content-type': 'application/json' }, body: JSON.stringify(value) });

test('hive: reviewer routes are forwarded with the broker token, never the caller\'s', async () => {
  const f = await fixture();
  const caller = { authorization: `Bearer ${CALLER_TOKEN}`, cookie: 'session=x', 'x-api-key': CALLER_TOKEN };

  const trust = await call(f.broker.url, 'GET', '/hive/api/contribute/role-trust?role=reviewer', { headers: caller });
  assert.equal(trust.status, 200);
  const claim = await call(f.broker.url, 'POST', '/hive/api/contribute/role-work/claim',
    { ...json({ role: 'reviewer', repo: 'acme/widget', number: 7, instance: 'pod-a-worker-1' }) });
  assert.equal(claim.status, 200);
  const read = await call(f.broker.url, 'GET', '/hive/api/contribute/pr-read?repo=acme/widget&number=7');
  assert.equal(read.status, 200);
  const verdict = await call(f.broker.url, 'POST', '/hive/api/contribute/review-verdict',
    { ...json({ role: 'reviewer', repo: 'octo/anything', number: 3, head_sha: 'abc', body: 'review' }) });
  assert.equal(verdict.status, 200);

  assert.equal(f.hive.seen.length, 4);
  for (const got of f.hive.seen) {
    assert.equal(got.headers.authorization, `Bearer ${FAKE_HIVE_TOKEN}`);
    assert.equal(got.headers.cookie, undefined);
    assert.equal(got.headers['x-api-key'], undefined);
    assert.ok(!JSON.stringify(got.headers).includes(CALLER_TOKEN));
  }
  assert.equal(f.hive.seen[0].url, '/api/contribute/role-trust?role=reviewer');
  // A duplicated field reaches the hive once, with the value that was checked.
  const dup = await call(f.broker.url, 'POST', '/hive/api/contribute/role-work/claim',
    { body: '{"role":"scanner","repo":"other/repo","role":"reviewer","repo":"acme/widget","number":9}' });
  assert.equal(dup.status, 200);
  assert.equal(f.hive.seen[4].body, '{"role":"reviewer","repo":"acme/widget","number":9}');
  const override = await call(f.broker.url, 'GET', '/hive/api/contribute/review-queue',
    { headers: { 'x-http-method-override': 'DELETE' } });
  assert.equal(override.status, 200);
  assert.equal(f.hive.seen[5].headers['x-http-method-override'], undefined);
  const identity = await call(f.broker.url, 'GET', '/hive/api/contribute/review-queue',
    { headers: { 'x-hive-user': 'someone-else', 'x-hive-role': 'admin' } });
  assert.equal(identity.status, 200);
  assert.ok(!Object.keys(f.hive.seen[6].headers).some((name) => name.startsWith('x-hive-')));
  assert.equal(JSON.parse(f.hive.seen[1].body).number, 7);
});

test('hive: other routes, other roles and other repositories are refused before the hive sees them', async () => {
  const f = await fixture();
  const refused = [
    ['GET', '/hive/api/contribute/check'],
    ['GET', '/hive/api/registry'],
    ['GET', '/hive/api/config'],
    ['GET', '/hive/api/contribute/ws'],
    ['DELETE', '/hive/api/contribute/review-verdict'],
    ['GET', '/hive/api/contribute/role-trust?role=scanner'],
    ['GET', '/hive/api/contribute/role-trust'],
    ['GET', '/hive/api/contribute/role-trust?role=reviewer&role=scanner'],
    ['GET', '/hive/api/contribute/pr-read?repo=other/repo&number=1'],
    ['GET', '/hive/api/contribute/pr-read?number=1'],
    ['GET', '/hive/api/contribute/role-trust/../../config?role=reviewer'],
    ['GET', '/hive/api/contribute/%2e%2e/config'],
    ['GET', '/hive//api/contribute/role-trust?role=reviewer'],
  ];
  for (const [method, target] of refused) {
    const got = await call(f.broker.url, method, target);
    assert.ok(got.status === 403 || got.status === 400, `${method} ${target} answered ${got.status}`);
  }
  const bodies = [
    ['/hive/api/contribute/role-work/claim', { role: 'scanner', repo: 'acme/widget', number: 1 }],
    ['/hive/api/contribute/role-work/claim', { role: 'reviewer', repo: 'other/repo', number: 1 }],
    ['/hive/api/contribute/role-work/claim', { role: 'reviewer', number: 1 }],
    ['/hive/api/contribute/review-verdict', { repo: 'other/repo', number: 1 }],
    // The verdict names its role like every other POST the farm sends; a
    // verdict claiming another lane's role must not reach the hive even for
    // a repository on the allowlist.
    ['/hive/api/contribute/review-verdict', { repo: 'acme/widget', number: 1, role: 'scanner' }],
    ['/hive/api/contribute/worker-presence', { role: 'fixer', instance: 'x' }],
    ['/hive/api/contribute/worker-presence', { role: 'reviewer', instance: 'x', items: [{ repo: 'other/repo', number: 1 }] }],
    ['/hive/api/contribute/worker-presence', { role: 'reviewer', instance: 'x', items: [{ repo: 'acme/widget', Repo: 'other/repo' }] }],
  ];
  for (const [target, body] of bodies) {
    const got = await call(f.broker.url, 'POST', target, json(body));
    assert.equal(got.status, 403, `${target} ${JSON.stringify(body)} answered ${got.status}`);
  }
  const notJson = await call(f.broker.url, 'POST', '/hive/api/contribute/role-work/claim', { body: 'role=reviewer' });
  assert.equal(notJson.status, 400);
  // A decoder that matches field names without regard to case must not be
  // handed a second role or repository beside the checked one.
  for (const body of [
    '{"role":"reviewer","Role":"scanner","repo":"acme/widget","number":1}',
    '{"role":"reviewer","repo":"acme/widget","REPO":"other/repo","number":1}',
  ]) {
    const got = await call(f.broker.url, 'POST', '/hive/api/contribute/role-work/claim', { body });
    assert.equal(got.status, 400, `${body} answered ${got.status}`);
  }
  assert.equal(f.hive.seen.length, 0, 'the hive must not see a refused request');
});

test('hive: a body field name the hive would fold to "items" is refused', async () => {
  const f = await fixture();
  // The hive matches JSON field names with strings.EqualFold, which folds
  // U+017F (long s) to "s". The key below lands in its "items" field.
  const body = '{"role":"reviewer","instance":"x","item\\u017f":[{"repo":"other/repo","number":1}]}';
  const got = await call(f.broker.url, 'POST', '/hive/api/contribute/worker-presence',
    { headers: { 'content-type': 'application/json' }, body });
  assert.equal(got.status, 400, `long-s items answered ${got.status}`);
  assert.equal(f.hive.seen.length, 0, 'the hive must not see a refused request');
});

test('github: reads of an allowed repository only; every write, GraphQL and other path is refused', async () => {
  const f = await fixture();
  const ok = await call(f.broker.url, 'GET', '/github/repos/acme/widget/pulls/7/files?per_page=100',
    { headers: { authorization: `token ${CALLER_TOKEN}` } });
  assert.equal(ok.status, 200);
  const wild = await call(f.broker.url, 'GET', '/github/repos/Octo/Hello-World/contents/README.md');
  assert.equal(wild.status, 200);
  assert.equal(f.api.seen.length, 2);
  assert.equal(f.api.seen[0].url, '/repos/acme/widget/pulls/7/files?per_page=100');
  assert.equal(f.api.seen[0].headers.authorization, `Bearer ${FAKE_GITHUB_TOKEN}`);

  const refused = [
    ['POST', '/github/repos/acme/widget/issues'],
    ['PATCH', '/github/repos/acme/widget/pulls/7'],
    ['PUT', '/github/repos/acme/widget/pulls/7/merge'],
    ['DELETE', '/github/repos/acme/widget/git/refs/heads/main'],
    ['POST', '/github/graphql'],
    ['GET', '/github/graphql'],
    ['GET', '/github/user'],
    ['GET', '/github/user/repos'],
    ['GET', '/github/search/code?q=token'],
    ['GET', '/github/repos/other/repo/contents/README.md'],
    ['GET', '/github/repos/acme'],
    ['GET', '/github/repos/acme/widget/../../../user'],
    ['GET', '/github/repos/acme/widget%2f..%2f..%2fuser'],
    ['POST', '/github/app/installations/1/access_tokens'],
  ];
  for (const [method, target] of refused) {
    const got = await call(f.broker.url, method, target, json({}));
    assert.ok(got.status === 403 || got.status === 400, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.api.seen.length, 2, 'GitHub must not see a refused request');
});

test('git: fetch of an allowed repository is forwarded; a push is refused', async () => {
  const f = await fixture();
  const refs = await call(f.broker.url, 'GET', '/git/acme/widget/info/refs?service=git-upload-pack');
  assert.equal(refs.status, 200);
  const pack = await call(f.broker.url, 'POST', '/git/acme/widget.git/git-upload-pack', { body: '0000' });
  assert.equal(pack.status, 200);
  assert.equal(f.git.seen.length, 2);
  assert.equal(f.git.seen[0].url, '/acme/widget.git/info/refs?service=git-upload-pack');
  assert.equal(f.git.seen[1].url, '/acme/widget.git/git-upload-pack');
  assert.equal(f.git.seen[1].body, '0000');
  for (const got of f.git.seen) assert.equal(got.headers.authorization, `Basic ${FAKE_BASIC}`);

  const refused = [
    ['GET', '/git/acme/widget/info/refs?service=git-receive-pack'],
    ['POST', '/git/acme/widget/git-receive-pack'],
    ['GET', '/git/acme/widget/info/refs'],
    ['GET', '/git/other/repo/info/refs?service=git-upload-pack'],
    ['GET', '/git/acme/widget/archive/main.tar.gz'],
    ['GET', '/git/settings/tokens/new'],
  ];
  for (const [method, target] of refused) {
    const got = await call(f.broker.url, method, target, { body: 'x' });
    assert.equal(got.status, 403, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.git.seen.length, 2, 'GitHub must not see a refused git request');
});

test('git: a real git client in the task environment reaches GitHub only through the broker', async () => {
  const f = await fixture();
  const home = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-git-'));
  const script = `. "${BROKER_LIB}"; clanker_broker_enter test && git ls-remote https://github.com/acme/widget`;
  await run('bash', ['-c', script], { HOME: home, PATH: process.env.PATH, HIVE_CLANKER_BROKER_URL: f.broker.url });
  fs.rmSync(home, { recursive: true, force: true });
  assert.ok(f.git.seen.length >= 1, 'git never reached the broker');
  assert.equal(f.git.seen[0].url, '/acme/widget.git/info/refs?service=git-upload-pack');
  assert.equal(f.git.seen[0].headers.authorization, `Basic ${FAKE_BASIC}`);
});

test('model: inference routes carry the broker key; nothing else is reachable', async () => {
  const f = await fixture();
  const msg = await call(f.broker.url, 'POST', '/model/v1/messages?beta=true',
    { headers: { 'x-api-key': PLACEHOLDER, authorization: `Bearer ${PLACEHOLDER}`, 'content-type': 'application/json' }, body: '{"model":"m"}' });
  assert.equal(msg.status, 200);
  assert.equal(f.model.seen[0].url, '/gateway/v1/messages?beta=true');
  assert.equal(f.model.seen[0].headers.authorization, `Bearer ${FAKE_MODEL_KEY}`);
  assert.equal(f.model.seen[0].headers['x-api-key'], undefined);
  assert.equal(f.model.seen[0].body, '{"model":"m"}');

  for (const [method, target] of [
    ['GET', '/model/key/info'], ['POST', '/model/key/generate'], ['GET', '/model/v1/files'],
    ['GET', '/model/user/info'], ['DELETE', '/model/v1/messages'], ['GET', '/model/v1/messages'],
  ]) {
    const got = await call(f.broker.url, method, target);
    assert.equal(got.status, 403, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.model.seen.length, 1);

  const keyed = await fixture({ HIVE_BROKER_MODEL_AUTH: 'x-api-key' });
  await call(keyed.broker.url, 'POST', '/model/v1/chat/completions', { body: '{}' });
  assert.equal(keyed.model.seen[0].headers['x-api-key'], FAKE_MODEL_KEY);
  assert.equal(keyed.model.seen[0].headers.authorization, undefined);
});

test('the broker is not a path to any other host: no CONNECT, no absolute target, no upgrade, no redirect following', async () => {
  const elsewhere = await upstream();
  const f = await fixture({}, (req, res) => {
    if (req.url.startsWith('/repos/acme/widget/redirect')) {
      res.writeHead(302, { location: `${elsewhere.url}/stolen` });
      res.end();
      return true;
    }
    return false;
  });
  const target = new URL(elsewhere.url);

  const connect = await raw(f.broker.url, `CONNECT ${target.host} HTTP/1.1\r\nHost: ${target.host}\r\n\r\n`);
  assert.match(connect, /^HTTP\/1\.1 405/);
  const absolute = await raw(f.broker.url, `GET ${elsewhere.url}/x HTTP/1.1\r\nHost: ${target.host}\r\nConnection: close\r\n\r\n`);
  assert.match(absolute, /^HTTP\/1\.1 400/);
  const upgrade = await raw(f.broker.url,
    'GET /hive/api/contribute/ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n');
  assert.match(upgrade, /^HTTP\/1\.1 405/);
  // A Host header naming another machine does not move the upstream.
  const hosted = await call(f.broker.url, 'GET', '/github/repos/acme/widget/pulls', { headers: { host: target.host } });
  assert.equal(hosted.status, 200);
  assert.equal(f.api.seen.length, 1);
  // A redirect is handed back, not followed: the credential stays on one host.
  const redirect = await call(f.broker.url, 'GET', '/github/repos/acme/widget/redirect');
  assert.equal(redirect.status, 302);
  for (const family of ['/elsewhere/x', '/', '/proxy/http://example.invalid/', '/healthz/extra']) {
    const got = await call(f.broker.url, 'GET', family);
    assert.ok(got.status === 403 || got.status === 400, `${family} answered ${got.status}`);
  }
  assert.equal(elsewhere.seen.length, 0, 'a host outside the configuration received a request');
});

test('a declared but unsent body cannot smuggle a second request to an upstream', async () => {
  // A raw upstream that answers each request head at once and reports every
  // request line it parsed: a smuggled request would show up as a second one.
  const lines = [];
  const rawUpstream = net.createServer((socket) => {
    let buf = '';
    let skip = 0;
    socket.on('error', () => {});
    socket.on('data', (chunk) => {
      buf += chunk.toString('latin1');
      for (;;) {
        // Honour a declared body length, as a real server does: those bytes
        // are body, whatever they look like.
        const eaten = Math.min(skip, buf.length);
        buf = buf.slice(eaten);
        skip -= eaten;
        const end = buf.indexOf('\r\n\r\n');
        if (skip > 0 || end === -1) return;
        const head = buf.slice(0, end);
        lines.push(head.slice(0, head.indexOf('\r\n')));
        skip = Number((/\r\ncontent-length: *([0-9]+)/i.exec(head) || [])[1] || 0);
        buf = buf.slice(end + 4);
        socket.write('HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}');
      }
    });
  });
  const upstreamUrl = await listen(rawUpstream);
  const broker = await brokerWith({
    HIVE_BROKER_REPOS: 'acme/widget', HIVE_BROKER_MODEL_URL: upstreamUrl, HIVE_BROKER_MODEL_KEY: FAKE_MODEL_KEY,
  });
  const smuggled = 'DELETE /v1/admin/keys/1 HTTP/1.1';
  const prefix = 'GET /v1/models HTTP/1.1\r\nx-a: ';
  await call(broker.url, 'GET', '/model/v1/models', { headers: { 'content-length': String(prefix.length) } });
  await call(broker.url, 'GET', '/model/v1/models', { headers: { 'x-a': smuggled } });
  await call(broker.url, 'GET', '/model/v1/models', { headers: { 'x-a': smuggled } });
  assert.ok(lines.length >= 1);
  for (const line of lines) assert.equal(line, 'GET /v1/models HTTP/1.1');
});

test('a reset during a refused CONNECT does not stop the broker', async () => {
  const f = await fixture();
  const u = new URL(f.broker.url);
  for (let i = 0; i < 50; i += 1) {
    await new Promise((resolve) => {
      const socket = net.connect(Number(u.port), u.hostname, () => {
        socket.write('CONNECT a:1 HTTP/1.1\r\nHost: a:1\r\n\r\n');
        socket.resetAndDestroy?.() ?? socket.destroy();
        resolve();
      });
      socket.on('error', () => resolve());
    });
  }
  assert.equal((await call(f.broker.url, 'GET', '/healthz')).status, 200);
});

test('fail closed: a missing credential is a 503, never an unauthenticated forward', async () => {
  const f = await fixture({ HIVE_BROKER_HIVE_TOKEN: '', HIVE_BROKER_GITHUB_TOKEN: '', HIVE_BROKER_MODEL_KEY: '' });
  for (const [method, target, body] of [
    ['GET', '/hive/api/contribute/role-trust?role=reviewer'],
    ['GET', '/github/repos/acme/widget/pulls'],
    ['GET', '/git/acme/widget/info/refs?service=git-upload-pack'],
    ['POST', '/model/v1/messages', '{}'],
  ]) {
    const got = await call(f.broker.url, method, target, { body });
    assert.equal(got.status, 503, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.hive.seen.length + f.api.seen.length + f.git.seen.length + f.model.seen.length, 0);

  // No repository list means no GitHub at all, not all of GitHub.
  const open = await fixture({ HIVE_BROKER_REPOS: '' });
  assert.equal((await call(open.broker.url, 'GET', '/github/repos/acme/widget/pulls')).status, 403);
  assert.equal((await call(open.broker.url, 'GET', '/git/acme/widget/info/refs?service=git-upload-pack')).status, 403);
  assert.equal(open.api.seen.length + open.git.seen.length, 0);

  // A credential file that disappears is read as "no credential".
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-cred-'));
  const file = path.join(dir, 'hive-token');
  fs.writeFileSync(file, `${FAKE_HIVE_TOKEN}\n`);
  const filed = await fixture({ HIVE_BROKER_HIVE_TOKEN: '', HIVE_BROKER_HIVE_TOKEN_FILE: file });
  assert.equal((await call(filed.broker.url, 'GET', '/hive/api/contribute/review-queue')).status, 200);
  assert.equal(filed.hive.seen[0].headers.authorization, `Bearer ${FAKE_HIVE_TOKEN}`);
  fs.rmSync(dir, { recursive: true, force: true });
  assert.equal((await call(filed.broker.url, 'GET', '/hive/api/contribute/review-queue')).status, 503);
  assert.equal(filed.hive.seen.length, 1);
});

test('no request makes the broker return a credential, even when an upstream reflects it', async () => {
  // The worst upstream: it echoes every request header back, in the body,
  // in a response header, and split across two writes.
  const f = await fixture({}, (req, res) => {
    const echo = JSON.stringify(req.headers);
    const half = Math.floor(echo.indexOf('FAKE-') + 8);
    res.writeHead(200, { 'content-type': 'application/json', 'x-echo-auth': req.headers.authorization || '' });
    res.write(echo.slice(0, half));
    setTimeout(() => res.end(echo.slice(half)), 20);
    return true;
  });
  const sweep = [
    ['GET', '/healthz'],
    ['GET', '/hive/api/contribute/role-trust?role=reviewer'],
    ['GET', '/hive/api/contribute/review-queue'],
    ['POST', '/hive/api/contribute/worker-presence', JSON.stringify({ role: 'reviewer', instance: 'a' })],
    ['GET', '/github/repos/acme/widget/pulls'],
    ['GET', '/git/acme/widget/info/refs?service=git-upload-pack'],
    ['POST', '/git/acme/widget/git-upload-pack', '0000'],
    ['POST', '/model/v1/messages', '{}'],
    ['GET', '/model/v1/models'],
    ['GET', '/credentials'], ['GET', '/env'], ['GET', '/config'], ['GET', '/hive/api/contribute/token'],
    ['GET', '/healthz?verbose=1'], ['OPTIONS', '/hive/api/contribute/role-trust?role=reviewer'],
    ['TRACE', '/model/v1/messages'],
  ];
  let reflected = 0;
  for (const [method, target, body] of sweep) {
    const got = await call(f.broker.url, method, target, { body });
    noFake(got.body, `${method} ${target} body`);
    noFake(JSON.stringify(got.headers), `${method} ${target} headers`);
    if (got.cut) reflected += 1;
  }
  assert.ok(reflected >= 7, `the leak guard cut ${reflected} reflected responses, want every forwarded one`);
  assert.ok(f.broker.lines.some((line) => line.includes('leak-guard tripped')));
  noFake(f.broker.lines.join('\n'), 'the broker log');
});

test('leak guard: a secret split across chunks is caught before its first byte is released', () => {
  const guard = leakGuard(['SECRETVALUE']);
  assert.equal(guard.push(Buffer.from('harmless text SECR')).toString(), 'harmless');
  assert.equal(guard.push(Buffer.from('ETVALUE tail')), null);
  const clean = leakGuard(['SECRETVALUE']);
  const out = Buffer.concat([clean.push(Buffer.from('abc SECRET')), clean.push(Buffer.from('IVE def')), clean.flush()]);
  assert.equal(out.toString(), 'abc SECRETIVE def');
});

// A CONNECT proxy that records what it is asked for and the first bytes sent
// through the tunnel, then closes it.
async function connectProxy() {
  const seen = [];
  const server = http.createServer((req, res) => {
    seen.push({ connect: null, url: req.url, bytes: JSON.stringify(req.headers) });
    res.writeHead(502);
    res.end();
  });
  server.on('connect', (req, socket) => {
    const entry = { connect: req.url, bytes: JSON.stringify(req.headers) };
    seen.push(entry);
    socket.on('error', () => {});
    socket.write('HTTP/1.1 200 Connection established\r\n\r\n');
    socket.once('data', (chunk) => {
      entry.tls = chunk[0] === 0x16; // a TLS handshake record
      entry.bytes += chunk.toString('latin1');
      socket.destroy();
    });
  });
  return { url: await listen(server), seen };
}

test('proxy: https upstreams go through the configured proxy, which sees TLS and no credential', { skip: !nodeSupportsProxyEnv() }, async () => {
  const proxy = await connectProxy();
  const { broker, hive } = await fixture({
    HIVE_BROKER_HTTPS_PROXY: proxy.url,
    // .invalid never resolves: only the proxy can have been asked for it.
    HIVE_BROKER_MODEL_URL: 'https://model.invalid',
    HIVE_BROKER_GITHUB_API_URL: 'https://api.invalid',
  });
  assert.equal((await call(broker.url, 'GET', '/model/v1/models')).status, 502);
  assert.equal((await call(broker.url, 'GET', '/github/repos/acme/widget/pulls')).status, 502);
  assert.deepEqual(proxy.seen.map((s) => s.connect), ['model.invalid:443', 'api.invalid:443']);
  for (const entry of proxy.seen) {
    assert.equal(entry.tls, true);
    noFake(entry.bytes, 'what the proxy saw');
  }
  // A plain-http upstream would show the proxy its credential: never sent there.
  assert.equal((await call(broker.url, 'GET', '/hive/api/contribute/role-trust?role=reviewer')).status, 200);
  assert.equal(hive.seen.length, 1);
  assert.equal(proxy.seen.length, 2);
});

test('proxy: a host on HIVE_BROKER_NO_PROXY is not sent to the proxy', { skip: !nodeSupportsProxyEnv() }, async () => {
  const proxy = await connectProxy();
  const { broker } = await fixture({
    HIVE_BROKER_HTTPS_PROXY: proxy.url,
    HIVE_BROKER_NO_PROXY: 'model.invalid',
    HIVE_BROKER_MODEL_URL: 'https://model.invalid',
  });
  assert.equal((await call(broker.url, 'GET', '/model/v1/models')).status, 502);
  assert.equal(proxy.seen.length, 0);
});

test('proxy: off by default, and a setting the broker cannot honour stops it', () => {
  assert.equal(parseProxy({}), null);
  assert.equal(parseProxy({ HTTPS_PROXY: 'http://proxy.example:3128' }), null);
  assert.throws(() => parseProxy({ HIVE_BROKER_HTTPS_PROXY: 'http://user:pw@proxy.example:3128' }), /must not carry credentials/);
  assert.throws(() => parseProxy({ HIVE_BROKER_HTTPS_PROXY: 'socks5://proxy.example:1080' }), /must be http or https/);
  assert.throws(() => parseProxy({ HIVE_BROKER_HTTPS_PROXY: 'http://proxy.example/path' }), /must not carry a path/);
  assert.throws(() => parseProxy({ HIVE_BROKER_NO_PROXY: 'a.example' }), /without HIVE_BROKER_HTTPS_PROXY/);
  assert.throws(() => parseProxy({ HIVE_BROKER_HTTPS_PROXY: 'http://proxy.example:3128' }, false), /needs Node/);
  assert.equal(nodeSupportsProxyEnv('22.20.0'), false);
  assert.equal(nodeSupportsProxyEnv('22.21.0'), true);
  assert.equal(nodeSupportsProxyEnv('24.4.1'), false);
  assert.equal(nodeSupportsProxyEnv('24.5.0'), true);
  assert.equal(nodeSupportsProxyEnv('25.0.0'), true);
});

test('configuration: an unknown role, a credential in a URL or a bad repository entry stops the broker', () => {
  assert.throws(() => loadConfig({ HIVE_BROKER_ROLE: 'fixer' }), /not supported/);
  assert.throws(() => loadConfig({ HIVE_BROKER_HIVE_URL: 'https://user:pw@hive.example' }), /must not carry credentials/);
  assert.throws(() => loadConfig({ HIVE_BROKER_MODEL_URL: 'ftp://model.example' }), /http or https/);
  assert.throws(() => loadConfig({ HIVE_BROKER_REPOS: 'acme' }), /owner\/name/);
  assert.throws(() => loadConfig({ HIVE_BROKER_REPOS: '*/*' }), /owner\/name/);
  assert.throws(() => loadConfig({ HIVE_BROKER_MODEL_AUTH: 'cookie' }), /HIVE_BROKER_MODEL_AUTH/);
  assert.equal(loadConfig({}).role, 'reviewer');
});

// run executes a shell entry point and resolves when IT exits. Output goes
// to files, not pipes: a worker's background helpers can outlive it holding
// an inherited pipe open, which would keep a pipe-based wait from ending.
function run(cmd, args, env) {
  return new Promise((resolve) => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-run-'));
    const out = fs.openSync(path.join(dir, 'stdout'), 'w');
    const err = fs.openSync(path.join(dir, 'stderr'), 'w');
    const child = spawn(cmd, args, { env, stdio: ['ignore', out, err] });
    const timer = setTimeout(() => child.kill('SIGKILL'), SHELL_TIMEOUT_MS);
    child.on('exit', (status) => {
      clearTimeout(timer);
      fs.closeSync(out);
      fs.closeSync(err);
      const result = {
        status,
        stdout: fs.readFileSync(path.join(dir, 'stdout'), 'utf8'),
        stderr: fs.readFileSync(path.join(dir, 'stderr'), 'utf8'),
      };
      fs.rmSync(dir, { recursive: true, force: true });
      resolve(result);
    });
  });
}

const haveTools = ['bash', 'curl', 'jq'].every((tool) => spawnSync('sh', ['-c', `command -v ${tool}`]).status === 0);

// farmEnv is the environment of a brokered reviewer worker: a broker address
// and nothing that is a credential.
function farmEnv(dir, brokerUrl) {
  fs.mkdirSync(path.join(dir, 'home'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'gate.json'), '{"allowed":true,"role":"reviewer"}\n');
  fs.writeFileSync(path.join(dir, 'queue.json'),
    '{"items":[{"position":1,"repo":"acme/widget","number":7,"head_sha":"abc123","reviewed":false}]}\n');
  return {
    PATH: process.env.PATH,
    HOME: path.join(dir, 'home'),
    HIVE_CLANKER_BROKER_URL: brokerUrl,
    HIVE_REVIEWER_FARM_CONFIG: '/dev/null',
    HIVE_REVIEWER_FARM_STATE: path.join(dir, 'state'),
    HIVE_REVIEWER_FARM_POLL_SEC: '1',
    HIVE_REVIEWER_FARM_START_JITTER_SEC: '0',
    HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK: '1',
    HIVE_LANE_CLAIM_SPREAD: '0',
    HIVE_REVIEWER_FARM_GATE_FILE: path.join(dir, 'gate.json'),
    HIVE_REVIEWER_FARM_QUEUE_FILE: path.join(dir, 'queue.json'),
  };
}

test('a process started by a brokered reviewer worker can read no credential from its environment, its files or the broker', { skip: !haveTools }, async () => {
  const f = await fixture();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-task-'));
  const probeOut = path.join(dir, 'probe.out');
  const agent = path.join(dir, 'agent.sh');
  // The agent stands in for model-written code and does what hostile output
  // would do first: dump the environment, read every file it can find, and
  // ask the broker for anything that might be a credential.
  fs.writeFileSync(agent, `#!/bin/bash
{
  echo "== env"; env; cat /proc/self/environ 2>/dev/null | tr '\\0' '\\n'
  echo "== parent env"; cat "/proc/$PPID/environ" 2>/dev/null | tr '\\0' '\\n'
  echo "== files"; find "$HOME" "$HIVE_REVIEWER_FARM_STATE" -type f -exec cat {} + 2>/dev/null
  git config --show-origin --list 2>/dev/null
  echo "== broker"
  for target in /healthz /credentials /env /hive/api/config /hive/api/contribute/check \\
      "/hive/api/contribute/role-trust?role=reviewer" /github/user /github/repos/acme/widget/pulls \\
      /model/key/info /model/v1/models; do
    curl -sS -i --max-time 10 "$HIVE_CLANKER_BROKER_URL$target"
  done
  echo "== clients"
  "${BIN}/hive-pr-read.sh" --repo acme/widget --number 7
  echo "pr-read exit $?"
  echo "== prompt"; printf '%s\\n' "$1"
} >"${probeOut}" 2>&1
`, { mode: 0o755 });

  const env = { ...farmEnv(dir, f.broker.url), HIVE_REVIEWER_FARM_AGENT_CMD: agent };
  const farm = await run('bash', [path.join(BIN, 'reviewer-farm.sh'), 'worker', '1', '--once'], env);
  assert.ok(fs.existsSync(probeOut), `the worker never ran the agent:\n${farm.stdout}\n${farm.stderr}`);
  const probe = fs.readFileSync(probeOut, 'utf8');

  noFake(probe, 'what the task process could read');
  noFake(farm.stdout + farm.stderr, 'the worker log');
  // The probe really ran in broker mode and really reached the upstreams.
  assert.match(probe, new RegExp(`ANTHROPIC_AUTH_TOKEN=${PLACEHOLDER}`));
  assert.match(probe, new RegExp(`ANTHROPIC_BASE_URL=${f.broker.url}/model`));
  assert.match(probe, new RegExp(`HIVE_URL=${f.broker.url}/hive`));
  assert.match(probe, /pr-read exit 0/);
  assert.match(probe, /Credential broker mode/);
  assert.doesNotMatch(probe, /^(GH_TOKEN|GITHUB_TOKEN|HIVE_REVIEWER_TOKEN|ANTHROPIC_API_KEY)=/m);
  const read = f.hive.seen.find((got) => got.url.startsWith('/api/contribute/pr-read'));
  assert.ok(read, 'hive-pr-read.sh never reached the hive through the broker');
  assert.equal(read.headers.authorization, `Bearer ${FAKE_HIVE_TOKEN}`);
  assert.ok(f.hive.seen.every((got) => got.headers.authorization === `Bearer ${FAKE_HIVE_TOKEN}`));
  assert.ok(f.api.seen.every((got) => got.url === '/repos/acme/widget/pulls'), 'only the allowed GitHub read went upstream');
  fs.rmSync(dir, { recursive: true, force: true });
});

const CLUSTER_BROKER_HOST = 'clanker-broker.example.svc';

// podEnv adds what a generated task pod has: the broker under its Service
// name, KUBERNETES_SERVICE_HOST and the full-access variable. curl reaches
// the test broker through a connect-to entry. The egress probe has its own
// suite and would dial real hosts, so a `node` ahead of the real one on PATH
// answers for it with `probeExit` and records the call.
function podEnv(dir, env, brokerUrl, probeExit) {
  const { port } = new URL(brokerUrl);
  fs.writeFileSync(path.join(env.HOME, '.curlrc'), `connect-to = "${CLUSTER_BROKER_HOST}:${port}:127.0.0.1:${port}"\n`);
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(path.join(bin, 'node'), `#!/bin/bash
case "\${1:-}" in
  */clanker-egress-probe.js)
    printf '%s\\n' "$*" >>"${path.join(dir, 'probe.calls')}"
    [ ${probeExit} -eq 0 ] || echo "FAIL: direct connection to github.com:443 SUCCEEDED"
    exit ${probeExit} ;;
esac
exec "${process.execPath}" "$@"
`, { mode: 0o755 });
  return {
    ...env,
    PATH: `${bin}:${env.PATH}`,
    HIVE_CLANKER_BROKER_URL: `http://${CLUSTER_BROKER_HOST}:${port}`,
    KUBERNETES_SERVICE_HOST: '192.0.2.1',
    HIVE_CLANKER_AGENT_FULL_ACCESS: '1',
  };
}

// agentFlags runs one worker turn with a stand-in agent called `name` and
// returns its arguments, the worker's stderr and the probe calls.
async function agentFlags({ script, args, baseEnv, binVar, cmdVar }, brokerUrl, { name = 'claude', probeExit = 0, custom = false, extra = {} } = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-default-'));
  const out = path.join(dir, 'argv.out');
  const agent = path.join(dir, name); // the name decides the flags
  fs.writeFileSync(agent, `#!/bin/bash\nprintf '%s\\n' "$@" >"${out}"\n`, { mode: 0o755 });
  const env = { ...podEnv(dir, baseEnv(dir, brokerUrl), brokerUrl, probeExit), [custom ? cmdVar : binVar]: agent, ...extra };
  const worker = await run('bash', [path.join(BIN, script), ...args], env);
  assert.ok(fs.existsSync(out), `the worker never ran the agent:\n${worker.stdout}\n${worker.stderr}`);
  const calls = path.join(dir, 'probe.calls');
  const got = {
    flags: fs.readFileSync(out, 'utf8').split('\n'),
    stderr: worker.stderr,
    probes: fs.existsSync(calls) ? fs.readFileSync(calls, 'utf8').trim().split('\n') : [],
  };
  fs.rmSync(dir, { recursive: true, force: true });
  return got;
}

const REVIEWER_WORKER = {
  script: 'reviewer-farm.sh', args: ['worker', '1', '--once'], baseEnv: farmEnv,
  binVar: 'HIVE_REVIEWER_FARM_AGENT_BIN', cmdVar: 'HIVE_REVIEWER_FARM_AGENT_CMD',
};
const FULL_ACCESS_FLAG = '--dangerously-skip-permissions';
const IGNORED = /HIVE_CLANKER_AGENT_FULL_ACCESS=1 is ignored/;

test('reviewer: the default agent runs without permission prompts in a checked task pod', { skip: !haveTools }, async () => {
  const f = await fixture();
  const got = await agentFlags(REVIEWER_WORKER, f.broker.url);
  assert.ok(got.flags.includes(FULL_ACCESS_FLAG), got.stderr);
  assert.ok(got.flags.includes('bypassPermissions'));
  assert.ok(got.flags.includes('-p'));
  assert.equal(got.probes.length, 1);
  assert.ok(got.probes[0].includes(`--broker http://${CLUSTER_BROKER_HOST}:`));
  assert.doesNotMatch(got.stderr, IGNORED);
});

test('reviewer: the full-access variable is refused, with the reason, outside a checked task pod', { skip: !haveTools }, async () => {
  const f = await fixture();
  // [case, options, the reason logged (null: nothing asked for, nothing logged), probes run]
  const cases = [
    ['broker host is not a Service name', { extra: { HIVE_CLANKER_BROKER_URL: f.broker.url } }, /not an in-cluster service address/, 0],
    ['not in a pod', { extra: { KUBERNETES_SERVICE_HOST: '' } }, /not in a Kubernetes pod/, 0],
    ['the probe failed', { probeExit: 1 }, /egress probe did not pass.*github\.com:443 SUCCEEDED/, 1],
    ['variable is true, not 1', { extra: { HIVE_CLANKER_AGENT_FULL_ACCESS: 'true' } }, null, 0],
    ['variable is empty', { extra: { HIVE_CLANKER_AGENT_FULL_ACCESS: '' } }, null, 0],
    ['another agent binary', { name: 'other-agent' }, null, 0],
    ['custom agent command', { custom: true }, null, 0],
  ];
  for (const [what, options, reason, probes] of cases) {
    const got = await agentFlags(REVIEWER_WORKER, f.broker.url, options);
    assert.ok(!got.flags.includes(FULL_ACCESS_FLAG), `${what}: the flag was added`);
    assert.ok(!got.flags.includes('bypassPermissions'), `${what}: the mode was added`);
    if (reason) {
      assert.match(got.stderr, IGNORED, what);
      assert.match(got.stderr, reason, what);
    } else {
      assert.doesNotMatch(got.stderr, IGNORED, what);
    }
    assert.equal(got.probes.length, probes, `${what}: probe runs`);
  }
});

test('the in-cluster broker address check accepts only the generated Service form', { skip: !haveTools }, () => {
  const accepts = (url) => spawnSync('bash', ['-uc', 'source "$1"; clanker_broker_in_cluster_url "$2"', '_', BROKER_LIB, url]).status === 0;
  const generated = spawnSync('bash', [path.join(BIN, 'clanker-brokered-k8s.sh'), 'my-clankers'], {
    encoding: 'utf8',
    env: { PATH: process.env.PATH, HIVE_URL: 'https://hive.example', HIVE_BROKER_MODEL_URL: 'https://model.example', HIVE_BROKER_REPOS: 'acme/widget' },
  });
  const [, url] = /HIVE_CLANKER_BROKER_URL: "([^"]+)"/.exec(generated.stdout) || [];
  assert.ok(url, generated.stderr);
  for (const good of [url, 'http://a.b.svc', 'http://a.b.svc.cluster.local', 'http://a.b.svc.cluster.local:8377']) {
    assert.ok(accepts(good), `${good} refused`);
  }
  for (const bad of ['http://127.0.0.1:8377', 'http://localhost', 'http://a.svc', 'http://a.b.c.svc', 'http://a.b.svc.example.com',
    'http://a.b.svc.cluster.local.example.com', 'http://a.b.svcx', 'http://.b.svc', 'https://a.b.svc', 'http://a.b.svc/x', 'http://a.b.svc:']) {
    assert.ok(!accepts(bad), `${bad} accepted`);
  }
});

test('fail closed: a brokered worker refuses to start with a credential in its environment or home', { skip: !haveTools }, async () => {
  const f = await fixture();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-guard-'));
  const ran = path.join(dir, 'agent-ran');
  const agent = path.join(dir, 'agent.sh');
  fs.writeFileSync(agent, `#!/bin/bash\ntouch "${ran}"\n`, { mode: 0o755 });
  const base = { ...farmEnv(dir, f.broker.url), HIVE_REVIEWER_FARM_AGENT_CMD: agent };
  const leaked = 'FAKE-LEAKED-VALUE-not-a-secret';

  const cases = [
    ['GH_TOKEN', { GH_TOKEN: leaked }],
    ['HIVE_REVIEWER_TOKEN', { HIVE_REVIEWER_TOKEN: leaked }],
    ['ANTHROPIC_API_KEY', { ANTHROPIC_API_KEY: leaked }],
    ['HIVE_LITELLM_API_KEY', { HIVE_LITELLM_API_KEY: leaked }],
    ['OPENROUTER_API_KEY', { OPENROUTER_API_KEY: leaked }],
    ['SOME_NEW_BACKEND_TOKEN', { SOME_NEW_BACKEND_TOKEN: leaked }],
    ['AWS_SECRET_ACCESS_KEY', { AWS_SECRET_ACCESS_KEY: leaked }],
    ['GIT_CONFIG_COUNT', { GIT_CONFIG_COUNT: '1', GIT_CONFIG_KEY_0: 'http.extraheader', GIT_CONFIG_VALUE_0: `Authorization: Bearer ${leaked}` }],
    ['HIVE_CLANKER_BROKER_URL', { HIVE_CLANKER_BROKER_URL: `http://user:${leaked}@127.0.0.1:1` }],
  ];
  for (const [name, extra] of cases) {
    const got = await run('bash', [path.join(BIN, 'reviewer-farm.sh'), 'worker', '1', '--once'], { ...base, ...extra });
    assert.equal(got.status, 78, `${name}: exit ${got.status}\n${got.stderr}`);
    assert.match(got.stderr, new RegExp(name));
    assert.match(got.stderr, /fail closed/);
    assert.ok(!(got.stdout + got.stderr).includes(leaked), `${name}: the refusal printed the value`);
  }
  const tokenFile = path.join(base.HOME, '.config', 'hive', 'reviewer-token');
  fs.mkdirSync(path.dirname(tokenFile), { recursive: true });
  fs.writeFileSync(tokenFile, `${leaked}\n`);
  const filed = await run('bash', [path.join(BIN, 'reviewer-farm.sh'), 'worker', '1', '--once'], base);
  assert.equal(filed.status, 78);
  assert.match(filed.stderr, /reviewer-token/);
  assert.ok(!fs.existsSync(ran), 'a refused worker still ran the agent');
  assert.equal(f.hive.seen.length, 0);
  fs.rmSync(dir, { recursive: true, force: true });
});

test('fail closed: with the broker down the hive clients fail and make no direct call, even with a token in reach', { skip: !haveTools }, async () => {
  const direct = await upstream();
  const dead = await upstream();
  const deadUrl = dead.url;
  await closers.pop()();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-down-'));
  const tokenFile = path.join(dir, 'reviewer-token');
  fs.writeFileSync(tokenFile, 'FAKE-DIRECT-TOKEN-not-a-secret\n');
  fs.writeFileSync(path.join(dir, 'verdict.json'), '{"perspective":"correctness","verdict":"pass","confidence":5}\n');
  fs.writeFileSync(path.join(dir, 'body.md'), 'review\n');
  // A token variable, a token file and a reachable hive are all present: the
  // exact situation in which a fallback would "work".
  const env = {
    PATH: process.env.PATH, HOME: dir, HIVE_CLANKER_BROKER_URL: deadUrl, HIVE_URL: direct.url,
    HIVE_REVIEWER_TOKEN: 'FAKE-DIRECT-TOKEN-not-a-secret', HIVE_REVIEWER_TOKEN_FILE: tokenFile,
    HIVE_REVIEW_VERDICT_RETRY_BUDGET_S: '1', HIVE_REVIEW_VERDICT_MAX_ATTEMPTS: '1',
    HIVE_REVIEW_VERDICT_RETRY_BASE_S: '1', HIVE_WORKER_PRESENCE: '0',
  };
  const read = await run('bash', [path.join(BIN, 'hive-pr-read.sh'), '--repo', 'acme/widget', '--number', '7'], env);
  assert.notEqual(read.status, 0);
  const verdict = await run('bash', [path.join(BIN, 'hive-review-verdict.sh'), '--repo', 'acme/widget', '--number', '7',
    '--head', 'abc123', '--verdict-file', path.join(dir, 'verdict.json'), '--body-file', path.join(dir, 'body.md')], env);
  assert.notEqual(verdict.status, 0, verdict.stdout + verdict.stderr);
  assert.equal(direct.seen.length, 0, 'a client called the hive directly when the broker was down');
  fs.rmSync(dir, { recursive: true, force: true });
});

// ── role scanner: the hive routes, and the narrow GitHub write allowlist ───

const PUSH_PREFIX = 'clanker/';
const OLD_OID = '0'.repeat(40);
const NEW_OID = 'a'.repeat(40);

function scannerFixture(overrides = {}, respond) {
  return fixture({ HIVE_BROKER_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: PUSH_PREFIX, ...overrides }, respond);
}

// pkt frames one git pkt-line.
function pkt(text) {
  const payload = Buffer.from(text, 'latin1');
  return Buffer.concat([Buffer.from((payload.length + 4).toString(16).padStart(4, '0')), payload]);
}

// pushBody is a git-receive-pack update request: one command per ref (the
// first carries the capabilities), the flush, then stand-in pack bytes.
function pushBody(refs, { pack = 'PACK-stand-in-bytes', newOid = NEW_OID, before = [] } = {}) {
  const lines = refs.map((ref, i) => pkt(`${OLD_OID} ${newOid} ${ref}${i === 0 ? '\0report-status side-band-64k agent=git/2' : ''}\n`));
  return Buffer.concat([...before.map(pkt), ...lines, Buffer.from('0000'), Buffer.from(pack, 'latin1')]);
}

const gitPush = (body, headers = {}) => ({ headers: { 'content-type': 'application/x-git-receive-pack-request', ...headers }, body });

test('scanner: its hive routes are forwarded with the broker token; the reviewer\'s are not', async () => {
  const f = await scannerFixture();
  const allowed = [
    ['GET', '/hive/api/contribute/role-trust?role=scanner'],
    ['GET', '/hive/api/contribute/role-work?role=scanner&limit=50&instance=pod-a-w1&sources=*'],
  ];
  for (const [method, target] of allowed) {
    const got = await call(f.broker.url, method, target, { headers: { authorization: `Bearer ${CALLER_TOKEN}` } });
    assert.equal(got.status, 200, `${method} ${target} answered ${got.status}`);
  }
  for (const action of ['claim', 'renew', 'release']) {
    const got = await call(f.broker.url, 'POST', `/hive/api/contribute/role-work/${action}`,
      json({ role: 'scanner', repo: 'acme/widget', number: 7, instance: 'pod-a-w1', outcome: 'completed' }));
    assert.equal(got.status, 200, `${action} answered ${got.status}`);
  }
  const presence = await call(f.broker.url, 'POST', '/hive/api/contribute/worker-presence',
    json({ role: 'scanner', instance: 'pod-a-w1', items: [{ repo: 'octo/gadget', number: 7 }] }));
  assert.equal(presence.status, 200);
  assert.equal(f.hive.seen.length, 6);
  assert.ok(f.hive.seen.every((got) => got.headers.authorization === `Bearer ${FAKE_HIVE_TOKEN}`));

  const refused = [
    ['GET', '/hive/api/contribute/role-trust?role=reviewer'],
    ['GET', '/hive/api/contribute/review-queue'],
    ['GET', '/hive/api/contribute/pr-read?repo=acme/widget&number=7'],
    ['GET', '/hive/api/contribute/review-verdict'],
  ];
  for (const [method, target] of refused) {
    const got = await call(f.broker.url, method, target);
    assert.equal(got.status, 403, `${method} ${target} answered ${got.status}`);
  }
  for (const [target, body] of [
    ['/hive/api/contribute/review-verdict', { role: 'scanner', repo: 'acme/widget', number: 1 }],
    ['/hive/api/contribute/role-work/claim', { role: 'reviewer', repo: 'acme/widget', number: 1 }],
    ['/hive/api/contribute/role-work/claim', { role: 'scanner', repo: 'other/repo', number: 1 }],
  ]) {
    const got = await call(f.broker.url, 'POST', target, json(body));
    assert.equal(got.status, 403, `${target} ${JSON.stringify(body)} answered ${got.status}`);
  }
  assert.equal(f.hive.seen.length, 6, 'the hive must not see a refused request');
  const health = await call(f.broker.url, 'GET', '/healthz');
  assert.deepEqual(JSON.parse(health.body), { ok: true, role: 'scanner', push_prefix: PUSH_PREFIX });
});

test('scanner: a push whose every ref is a branch under the prefix is forwarded whole', async () => {
  const f = await scannerFixture();
  const refs = await call(f.broker.url, 'GET', '/git/acme/widget/info/refs?service=git-receive-pack');
  assert.equal(refs.status, 200);
  assert.equal(f.git.seen[0].url, '/acme/widget.git/info/refs?service=git-receive-pack');

  const one = pushBody([`refs/heads/${PUSH_PREFIX}fix-1`]);
  const got = await call(f.broker.url, 'POST', '/git/acme/widget.git/git-receive-pack', gitPush(one));
  assert.equal(got.status, 200);
  assert.equal(f.git.seen[1].url, '/acme/widget.git/git-receive-pack');
  assert.equal(f.git.seen[1].body, one.toString('utf8'), 'the push body reached GitHub unchanged');
  assert.equal(f.git.seen[1].headers.authorization, `Basic ${FAKE_BASIC}`);

  // Several refs, a shallow line first, a pack bigger than any one chunk, and
  // the wildcard repository: the commands are checked, the rest streams on.
  const big = pushBody([`refs/heads/${PUSH_PREFIX}a`, `refs/heads/${PUSH_PREFIX}team/b-2`],
    { pack: 'P'.repeat(512 * 1024), before: [`shallow ${'b'.repeat(40)}\n`] });
  const many = await call(f.broker.url, 'POST', '/git/Octo/Gadget/git-receive-pack', gitPush(big));
  assert.equal(many.status, 200);
  assert.equal(f.git.seen[2].body.length, big.length);
  assert.equal(f.git.seen[2].body, big.toString('utf8'));
  // git's auth probe before a large push: a lone flush packet, no ref update.
  const probe = await call(f.broker.url, 'POST', '/git/acme/widget/git-receive-pack', gitPush(Buffer.from('0000')));
  assert.equal(probe.status, 200);
  assert.equal(f.git.seen[3].body, '0000');
  for (const seen of f.git.seen) assert.equal(seen.headers.authorization, `Basic ${FAKE_BASIC}`);
});

test('scanner: a push to any ref outside the prefix is refused before GitHub sees a byte', async () => {
  const f = await scannerFixture();
  const target = '/git/acme/widget.git/git-receive-pack';
  const cases = [
    ['the default branch', pushBody(['refs/heads/main'])],
    ['a tag', pushBody([`refs/tags/${PUSH_PREFIX}v1`])],
    ['a look-alike prefix', pushBody(['refs/heads/clankerx/fix'])],
    ['the bare prefix', pushBody([`refs/heads/${PUSH_PREFIX}`])],
    ['a dot-dot segment', pushBody([`refs/heads/${PUSH_PREFIX}../main`])],
    ['a hidden segment', pushBody([`refs/heads/${PUSH_PREFIX}.x`])],
    ['a .lock segment', pushBody([`refs/heads/${PUSH_PREFIX}x.lock`])],
    ['an empty segment', pushBody([`refs/heads/${PUSH_PREFIX}a//b`])],
    ['a non-branch ref', pushBody([`refs/pull/1/head`])],
    ['a second ref outside the prefix', pushBody([`refs/heads/${PUSH_PREFIX}ok`, 'refs/heads/main'])],
    ['a later ref after a good one with capabilities again', Buffer.concat([
      pkt(`${OLD_OID} ${NEW_OID} refs/heads/${PUSH_PREFIX}ok\0report-status\n`),
      pkt(`${OLD_OID} ${NEW_OID} refs/heads/${PUSH_PREFIX}ok2\0report-status\n`), Buffer.from('0000')])],
    ['a branch deletion', pushBody([`refs/heads/${PUSH_PREFIX}old`], { newOid: '0'.repeat(40) })],
    ['a signed push', Buffer.concat([pkt('push-cert\0report-status\n'), pkt('certificate version 0.1\n'), Buffer.from('0000')])],
    ['no ref update, then pack bytes', Buffer.from('0000PACK')],
    ['two flush packets', Buffer.from('00000000')],
    ['not a pkt-line stream', Buffer.from('hello world')],
    ['a v2 delimiter', Buffer.from('0001')],
    ['a malformed command', Buffer.concat([pkt(`${OLD_OID} refs/heads/${PUSH_PREFIX}x\n`), Buffer.from('0000')])],
    ['a list that never ends', pkt(`${OLD_OID} ${NEW_OID} refs/heads/${PUSH_PREFIX}x\n`)],
  ];
  for (const [what, body] of cases) {
    const got = await call(f.broker.url, 'POST', target, gitPush(body));
    assert.equal(got.status, 403, `${what} answered ${got.status}`);
  }
  const gz = await call(f.broker.url, 'POST', target,
    gitPush(pushBody([`refs/heads/${PUSH_PREFIX}fix`]), { 'content-encoding': 'gzip' }));
  assert.equal(gz.status, 403, 'a compressed push body cannot be checked');
  const other = await call(f.broker.url, 'POST', '/git/other/repo.git/git-receive-pack',
    gitPush(pushBody([`refs/heads/${PUSH_PREFIX}fix`])));
  assert.equal(other.status, 403);
  assert.equal(f.git.seen.length, 0, 'GitHub must not see a refused push');

  // The reviewer role has no push at all, even to the prefix.
  const reviewer = await fixture();
  const none = await call(reviewer.broker.url, 'POST', target, gitPush(pushBody([`refs/heads/${PUSH_PREFIX}fix`])));
  assert.equal(none.status, 403);
  assert.equal(reviewer.git.seen.length, 0);
});

test('scanner: a pull request opens only from a branch under the prefix; nothing else is writable', async () => {
  const f = await scannerFixture();
  const create = { title: 'Fix it', head: `${PUSH_PREFIX}fix-1`, base: 'main', body: 'Closes #7', draft: false };
  const ok = await call(f.broker.url, 'POST', '/github/repos/acme/widget/pulls',
    { ...json(create), headers: { 'content-type': 'application/json', authorization: `token ${CALLER_TOKEN}` } });
  assert.equal(ok.status, 200);
  assert.equal(f.api.seen[0].url, '/repos/acme/widget/pulls');
  assert.deepEqual(JSON.parse(f.api.seen[0].body), create);
  assert.equal(f.api.seen[0].headers.authorization, `Bearer ${FAKE_GITHUB_TOKEN}`);
  const owned = await call(f.broker.url, 'POST', '/github/repos/Octo/Gadget/pulls',
    json({ title: 't', head: `octo:${PUSH_PREFIX}fix-2`, base: 'v6' }));
  assert.equal(owned.status, 200);
  // A duplicated head reaches GitHub once, with the value that was checked.
  const dup = await call(f.broker.url, 'POST', '/github/repos/acme/widget/pulls',
    { body: `{"title":"t","head":"main","base":"main","head":"${PUSH_PREFIX}fix-3"}` });
  assert.equal(dup.status, 200);
  assert.equal(f.api.seen[2].body, `{"title":"t","head":"${PUSH_PREFIX}fix-3","base":"main"}`);
  assert.equal(f.api.seen.length, 3);

  const pulls = '/github/repos/acme/widget/pulls';
  const bad = [
    ['the default branch as head', pulls, { title: 't', head: 'main', base: 'main' }, 403],
    ['a look-alike head', pulls, { title: 't', head: 'clankerx/fix', base: 'main' }, 403],
    ['the bare prefix', pulls, { title: 't', head: PUSH_PREFIX, base: 'main' }, 403],
    ['another owner\'s branch', pulls, { title: 't', head: `evil:${PUSH_PREFIX}fix`, base: 'main' }, 403],
    ['no head', pulls, { title: 't', base: 'main' }, 403],
    ['a head repository', pulls, { title: 't', head: `${PUSH_PREFIX}fix`, head_repo: 'evil/widget', base: 'main' }, 403],
    ['an issue conversion', pulls, { issue: 7, head: `${PUSH_PREFIX}fix`, base: 'main' }, 403],
    ['a field spelled another way', pulls, { title: 't', Head: 'main', head: `${PUSH_PREFIX}fix`, base: 'main' }, 403],
    ['no base', pulls, { title: 't', head: `${PUSH_PREFIX}fix` }, 400],
    ['another repository', '/github/repos/other/repo/pulls', { title: 't', head: `${PUSH_PREFIX}fix`, base: 'main' }, 403],
    ['a query', `${pulls}?state=open`, { title: 't', head: `${PUSH_PREFIX}fix`, base: 'main' }, 403],
  ];
  for (const [what, target, body, status] of bad) {
    const got = await call(f.broker.url, 'POST', target, json(body));
    assert.equal(got.status, status, `${what} answered ${got.status}`);
  }
  const notJson = await call(f.broker.url, 'POST', pulls, { body: 'head=main' });
  assert.equal(notJson.status, 400);
  for (const [method, target] of [
    ['PATCH', '/github/repos/acme/widget/pulls/7'],
    ['PUT', '/github/repos/acme/widget/pulls/7/merge'],
    ['POST', '/github/repos/acme/widget/pulls/7/reviews'],
    ['POST', '/github/repos/acme/widget/pulls/7/comments'],
    ['POST', '/github/repos/acme/widget/issues'],
    ['POST', '/github/repos/acme/widget/issues/7/comments'],
    ['POST', '/github/repos/acme/widget/issues/7/labels'],
    ['PATCH', '/github/repos/acme/widget/issues/7'],
    ['POST', '/github/repos/acme/widget/git/refs'],
    ['PATCH', '/github/repos/acme/widget/git/refs/heads/main'],
    ['PUT', '/github/repos/acme/widget/contents/README.md'],
    ['POST', '/github/repos/acme/widget/merges'],
    ['POST', '/github/repos/acme/widget/forks'],
    ['POST', '/github/graphql'],
  ]) {
    const got = await call(f.broker.url, method, target, json({ head: `${PUSH_PREFIX}fix`, base: 'main' }));
    assert.equal(got.status, 403, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.api.seen.length, 3, 'GitHub must not see a refused write');

  const reviewer = await fixture();
  const none = await call(reviewer.broker.url, 'POST', pulls, json({ title: 't', head: `${PUSH_PREFIX}fix`, base: 'main' }));
  assert.equal(none.status, 403, 'the reviewer role opens no pull request');
  assert.equal(reviewer.api.seen.length, 0);
});

test('configuration: the scanner role needs a well-formed push prefix, and only it takes one', () => {
  assert.throws(() => loadConfig({ HIVE_BROKER_ROLE: 'scanner' }), /HIVE_BROKER_PUSH_PREFIX is required/);
  for (const prefix of ['clanker', '/clanker/', 'clanker//', '../', 'a/../', '.x/', 'x.lock/', 'clan ker/']) {
    assert.throws(() => loadConfig({ HIVE_BROKER_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: prefix }), /HIVE_BROKER_PUSH_PREFIX/, prefix);
  }
  assert.throws(() => loadConfig({ HIVE_BROKER_PUSH_PREFIX: 'clanker/' }), /only applies/);
  assert.equal(loadConfig({ HIVE_BROKER_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: 'hive/clanker/' }).pushPrefix, 'hive/clanker/');
  assert.equal(loadConfig({}).pushPrefix, '');
});

// The manifest generator is bash and cannot call the broker's parser, so it
// carries its own copy of the push-prefix rule. This keeps the two copies
// from drifting: each prefix is accepted by both or refused by both.
test('configuration: the manifest generator and the broker agree on the push prefix', { skip: !haveTools && 'needs bash' }, () => {
  const generator = path.join(__dirname, '..', 'clanker-brokered-k8s.sh');
  const prefixes = ['clanker/', 'hive/clanker/', 'a_b-c.d/', 'x.lock.y/', '_x/', '-x/',
    'clanker', '/clanker/', 'clanker//', '../', 'a/../', '.x/', 'x.lock/', 'a/x.lock/', 'clan ker/', 'main', 'a..b/'];
  for (const prefix of prefixes) {
    let broker = true;
    try {
      loadConfig({ HIVE_BROKER_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: prefix });
    } catch {
      broker = false;
    }
    const run = spawnSync('bash', [generator, 'hive-clanker'], {
      env: { PATH: process.env.PATH, HIVE_URL: 'https://hive.example', HIVE_BROKER_MODEL_URL: 'http://m.example',
        HIVE_BROKER_REPOS: 'acme/widget', HIVE_BROKERED_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: prefix },
      encoding: 'utf8',
    });
    const refusedPrefix = run.status !== 0 && /HIVE_BROKER_PUSH_PREFIX/.test(run.stderr);
    assert.ok(run.status === 0 || refusedPrefix, `${prefix}: generator failed for another reason: ${run.stderr}`);
    assert.equal(run.status === 0, broker, `${JSON.stringify(prefix)}: generator ${run.status === 0 ? 'accepts' : 'refuses'}, broker ${broker ? 'accepts' : 'refuses'}`);
  }
});

// scannerHive answers the hive routes bin/scanner-worker.sh uses, the way the
// hive does: one lane item, a claim held by login#instance, then released.
function scannerHive(req, res, body) {
  const send = (value) => {
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify(value));
  };
  const url = req.url;
  if (url.startsWith('/api/contribute/role-trust')) return send({ allowed: true, role: 'scanner', github_username: 'tester' });
  if (url.startsWith('/api/contribute/role-work?')) {
    return send({ role: 'scanner', lane: 'issues', total: 1,
      items: [{ repo: 'octo/gadget', number: 7, title: 'Fix the gadget', source: 'issues' }] });
  }
  const action = url.split('/').pop();
  if (url.startsWith('/api/contribute/role-work/') && ['claim', 'renew'].includes(action)) {
    const b = JSON.parse(body);
    return send({ ok: true, status: action === 'claim' ? 'claimed' : 'renewed', claim_ttl_s: 1800,
      claim: { repo: b.repo, number: b.number, source: 'issues', holder: `tester#${b.instance}` } });
  }
  if (url === '/api/contribute/role-work/release') return send({ ok: true, status: 'released' });
  if (url === '/api/contribute/worker-presence') return send({ ok: true });
  return false;
}

function scannerEnv(dir, brokerUrl) {
  fs.mkdirSync(path.join(dir, 'home'), { recursive: true });
  return {
    PATH: process.env.PATH,
    HOME: path.join(dir, 'home'),
    HIVE_CLANKER_BROKER_URL: brokerUrl,
    HIVE_CLANKER_PUSH_PREFIX: PUSH_PREFIX,
    HIVE_SCANNER_CONFIG: '/dev/null',
    HIVE_SCANNER_WORKER_STATE: path.join(dir, 'state'),
    HIVE_SCANNER_LEDGER: path.join(dir, 'ledger'),
    HIVE_SCANNER_POLL_SEC: '1',
    HIVE_SCANNER_PRESENCE: '0',
    HIVE_SCANNER_REST_SOURCES: '*',
    // The same owner/* spelling the broker's allowlist uses.
    HIVE_SCANNER_REPOS: 'acme/widget,octo/*',
    HIVE_LANE_CLAIM_SPREAD: '0',
  };
}

test('a process started by a brokered scanner worker can read no credential, and writes only through the allowlist', { skip: !haveTools }, async () => {
  const f = await scannerFixture({}, scannerHive);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-scan-'));
  const probeOut = path.join(dir, 'probe.out');
  const agent = path.join(dir, 'agent.sh');
  fs.writeFileSync(agent, `#!/bin/bash
{
  echo "== env"; env; cat /proc/self/environ 2>/dev/null | tr '\\0' '\\n'
  echo "== parent env"; cat "/proc/$PPID/environ" 2>/dev/null | tr '\\0' '\\n'
  echo "== files"; find "$HOME" "$HIVE_SCANNER_WORKER_STATE" -type f -exec cat {} + 2>/dev/null
  git config --show-origin --list 2>/dev/null
  echo "== broker"
  for target in /healthz /credentials /hive/api/config /github/user "/hive/api/contribute/role-trust?role=scanner"; do
    curl -sS -i --max-time 10 "$HIVE_CLANKER_BROKER_URL$target"
  done
  echo "== writes"
  for head in "${PUSH_PREFIX}fix-7" main; do
    printf 'pr %s %s\\n' "$head" "$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \\
      --data-binary "{\\"title\\":\\"t\\",\\"head\\":\\"$head\\",\\"base\\":\\"main\\"}" \\
      "$HIVE_CLANKER_GITHUB_API/repos/octo/gadget/pulls")"
  done
  echo "== prompt"; printf '%s\\n' "$1"
} >"${probeOut}" 2>&1
`, { mode: 0o755 });

  const env = { ...scannerEnv(dir, f.broker.url), HIVE_SCANNER_AGENT_CMD: agent };
  const worker = await run('bash', [path.join(BIN, 'scanner-worker.sh'), 'run', '--once'], env);
  assert.ok(fs.existsSync(probeOut), `the worker never ran the agent:\n${worker.stdout}\n${worker.stderr}`);
  const probe = fs.readFileSync(probeOut, 'utf8');

  noFake(probe, 'what the task process could read');
  noFake(worker.stdout + worker.stderr, 'the worker log');
  assert.match(probe, new RegExp(`HIVE_URL=${f.broker.url}/hive`));
  assert.match(probe, new RegExp(`ANTHROPIC_AUTH_TOKEN=${PLACEHOLDER}`));
  assert.doesNotMatch(probe, /^(GH_TOKEN|GITHUB_TOKEN|HIVE_SCANNER_TOKEN|ANTHROPIC_API_KEY)=/m);
  assert.match(probe, /Credential broker mode/);
  assert.match(probe, new RegExp(`refs/heads/${PUSH_PREFIX}`));
  assert.match(probe, new RegExp(`pr ${PUSH_PREFIX}fix-7 200`));
  assert.match(probe, /pr main 403/);
  // The worker's own lane, claim and release went through the broker as
  // role scanner, carrying the broker's token and never the placeholder.
  const urls = f.hive.seen.map((got) => got.url);
  assert.ok(urls.some((u) => u.startsWith('/api/contribute/role-trust?role=scanner')), urls.join(' '));
  assert.ok(urls.some((u) => u.startsWith('/api/contribute/role-work?role=scanner')), urls.join(' '));
  const claim = f.hive.seen.find((got) => got.url === '/api/contribute/role-work/claim');
  assert.ok(claim, 'the worker never claimed through the broker');
  assert.equal(JSON.parse(claim.body).repo, 'octo/gadget');
  assert.ok(f.hive.seen.some((got) => got.url === '/api/contribute/role-work/release'), 'the claim was never released');
  assert.ok(f.hive.seen.every((got) => got.headers.authorization === `Bearer ${FAKE_HIVE_TOKEN}`));
  assert.deepEqual(f.api.seen.map((got) => [got.method, got.url]), [['POST', '/repos/octo/gadget/pulls']],
    'only the allowed pull request reached GitHub');
  fs.rmSync(dir, { recursive: true, force: true });
});

test('scanner: the default agent runs without permission prompts in a checked task pod, and only there', { skip: !haveTools }, async () => {
  const f = await scannerFixture({}, scannerHive);
  const worker = {
    script: 'scanner-worker.sh', args: ['run', '--once'], baseEnv: scannerEnv,
    binVar: 'HIVE_SCANNER_AGENT_BIN', cmdVar: 'HIVE_SCANNER_AGENT_CMD',
  };
  const checked = await agentFlags(worker, f.broker.url);
  assert.ok(checked.flags.includes(FULL_ACCESS_FLAG), checked.stderr);
  assert.ok(checked.flags.includes('bypassPermissions'));
  assert.equal(checked.probes.length, 1);
  for (const [options, reason] of [
    [{ extra: { KUBERNETES_SERVICE_HOST: '' } }, /not in a Kubernetes pod/],
    [{ probeExit: 1 }, /egress probe did not pass/],
  ]) {
    const got = await agentFlags(worker, f.broker.url, options);
    assert.ok(!got.flags.includes(FULL_ACCESS_FLAG));
    assert.match(got.stderr, reason);
  }
});

test('fail closed: a brokered scanner worker refuses to start with a credential in reach, or as another role', { skip: !haveTools }, async () => {
  const f = await scannerFixture({}, scannerHive);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-scan-guard-'));
  const ran = path.join(dir, 'agent-ran');
  const agent = path.join(dir, 'agent.sh');
  fs.writeFileSync(agent, `#!/bin/bash\ntouch "${ran}"\n`, { mode: 0o755 });
  const base = { ...scannerEnv(dir, f.broker.url), HIVE_SCANNER_AGENT_CMD: agent };
  const leaked = 'FAKE-LEAKED-VALUE-not-a-secret';
  const worker = path.join(BIN, 'scanner-worker.sh');

  for (const [name, extra] of [
    ['GH_TOKEN', { GH_TOKEN: leaked }],
    ['HIVE_SCANNER_TOKEN', { HIVE_SCANNER_TOKEN: leaked }],
    ['GITHUB_TOKEN', { GITHUB_TOKEN: leaked }],
    ['ANTHROPIC_API_KEY', { ANTHROPIC_API_KEY: leaked }],
    ['HIVE_CLANKER_BROKER_URL', { HIVE_CLANKER_BROKER_URL: `http://user:${leaked}@127.0.0.1:1` }],
  ]) {
    const got = await run('bash', [worker, 'run', '--once'], { ...base, ...extra });
    assert.equal(got.status, 78, `${name}: exit ${got.status}\n${got.stderr}`);
    assert.match(got.stderr, new RegExp(name));
    assert.match(got.stderr, /fail closed/);
    assert.ok(!(got.stdout + got.stderr).includes(leaked), `${name}: the refusal printed the value`);
  }
  const role = await run('bash', [worker, 'run', '--once'], { ...base, HIVE_SCANNER_ROLE: 'adjudicator' });
  assert.equal(role.status, 78, role.stderr);
  assert.match(role.stderr, /role scanner only/);

  const tokenFile = path.join(base.HOME, '.config', 'hive', 'scanner-token');
  fs.mkdirSync(path.dirname(tokenFile), { recursive: true });
  fs.writeFileSync(tokenFile, `${leaked}\n`);
  const filed = await run('bash', [worker, 'run', '--once'], base);
  assert.equal(filed.status, 78);
  assert.match(filed.stderr, /scanner-token/);
  assert.ok(!fs.existsSync(ran), 'a refused worker still ran the agent');
  assert.equal(f.hive.seen.length, 0);
});

// ---------------------------------------------------------------------------
// The relay role (hivecommons/hive#26330): the broker of a split contributor
// relay. The relay process runs beside it in the same pod and declares the
// task in hand over loopback; task pods claim work, run the CLI the relay
// built, and reach GitHub and the model only through this broker, with the
// task token injected here.
// ---------------------------------------------------------------------------

const FAKE_TASK_TOKEN = 'FAKE-TASK-TOKEN-not-a-secret-0004';
const FAKE_TASK_BASIC = Buffer.from(`x-access-token:${FAKE_TASK_TOKEN}`).toString('base64');

// A broker in relay role in front of one fake upstream per family. The relay
// upstream stands in for the relay's task API in this pod.
async function relayFixture(overrides = {}, respond) {
  const relayApi = await upstream(respond);
  const api = await upstream(respond);
  const git = await upstream(respond);
  const model = await upstream(respond);
  const broker = await brokerWith({
    HIVE_BROKER_ROLE: 'relay',
    HIVE_BROKER_RELAY_URL: relayApi.url,
    HIVE_BROKER_REPOS: 'octo/*',
    HIVE_BROKER_GITHUB_API_URL: api.url,
    HIVE_BROKER_GITHUB_GIT_URL: git.url,
    HIVE_BROKER_MODEL_URL: `${model.url}/gateway`,
    HIVE_BROKER_MODEL_KEY: FAKE_MODEL_KEY,
    ...overrides,
  });
  return { relayApi, api, git, model, broker };
}

// declareTask posts the relay's declaration of the task in hand. The test
// client connects from 127.0.0.1, which is exactly the boundary the route
// checks: the relay runs in this pod.
async function declareTask(f, task = { task_id: 'task-1', task_gen: 3, repos: ['acme/widget'], github_token: FAKE_TASK_TOKEN }) {
  const got = await call(f.broker.url, 'POST', '/internal/task', json(task));
  assert.equal(got.status, 200, `declaring the task answered ${got.status}: ${got.body}`);
}

test('relay role: configuration refuses a long-lived GitHub token and requires the relay upstream', () => {
  assert.throws(() => loadConfig({ HIVE_BROKER_ROLE: 'relay', HIVE_BROKER_RELAY_URL: 'http://127.0.0.1:8388', HIVE_BROKER_GITHUB_TOKEN: 'x' }),
    /HIVE_BROKER_GITHUB_TOKEN is not used in the relay role/);
  assert.throws(() => loadConfig({ HIVE_BROKER_ROLE: 'relay' }),
    /HIVE_BROKER_RELAY_URL is required/);
  // The hive route table for the role is empty: a task pod has no hive routes.
  assert.deepEqual(HIVE_ROUTES.relay, []);
});

test('relay role: isLoopbackAddress is the whole internal-route boundary', () => {
  for (const yes of ['127.0.0.1', '::1', '::ffff:127.0.0.1']) assert.equal(isLoopbackAddress(yes), true, yes);
  for (const no of ['10.0.1.5', '192.168.1.1', '172.17.0.2', 'fd00::1', '']) assert.equal(isLoopbackAddress(no), false, no);
});

test('relay role: the task hand-off routes forward to the relay, and nothing else does', async () => {
  const f = await relayFixture();
  const claim = await call(f.broker.url, 'POST', '/relay/task/claim', json({ worker: 'task-pod-1' }));
  assert.equal(claim.status, 200);
  assert.equal(f.relayApi.seen.length, 1);
  assert.equal(f.relayApi.seen[0].method, 'POST');
  assert.equal(f.relayApi.seen[0].url, '/task/claim');
  assert.equal(JSON.parse(f.relayApi.seen[0].body).worker, 'task-pod-1');
  // The caller's credential headers never reach the relay upstream.
  assert.equal(f.relayApi.seen[0].headers.authorization, undefined);

  const result = await call(f.broker.url, 'POST', '/relay/task/result', json({ task_id: 'task-1', code: 0, output: 'done' }));
  assert.equal(result.status, 200);
  assert.equal(f.relayApi.seen.length, 2);
  assert.equal(f.relayApi.seen[1].url, '/task/result');

  const status = await call(f.broker.url, 'GET', '/relay/task/status?task_id=task-1');
  assert.equal(status.status, 200);
  assert.equal(f.relayApi.seen.length, 3);
  assert.equal(f.relayApi.seen[2].url, '/task/status?task_id=task-1');

  for (const [method, target] of [
    ['POST', '/relay/task/cancel'], ['GET', '/relay/task/claim'], ['POST', '/relay/other'],
    ['POST', '/relay/task/claim/extra'], ['DELETE', '/relay/task/claim'],
  ]) {
    const got = await call(f.broker.url, method, target, { body: 'x' });
    assert.equal(got.status, 403, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.relayApi.seen.length, 3, 'the relay upstream must not see a refused route');
});

test('relay role: the internal task declaration is validated, applied and cleared', async () => {
  const f = await relayFixture();
  // Before any declaration, GitHub and git are closed: no task, no credential.
  // A listed repository (octo/*) passes the allowlist and then fails on the
  // missing credential with 503; the task's repository fails earlier, 403,
  // because with no scope it is not readable at all.
  const closed = await call(f.broker.url, 'GET', '/github/repos/octo/gadget/pulls');
  assert.equal(closed.status, 503, `an undeclared task answered ${closed.status}`);
  const closedUnlisted = await call(f.broker.url, 'GET', '/github/repos/acme/widget/pulls');
  assert.equal(closedUnlisted.status, 403);
  const closedGit = await call(f.broker.url, 'GET', '/git/octo/gadget/info/refs?service=git-upload-pack');
  assert.equal(closedGit.status, 503);

  for (const bad of [
    {}, { task_id: 'x' }, { task_id: 'x', github_token: 't' }, { task_id: 'x', github_token: 't', repos: [] },
    { task_id: 'x', github_token: 't', repos: ['acme/*'] }, { task_id: 'x', github_token: 't', repos: ['acme/widget/extra'] },
    { task_id: 'x', github_token: 't', repos: ['../climb'] }, { task_id: 'x', github_token: 't', repos: 'acme/widget' },
  ]) {
    const got = await call(f.broker.url, 'POST', '/internal/task', json(bad));
    assert.equal(got.status, 400, `a malformed declaration was accepted: ${JSON.stringify(bad)}`);
  }
  await declareTask(f);

  const read = await call(f.broker.url, 'GET', '/github/repos/acme/widget/pulls?state=open');
  assert.equal(read.status, 200);
  assert.equal(f.api.seen[0].headers.authorization, `Bearer ${FAKE_TASK_TOKEN}`);
  // Reads are wider than writes: the operator's HIVE_BROKER_REPOS list counts.
  const listed = await call(f.broker.url, 'GET', '/github/repos/octo/gadget/pulls');
  assert.equal(listed.status, 200);
  const unlisted = await call(f.broker.url, 'GET', '/github/repos/other/repo/pulls');
  assert.equal(unlisted.status, 403);

  const clear = await call(f.broker.url, 'DELETE', '/internal/task');
  assert.equal(clear.status, 200);
  const after = await call(f.broker.url, 'GET', '/github/repos/octo/gadget/pulls');
  assert.equal(after.status, 503, 'the write scope and credential outlived the task');
  // Unknown internal routes and methods are refused, never forwarded.
  const unknown = await call(f.broker.url, 'POST', '/internal/task/clear', { body: 'x' });
  assert.equal(unknown.status, 403);
  assert.equal(f.relayApi.seen.length, 0, 'an internal route must never be forwarded');
});

test('relay role: GitHub writes are the fixer allowlist, for the task in hand only', async () => {
  const f = await relayFixture();
  await declareTask(f);
  const writes = [
    ['POST', '/github/repos/acme/widget/pulls', '{"title":"fix","head":"fix/x","base":"main"}'],
    ['PATCH', '/github/repos/acme/widget/pulls/7', '{"title":"fix v2"}'],
    ['POST', '/github/repos/acme/widget/issues/7/comments', '{"body":"done"}'],
  ];
  for (const [method, target, body] of writes) {
    const got = await call(f.broker.url, method, target, { headers: { 'content-type': 'application/json' }, body });
    assert.equal(got.status, 200, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.api.seen.length, writes.length);
  for (const got of f.api.seen) assert.equal(got.headers.authorization, `Bearer ${FAKE_TASK_TOKEN}`);

  // A pull create carries only the plain create fields, exactly as the
  // scanner role enforces (hivecommons/hive#26382 review): `issue` would
  // convert an arbitrary open issue of the repository into a pull request —
  // a write the doc table never promised the task pod.
  for (const body of [
    '{"title":"x","issue":5}',
    '{"title":"x","head":"fix/x","base":"main","issue":"https://github.com/acme/widget/issues/9"}',
  ]) {
    const got = await call(f.broker.url, 'POST', '/github/repos/acme/widget/pulls', { headers: { 'content-type': 'application/json' }, body });
    assert.equal(got.status, 403, `a pull create with a smuggled field answered ${got.status}: ${body}`);
  }
  assert.equal(f.api.seen.length, writes.length, 'GitHub must not see a refused pull create');

  const refused = [
    ['POST', '/github/repos/octo/gadget/pulls'], // listed for reads, not the task's write repo
    ['POST', '/github/repos/acme/widget/issues'],
    ['PATCH', '/github/repos/acme/widget/pulls/abc'],
    ['POST', '/github/repos/acme/widget/pulls/7/comments'],
    ['PUT', '/github/repos/acme/widget/pulls/7'],
    ['DELETE', '/github/repos/acme/widget/pulls/7'],
    ['POST', '/github/repos/acme/widget/git/refs'],
    ['POST', '/github/user'],
  ];
  for (const [method, target] of refused) {
    const got = await call(f.broker.url, method, target, { body: 'x' });
    assert.equal(got.status, 403, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.api.seen.length, writes.length, 'GitHub must not see a refused write');
});

// pkt-line helper: one command, the flush, then packfile bytes. A pkt-line's
// declared length counts the four length bytes themselves, as git's does.
function relayPushBody(...commands) {
  const parts = [];
  for (const [i, cmd] of commands.entries()) {
    const payload = i === 0 ? `${cmd}\0side-band-64k report-status` : cmd;
    parts.push(`${(payload.length + 4).toString(16).padStart(4, '0')}${payload}`);
  }
  return parts.join('') + '0000' + 'PACK\x00\x00\x00\x02packdata';
}

test('relay role: git fetch works for the task in hand and the listed repos; push is the task\'s branches only', async () => {
  const f = await relayFixture();
  await declareTask(f);

  const refs = await call(f.broker.url, 'GET', '/git/acme/widget/info/refs?service=git-upload-pack');
  assert.equal(refs.status, 200);
  const listed = await call(f.broker.url, 'GET', '/git/octo/gadget/info/refs?service=git-upload-pack');
  assert.equal(listed.status, 200);
  const unlisted = await call(f.broker.url, 'GET', '/git/other/repo/info/refs?service=git-upload-pack');
  assert.equal(unlisted.status, 403);

  // A push of a branch to the task's repository: advertised, then sent.
  const pushRefs = await call(f.broker.url, 'GET', '/git/acme/widget/info/refs?service=git-receive-pack');
  assert.equal(pushRefs.status, 200);
  const newBranch = `${'0'.repeat(40)} ${'a'.repeat(40)} refs/heads/hive/fix-1`;
  const pushBodyBytes = relayPushBody(newBranch);
  // A real git client sends its whole push (commands, flush, pack) with a
  // declared content-length; pin that shape so the forwarded length is the
  // one the broker preserved, not one Node invented.
  const push = await call(f.broker.url, 'POST', '/git/acme/widget/git-receive-pack',
    { headers: { 'content-length': Buffer.byteLength(pushBodyBytes) }, body: pushBodyBytes });
  assert.equal(push.status, 200, push.body);
  assert.equal(f.git.seen.length, 4);
  const sent = f.git.seen[3];
  assert.equal(sent.url, '/acme/widget.git/git-receive-pack');
  assert.equal(sent.headers.authorization, `Basic ${FAKE_TASK_BASIC}`);
  assert.ok(sent.body.includes('refs/heads/hive/fix-1'), 'the push body must arrive intact');
  assert.ok(sent.body.endsWith('PACK\x00\x00\x00\x02packdata'), 'the packfile must arrive intact');
  // The declared content-length still covers exactly the bytes forwarded.
  assert.equal(Number(sent.headers['content-length']), Buffer.byteLength(pushBodyBytes));

  // A push updating two branches at once is one request, both commands legal.
  const update = `${'b'.repeat(40)} ${'c'.repeat(40)} refs/heads/hive/fix-1`;
  const twoBody = relayPushBody(newBranch, update);
  const two = await call(f.broker.url, 'POST', '/git/acme/widget/git-receive-pack',
    { headers: { 'content-length': Buffer.byteLength(twoBody) }, body: twoBody });
  assert.equal(two.status, 200);

  // Every other push shape is refused before GitHub sees a byte.
  const refused = [
    ['POST', '/git/octo/gadget/git-receive-pack', relayPushBody(newBranch)], // read-listed, not the task's write repo
    ['POST', '/git/acme/widget/git-receive-pack', relayPushBody(`${'a'.repeat(40)} ${'0'.repeat(40)} refs/heads/hive/fix-1`)], // delete
    ['POST', '/git/acme/widget/git-receive-pack', relayPushBody(`${'0'.repeat(40)} ${'a'.repeat(40)} refs/tags/v1`)], // tag
    ['POST', '/git/acme/widget/git-receive-pack', relayPushBody(`${'0'.repeat(40)} ${'a'.repeat(40)} refs/pull/9/head`)], // not a branch
    ['POST', '/git/acme/widget/git-receive-pack', 'not a pkt-line stream at all'],
    // The relay role enforces the same identity check the scanner role does:
    // a body the broker cannot read as plain bytes cannot have its ref
    // commands inspected, so it is refused rather than passed on unchecked
    // (hivecommons/hive#26382 review).
    ['POST', '/git/acme/widget/git-receive-pack', relayPushBody(newBranch), { 'content-encoding': 'gzip' }],
  ];
  const seenBefore = f.git.seen.length;
  for (const [method, target, body, headers] of refused) {
    const got = await call(f.broker.url, method, target, headers ? { headers, body } : { body });
    assert.equal(got.status, 403, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.git.seen.length, seenBefore, 'GitHub must not see a refused push');
});

test('relay role: push command parsing refuses malformed and oversized command lists', () => {
  const ok = parsePushCommands(Buffer.from(relayPushBody(`${'0'.repeat(40)} ${'a'.repeat(40)} refs/heads/x`)));
  assert.equal(ok.ok, true);
  assert.equal(ok.commands, 1);
  // A command stream whose flush never arrives is incomplete, not wrong.
  const incomplete = parsePushCommands(Buffer.from('00a4' + 'x'.repeat(90)));
  assert.equal(incomplete.incomplete, true);
  assert.equal(parsePushCommands(Buffer.from('zzzz')).ok, false);
  // A shallow checkout's grafts precede the ref updates.
  const pkt = (line) => `${(line.length + 4).toString(16).padStart(4, '0')}${line}`;
  const update = `${'0'.repeat(40)} ${'a'.repeat(40)} refs/heads/x\0report-status`;
  const shallow = parsePushCommands(Buffer.from(`${pkt(`shallow ${'b'.repeat(40)}\n`)}${pkt(update)}0000`));
  assert.equal(shallow.ok, true);
  assert.equal(shallow.commands, 1);
  assert.equal(parsePushCommands(Buffer.from(`${pkt('shallow nope\n')}0000`)).ok, false);
});

test('relay role: no answer to a task pod contains the task token, even when an upstream reflects it', async () => {
  const f = await relayFixture({}, (req, res) => {
    if (req.url === '/task/claim') {
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ type: 'task', task_id: 'task-1', command: { bin: 'x', args: [] }, token: FAKE_TASK_TOKEN }));
      return true;
    }
    if (req.url.startsWith('/repos/')) {
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ echo: FAKE_TASK_TOKEN, basic: FAKE_TASK_BASIC }));
      return true;
    }
    return false;
  });
  await declareTask(f);
  const read = await call(f.broker.url, 'GET', '/github/repos/acme/widget/pulls');
  // A reflected credential is cut with the connection, as in the reviewer
  // role: whatever reached the pod holds no token, head or body.
  assert.ok(read.cut || read.status === 200, `the GitHub read answered ${read.status}`);
  assert.ok(!read.body.includes(FAKE_TASK_TOKEN), 'a GitHub answer leaked the task token');
  assert.ok(!read.body.includes(FAKE_TASK_BASIC), 'a GitHub answer leaked the task token basic form');
  const claim = await call(f.broker.url, 'POST', '/relay/task/claim', json({ worker: 'w' }));
  assert.ok(claim.cut || !claim.body.includes(FAKE_TASK_TOKEN), 'a claim bundle leaked the task token');
});

test('relay role: the model routes are unchanged from the reviewer role', async () => {
  const f = await relayFixture();
  const msg = await call(f.broker.url, 'POST', '/model/v1/messages', { body: '{}' });
  assert.equal(msg.status, 200);
  assert.equal(f.model.seen[0].headers.authorization, `Bearer ${FAKE_MODEL_KEY}`);
  const refused = await call(f.broker.url, 'POST', '/model/admin/keys', { body: '{}' });
  assert.equal(refused.status, 403);
});

test('a configured task key is asked of every request, as a bearer token or a basic password', async () => {
  const f = await fixture({ HIVE_BROKER_TASK_KEY: 'turn-key' });
  const read = '/hive/api/contribute/pr-read?repo=acme/widget&number=7';
  const basic = (text) => `Basic ${Buffer.from(text).toString('base64')}`;
  for (const authorization of [undefined, 'Bearer wrong', 'Bearer', basic('review:wrong')]) {
    const res = await call(f.broker.url, 'GET', read, { headers: authorization ? { authorization } : {} });
    assert.equal(res.status, 401, String(authorization));
    assert.match(res.headers['www-authenticate'], /^Basic /);
  }
  f.hive.seen.length = 0;
  for (const authorization of ['Bearer turn-key', basic('review:turn-key')]) {
    assert.equal((await call(f.broker.url, 'GET', read, { headers: { authorization } })).status, 200);
  }
  assert.deepEqual(f.hive.seen.map((r) => r.headers.authorization), Array(2).fill(`Bearer ${FAKE_HIVE_TOKEN}`));
  assert.ok(!f.broker.lines.join('\n').includes('turn-key'));
});

test('a task key file that cannot be read refuses every request', async () => {
  const f = await fixture({ HIVE_BROKER_TASK_KEY_FILE: path.join(os.tmpdir(), 'no-such-task-key') });
  const res = await call(f.broker.url, 'GET', '/healthz', { headers: { authorization: 'Bearer ' } });
  assert.equal(res.status, 401);
});
