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
//
// The reviewer fixture is read-only GitHub; the scanner fixture
// (SCANNER_ENV) adds the narrow write allowlist: pushes and pull-request
// creates under the worker's own branch prefix and nothing else.

const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { test, after } = require('node:test');

const { createBroker, loadConfig, leakGuard, parsePushCommands } = require('../clanker-broker.js');

const BIN = path.join(__dirname, '..');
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
    // The pull-request create is the scanner's one write; a reviewer broker
    // refuses it like every other write.
    ['POST', '/github/repos/acme/widget/pulls'],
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
  const script = `. "${BIN}/lib/clanker-broker.sh"; clanker_broker_enter test && git ls-remote https://github.com/acme/widget`;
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

// ── the scanner role: the same split, plus a narrow GitHub write allowlist ──

// The broker configuration of a brokered scanner worker: the scanner's hive
// routes and a branch prefix of its own. Everything else (the credentials,
// the fake upstreams) is the shared fixture.
const SCANNER_ENV = {
  HIVE_BROKER_ROLE: 'scanner',
  HIVE_BROKER_PUSH_PREFIX: 'clanker',
};

// pkt builds one pkt-line; FLUSH ends a section. A git-receive-pack request
// body is a pkt-line command list ("<old> <new> <ref>", capabilities after a
// NUL on the first), a flush, then the packfile.
const pkt = (s) => (Buffer.byteLength(s, 'latin1') + 4).toString(16).padStart(4, '0') + s;
const FLUSH = '0000';
const OLD_SHA = '0123456789abcdef0123456789abcdef01234567';
const NEW_SHA = '89abcdef0123456789abcdef0123456789abcdef0';

function pushBody(...refs) {
  let body = '';
  refs.forEach((ref, i) => {
    body += pkt(`${OLD_SHA} ${NEW_SHA} ${ref}${i === 0 ? '\0report-status object-format=sha1' : ''}\n`);
  });
  return body + FLUSH + 'PACK\x00\x00\x00\x02\x00\x00\x00\x00';
}

test('scanner hive: the scanner\'s routes are forwarded with the broker token; the reviewer\'s are not', async () => {
  const f = await fixture(SCANNER_ENV);
  const trust = await call(f.broker.url, 'GET', '/hive/api/contribute/role-trust?role=scanner');
  assert.equal(trust.status, 200);
  const lane = await call(f.broker.url, 'GET', '/hive/api/contribute/role-work?role=scanner&limit=50&instance=w1&sources=issues');
  assert.equal(lane.status, 200);
  const claim = await call(f.broker.url, 'POST', '/hive/api/contribute/role-work/claim',
    json({ role: 'scanner', repo: 'acme/widget', number: 5, instance: 'w1' }));
  assert.equal(claim.status, 200);
  const renew = await call(f.broker.url, 'POST', '/hive/api/contribute/role-work/renew',
    json({ role: 'scanner', repo: 'acme/widget', number: 5, instance: 'w1' }));
  assert.equal(renew.status, 200);
  const release = await call(f.broker.url, 'POST', '/hive/api/contribute/role-work/release',
    json({ role: 'scanner', repo: 'acme/widget', number: 5, instance: 'w1', outcome: 'superseded', superseded_by: 'acme/widget#9' }));
  assert.equal(release.status, 200);
  const presence = await call(f.broker.url, 'POST', '/hive/api/contribute/worker-presence',
    json({ role: 'scanner', instance: 'w1', ttl_s: 120, items: [{ repo: 'acme/widget', number: 5, kind: 'issue', state: 'working' }] }));
  assert.equal(presence.status, 200);
  assert.equal(f.hive.seen.length, 5);
  for (const got of f.hive.seen) assert.equal(got.headers.authorization, `Bearer ${FAKE_HIVE_TOKEN}`);
  assert.equal(JSON.parse(f.hive.seen[2].body).repo, 'acme/widget');

  // The reviewer's read routes are not the scanner's, and neither is another
  // role or an unlisted repository.
  for (const [method, target, body] of [
    ['GET', '/hive/api/contribute/role-trust?role=reviewer'],
    ['GET', '/hive/api/contribute/review-queue'],
    ['GET', '/hive/api/contribute/pr-read?repo=acme/widget&number=5'],
    ['GET', '/hive/api/contribute/review-verdict'],
    ['POST', '/hive/api/contribute/review-verdict', { role: 'scanner', repo: 'acme/widget', number: 5 }],
    ['POST', '/hive/api/contribute/role-work/claim', { role: 'reviewer', repo: 'acme/widget', number: 5, instance: 'w1' }],
    ['POST', '/hive/api/contribute/role-work/claim', { role: 'scanner', repo: 'other/repo', number: 5, instance: 'w1' }],
  ]) {
    const got = await call(f.broker.url, method, target, json(body));
    assert.ok(got.status === 403 || got.status === 400, `${method} ${target} answered ${got.status}`);
  }
  assert.equal(f.hive.seen.length, 5, 'the hive must not see a refused request');
});

test('scanner git: a push of the worker\'s own prefixed branches is forwarded; every other ref is refused', async () => {
  const f = await fixture(SCANNER_ENV);
  const ad = await call(f.broker.url, 'GET', '/git/acme/widget/info/refs?service=git-receive-pack');
  assert.equal(ad.status, 200);
  const good = pushBody('refs/heads/clanker/fix-1', 'refs/heads/clanker/nested/fix-2');
  const push = await call(f.broker.url, 'POST', '/git/acme/widget/git-receive-pack', { body: good });
  assert.equal(push.status, 200);
  assert.equal(f.git.seen.length, 2);
  assert.equal(f.git.seen[1].url, '/acme/widget.git/git-receive-pack');
  assert.equal(f.git.seen[1].headers.authorization, `Basic ${FAKE_BASIC}`);
  // The forwarded body is the exact buffer that was checked.
  assert.equal(f.git.seen[1].body, good);

  const refusedRefs = [
    'refs/heads/main', 'refs/heads/develop', 'refs/tags/v1', 'refs/HEAD',
    'refs/heads/clanker', 'refs/heads/clanker/', 'refs/heads/clanker/..',
    'refs/heads/clanker/../evil', 'refs/heads/other/clanker/x',
  ];
  for (const ref of refusedRefs) {
    const got = await call(f.broker.url, 'POST', '/git/acme/widget/git-receive-pack', { body: pushBody(ref) });
    assert.equal(got.status, 403, `a push to ${ref} answered ${got.status}`);
  }
  // One ref outside the prefix refuses the whole push, not just that ref.
  const mixed = await call(f.broker.url, 'POST', '/git/acme/widget/git-receive-pack',
    { body: pushBody('refs/heads/clanker/fix-1', 'refs/heads/main') });
  assert.equal(mixed.status, 403);
  // A body that is not a readable command list is refused, never guessed at.
  for (const body of ['PACK', FLUSH, `${FLUSH}PACK`, pkt(`${OLD_SHA} ${NEW_SHA} refs/heads/clanker/x\n`), `zzzz${FLUSH}`,
    pkt(`${OLD_SHA} ${NEW_SHA} refs/heads/clanker/x\n`) + pkt('garbage\n') + FLUSH + 'PACK']) {
    const got = await call(f.broker.url, 'POST', '/git/acme/widget/git-receive-pack', { body });
    assert.ok(got.status === 403 || got.status === 400, `body ${JSON.stringify(body)} answered ${got.status}`);
  }
  const unlisted = await call(f.broker.url, 'POST', '/git/other/repo/git-receive-pack',
    { body: pushBody('refs/heads/clanker/fix-1') });
  assert.equal(unlisted.status, 403);
  assert.equal(f.git.seen.length, 2, 'GitHub must not see a refused push');
});

test('scanner git: a real git client in the task environment pushes a prefixed branch through the broker and nothing else', { skip: !haveTools || spawnSync('git', ['--version']).status !== 0 }, async () => {
  // A minimal smart-http receive-pack upstream: a valid empty-repo
  // advertisement, and a report-status answer, so a real `git push` runs to
  // completion against it.
  const pushes = [];
  const gitUpstream = http.createServer((req, res) => {
    if (req.url.endsWith('/info/refs?service=git-receive-pack')) {
      res.writeHead(200, { 'content-type': 'application/x-git-receive-pack-advertisement' });
      res.end(pkt('# service=git-receive-pack\n') + FLUSH +
        pkt(`${'0'.repeat(40)} capabilities^{}\0report-status object-format=sha1\n`) + FLUSH);
      return;
    }
    if (req.url.endsWith('/git-receive-pack')) {
      const chunks = [];
      req.on('data', (c) => chunks.push(c));
      req.on('end', () => {
        const body = Buffer.concat(chunks);
        pushes.push({ headers: req.headers, commands: parsePushCommands(body) });
        res.writeHead(200, { 'content-type': 'application/x-git-receive-pack-result' });
        res.end(pkt('unpack ok\n') + pkt('ok refs/heads/clanker/e2e\n') + FLUSH);
      });
      return;
    }
    res.writeHead(404);
    res.end();
  });
  const gitUrl = await listen(gitUpstream);
  const f = await fixture({ ...SCANNER_ENV, HIVE_BROKER_GITHUB_GIT_URL: gitUrl });
  const home = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-push-'));
  const repo = path.join(home, 'repo');
  fs.mkdirSync(repo);
  const gitEnv = { PATH: process.env.PATH, HOME: home };
  for (const args of [['init', '-q', '-b', 'work'],
    ['-c', 'user.email=t@example.org', '-c', 'user.name=t', 'commit', '-q', '--allow-empty', '-m', 'one']]) {
    const got = spawnSync('git', args, { cwd: repo, env: gitEnv });
    assert.equal(got.status, 0, `git ${args.join(' ')} failed: ${got.stderr}`);
  }
  const taskEnv = { PATH: process.env.PATH, HOME: home, HIVE_CLANKER_BROKER_URL: f.broker.url };
  const script = (ref) => `. "${BIN}/lib/clanker-broker.sh"; clanker_broker_enter test && git push -q https://github.com/acme/widget HEAD:${ref}`;
  const good = await run('bash', ['-c', script('refs/heads/clanker/e2e')], taskEnv);
  assert.equal(good.status, 0, good.stderr);
  assert.equal(pushes.length, 1, 'the push never reached the git upstream');
  assert.deepEqual(pushes[0].commands, ['refs/heads/clanker/e2e']);
  assert.equal(pushes[0].headers.authorization, `Basic ${FAKE_BASIC}`);
  // A push outside the prefix is refused by the broker: git fails, and the
  // upstream never sees the receive-pack request.
  const bad = await run('bash', ['-c', script('refs/heads/main')], taskEnv);
  assert.notEqual(bad.status, 0, 'a push to the default branch succeeded');
  assert.equal(pushes.length, 1, 'a refused push reached the git upstream');
  fs.rmSync(home, { recursive: true, force: true });
});

test('scanner github: opening a pull request from a prefixed branch is the one write allowed', async () => {
  const f = await fixture(SCANNER_ENV);
  const create = await call(f.broker.url, 'POST', '/github/repos/acme/widget/pulls',
    json({ title: 'Fix the widget', head: 'clanker/fix-1', base: 'main', body: 'Fixes #5' }));
  assert.equal(create.status, 200);
  assert.equal(f.api.seen.length, 1);
  assert.equal(f.api.seen[0].method, 'POST');
  assert.equal(f.api.seen[0].url, '/repos/acme/widget/pulls');
  assert.equal(f.api.seen[0].headers.authorization, `Bearer ${FAKE_GITHUB_TOKEN}`);
  assert.equal(JSON.parse(f.api.seen[0].body).head, 'clanker/fix-1');

  for (const [target, body] of [
    ['/github/repos/acme/widget/pulls', { title: 'x', head: 'main', base: 'main' }],
    ['/github/repos/acme/widget/pulls', { title: 'x', head: 'clanker', base: 'main' }],
    ['/github/repos/acme/widget/pulls', { title: 'x', head: 'clanker/', base: 'main' }],
    ['/github/repos/acme/widget/pulls', { title: 'x', head: 'clanker/..', base: 'main' }],
    ['/github/repos/acme/widget/pulls', { title: 'x', head: 'clanker/../evil', base: 'main' }],
    ['/github/repos/acme/widget/pulls', { title: 'x', head: 'eviler/clanker/x', base: 'main' }],
    ['/github/repos/acme/widget/pulls', { title: 'x', base: 'main' }],
    ['/github/repos/acme/widget/pulls', { title: 'x', head: 7, base: 'main' }],
    ['/github/repos/other/repo/pulls', { title: 'x', head: 'clanker/fix-1', base: 'main' }],
    ['/github/repos/acme/widget/pulls/7', { head: 'clanker/fix-1' }],
    ['/github/repos/acme/widget/pulls/7/merge', {}],
    ['/github/repos/acme/widget/issues', { title: 'x' }],
    ['/github/repos/acme/widget/labels', { name: 'x' }],
    ['/github/repos/acme/widget/pulls/7/comments', { body: 'x' }],
    ['/github/graphql', { query: 'mutation {}' }],
  ]) {
    const got = await call(f.broker.url, 'POST', target, json(body));
    assert.equal(got.status, 403, `POST ${target} ${JSON.stringify(body)} answered ${got.status}`);
  }
  // A differently-spelled key that a lenient decoder would fold onto "head"
  // is refused; a duplicated head is forwarded once, with the checked value.
  const folded = await call(f.broker.url, 'POST', '/github/repos/acme/widget/pulls',
    { body: '{"title":"x","Head":"clanker/fix-1","base":"main"}' });
  assert.equal(folded.status, 400);
  const dup = await call(f.broker.url, 'POST', '/github/repos/acme/widget/pulls',
    { body: '{"head":"main","head":"clanker/dup","title":"x"}' });
  assert.equal(dup.status, 200);
  assert.equal(f.api.seen.at(-1).body, '{"head":"clanker/dup","title":"x"}');
  // Reads still work; every other method still does not.
  assert.equal((await call(f.broker.url, 'GET', '/github/repos/acme/widget/pulls?state=open')).status, 200);
  assert.equal((await call(f.broker.url, 'PATCH', '/github/repos/acme/widget/pulls/7', json({ title: 'x' }))).status, 403);
  assert.equal((await call(f.broker.url, 'DELETE', '/github/repos/acme/widget/comments/1')).status, 403);
  assert.equal(f.api.seen.length, 3);
});

test('configuration: a push prefix belongs to the scanner role and must be a branch prefix', () => {
  assert.equal(loadConfig({ HIVE_BROKER_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: 'clanker' }).pushPrefix, 'clanker');
  assert.equal(loadConfig({ HIVE_BROKER_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: 'clanker/worker-1' }).pushPrefix, 'clanker/worker-1');
  assert.equal(loadConfig({ HIVE_BROKER_ROLE: 'scanner' }).pushPrefix, null);
  assert.equal(loadConfig({ HIVE_BROKER_ROLE: 'reviewer' }).role, 'reviewer');
  assert.throws(() => loadConfig({ HIVE_BROKER_PUSH_PREFIX: 'clanker' }), /only valid with the roles/);
  assert.throws(() => loadConfig({ HIVE_BROKER_ROLE: 'reviewer', HIVE_BROKER_PUSH_PREFIX: 'clanker' }), /only valid with the roles/);
  for (const bad of ['/clanker', 'clanker/', 'clanker//x', '..', 'clanker/..', '../clanker', 'a/b/c/d', 'clanker/x?']) {
    assert.throws(() => loadConfig({ HIVE_BROKER_ROLE: 'scanner', HIVE_BROKER_PUSH_PREFIX: bad }), /HIVE_BROKER_PUSH_PREFIX/,
      `prefix "${bad}" was accepted`);
  }
});

// scannerEnv is the environment of a brokered scanner worker: a broker
// address, its branch prefix, local gate and lane fixtures, and nothing that
// is a credential.
function scannerEnv(dir, brokerUrl) {
  fs.mkdirSync(path.join(dir, 'home'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'gate.json'), '{"allowed":true,"role":"scanner"}\n');
  fs.writeFileSync(path.join(dir, 'lane.json'),
    '{"total":1,"items":[{"repo":"acme/widget","number":5,"title":"Fix the widget","source":"issues","stage":""}]}\n');
  return {
    PATH: process.env.PATH,
    HOME: path.join(dir, 'home'),
    HIVE_CLANKER_BROKER_URL: brokerUrl,
    HIVE_CLANKER_BROKER_PUSH_PREFIX: 'clanker',
    HIVE_SCANNER_CONFIG: '/dev/null',
    HIVE_SCANNER_WORKER_STATE: path.join(dir, 'state'),
    HIVE_SCANNER_LEDGER: path.join(dir, 'ledger'),
    HIVE_SCANNER_POLL_SEC: '1',
    HIVE_LANE_CLAIM_SPREAD: '0',
    HIVE_SCANNER_GATE_FILE: path.join(dir, 'gate.json'),
    HIVE_SCANNER_LANE_FILE: path.join(dir, 'lane.json'),
  };
}

// A fake hive that answers a role-work claim the way the real one does: the
// holder names the instance the request sent, so the worker recognizes the
// claim as its own.
function claimAnsweringHive(req, res, body) {
  if (req.url.endsWith('/role-work/claim') || req.url.endsWith('/role-work/renew')) {
    const instance = (JSON.parse(body || '{}').instance) || 'w';
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ status: 'claimed', claim: { holder: `login#${instance}` }, claim_ttl_s: 3600 }));
    return true;
  }
  return false;
}

test('a process started by a brokered scanner worker can read no credential, and delivers through the broker', { skip: !haveTools }, async () => {
  const f = await fixture(SCANNER_ENV, claimAnsweringHive);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-scan-task-'));
  const probeOut = path.join(dir, 'probe.out');
  const agent = path.join(dir, 'agent.sh');
  fs.writeFileSync(agent, `#!/bin/bash
{
  echo "== env"; env; cat /proc/self/environ 2>/dev/null | tr '\\0' '\\n'
  echo "== parent env"; cat "/proc/$PPID/environ" 2>/dev/null | tr '\\0' '\\n'
  echo "== files"; find "$HOME" "${dir}/state" -type f -exec cat {} + 2>/dev/null
  git config --show-origin --list 2>/dev/null
  echo "== broker"
  for target in /healthz /credentials /env /github/user "/hive/api/contribute/role-trust?role=scanner" \\
      /github/repos/acme/widget/pulls /model/key/info /model/v1/models; do
    curl -sS -i --max-time 10 "$HIVE_CLANKER_BROKER_URL$target"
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
  // The probe really ran in broker mode and really reached the upstreams.
  assert.match(probe, new RegExp(`ANTHROPIC_AUTH_TOKEN=${PLACEHOLDER}`));
  assert.match(probe, new RegExp(`ANTHROPIC_BASE_URL=${f.broker.url}/model`));
  assert.match(probe, new RegExp(`HIVE_URL=${f.broker.url}/hive`));
  assert.doesNotMatch(probe, /^(GH_TOKEN|GITHUB_TOKEN|HIVE_SCANNER_TOKEN|ANTHROPIC_API_KEY)=/m);
  // The agent is told how to deliver: its own prefix, and the pull-request
  // create through the broker, not gh.
  assert.match(probe, /Credential broker mode/);
  assert.match(probe, /clanker\/<name>/);
  assert.match(probe, /\/pulls/);
  const claim = f.hive.seen.find((got) => got.url.endsWith('/role-work/claim'));
  assert.ok(claim, 'the claim never reached the hive through the broker');
  assert.equal(claim.headers.authorization, `Bearer ${FAKE_HIVE_TOKEN}`);
  assert.equal(JSON.parse(claim.body).repo, 'acme/widget');
  const presence = f.hive.seen.find((got) => got.url.endsWith('/worker-presence'));
  assert.ok(presence, 'the presence heartbeat never reached the hive through the broker');
  assert.ok(f.hive.seen.every((got) => got.headers.authorization === `Bearer ${FAKE_HIVE_TOKEN}`));
  assert.match(worker.stdout + worker.stderr, /pre-create cover check is off/);
  fs.rmSync(dir, { recursive: true, force: true });
});

test('fail closed: a brokered scanner worker refuses to start with a credential in reach', { skip: !haveTools }, async () => {
  const f = await fixture(SCANNER_ENV);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-scan-guard-'));
  const ran = path.join(dir, 'agent-ran');
  const agent = path.join(dir, 'agent.sh');
  fs.writeFileSync(agent, `#!/bin/bash\ntouch "${ran}"\n`, { mode: 0o755 });
  const base = { ...scannerEnv(dir, f.broker.url), HIVE_SCANNER_AGENT_CMD: agent };
  const leaked = 'FAKE-LEAKED-VALUE-not-a-secret';

  const cases = [
    ['GH_TOKEN', { GH_TOKEN: leaked }],
    ['HIVE_SCANNER_TOKEN', { HIVE_SCANNER_TOKEN: leaked }],
    ['ANTHROPIC_API_KEY', { ANTHROPIC_API_KEY: leaked }],
    ['SOME_NEW_BACKEND_TOKEN', { SOME_NEW_BACKEND_TOKEN: leaked }],
    ['HIVE_CLANKER_BROKER_URL', { HIVE_CLANKER_BROKER_URL: `http://user:${leaked}@127.0.0.1:1` }],
  ];
  for (const [name, extra] of cases) {
    const got = await run('bash', [path.join(BIN, 'scanner-worker.sh'), 'run', '--once'], { ...base, ...extra });
    assert.equal(got.status, 78, `${name}: exit ${got.status}\n${got.stderr}`);
    assert.match(got.stderr, new RegExp(name));
    assert.match(got.stderr, /fail closed/);
    assert.ok(!(got.stdout + got.stderr).includes(leaked), `${name}: the refusal printed the value`);
  }
  // The brokered shape itself is refused when configured for work it cannot
  // deliver: another role, non-issue lane sources, a missing prefix.
  for (const [name, extra] of [
    ['role', { HIVE_SCANNER_ROLE: 'adjudicator' }],
    ['sources', { HIVE_SCANNER_REST_SOURCES: 'rework_author_owned' }],
    ['sources-all', { HIVE_SCANNER_REST_SOURCES: '*' }],
    ['prefix', { HIVE_CLANKER_BROKER_PUSH_PREFIX: '' }],
  ]) {
    const got = await run('bash', [path.join(BIN, 'scanner-worker.sh'), 'run', '--once'], { ...base, ...extra });
    assert.equal(got.status, 78, `${name}: exit ${got.status}\n${got.stderr}`);
    assert.ok(got.stderr.includes('scanner-worker:'), `${name}: the refusal did not name itself`);
  }
  const tokenFile = path.join(base.HOME, '.config', 'hive', 'scanner-token');
  fs.mkdirSync(path.dirname(tokenFile), { recursive: true });
  fs.writeFileSync(tokenFile, `${leaked}\n`);
  const filed = await run('bash', [path.join(BIN, 'scanner-worker.sh'), 'run', '--once'], base);
  assert.equal(filed.status, 78);
  assert.match(filed.stderr, /scanner-token/);
  assert.ok(!fs.existsSync(ran), 'a refused worker still ran the agent');
  assert.equal(f.hive.seen.length, 0);
  fs.rmSync(dir, { recursive: true, force: true });
});

test('fail closed: with the broker down a brokered scanner worker makes no direct call, even with a hive in reach', { skip: !haveTools }, async () => {
  const direct = await upstream();
  const dead = await upstream();
  const deadUrl = dead.url;
  await closers.pop()();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'clanker-scan-down-'));
  // A live hive is one environment variable away: the exact situation in
  // which a fallback would "work". The broker address wins or nothing runs.
  const env = { ...scannerEnv(dir, deadUrl), HIVE_URL: direct.url, HIVE_SCANNER_PRESENCE: '0' };
  const got = await run('bash', [path.join(BIN, 'scanner-worker.sh'), 'run', '--once'], env);
  assert.equal(got.status, 0);
  assert.match(got.stdout + got.stderr, /refused|could not|unavailable|hub claim/i);
  assert.equal(direct.seen.length, 0, 'the worker called the hive directly when the broker was down');
  fs.rmSync(dir, { recursive: true, force: true });
});
