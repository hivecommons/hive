// #26032 — the dashboard auth proxy keeps one request record per request it
// serves, including the terminal sessions, gateway refusals and proxy error
// paths that never reach the Go request log behind it.
//
// The unit half drives request_log.js directly: the record's shape (the
// {"time","level"} prefix logread.parseHead reads, the query-value-free path,
// the bounded auth enum), the finish/close recording and logLevelled. The
// process half spawns the real server.js with HIVE_OUTPUT_LOG_DIR pointed at
// a temp directory and checks the records land in proxy.log through the
// existing output_log.js sink — for a static 200, a token-verified forward,
// the mutation gate's 401 (none and failed), the terminal gate's 401, and the
// websocket upgrades the server's 'upgrade' handler records itself.

import { strict as assert } from 'assert';
import { spawn } from 'child_process';
import { createServer } from 'http';
import net from 'net';
import fs from 'fs';
import os from 'os';
import path from 'path';
import { fileURLToPath } from 'url';
import {
  REQUEST_LOG_PATH_MAX,
  requestLogPath,
  requestLogLevel,
  proxyAuthOutcome,
  createRequestLogger,
  logLevelled,
} from './request_log.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const PROXY_PORT = 19161;
const GO_PORT = 19162;
const TEST_STATIC_DIR = path.join(__dirname, 'testdata', 'public');
const OUTPUT_DIR_ENV = 'HIVE_OUTPUT_LOG_DIR';

let failures = 0;
async function test(name, fn) {
  try {
    await fn();
    console.log(`  ok  ${name}`);
  } catch (err) {
    failures++;
    console.error(`  FAIL ${name}\n${err && err.stack}`);
  }
}

function tempDir() {
  return fs.mkdtempSync(path.join(os.tmpdir(), 'proxy-request-log-'));
}

function requestRecords(file) {
  return fs.readFileSync(file, 'utf8').split('\n').filter(Boolean)
    .map((l) => JSON.parse(l))
    .filter((r) => r.stream === 'stdout' && r.text.startsWith('{"time":"'))
    .map((r) => JSON.parse(r.text))
    .filter((r) => r.msg === 'request');
}

// A minimal Express-shaped req/res pair for driving the middleware.
function fakeReqRes(url, headers = {}) {
  const req = { method: 'GET', url, originalUrl: url, headers };
  const headers2 = {};
  const res = {
    statusCode: 200,
    headersSent: false,
    setHeader(k, v) { headers2[k.toLowerCase()] = v; },
    getHeader(k) { return headers2[k.toLowerCase()]; },
    on(ev, fn) { (this.handlers ||= {})[ev] = fn; },
    handlers: {},
  };
  return { req, res };
}

await test('requestLogPath keeps query keys, drops every query value', () => {
  assert.equal(requestLogPath('/a/b?token=abc&lines=5'), '/a/b?token=&lines=');
  assert.equal(requestLogPath('/a/b?flag'), '/a/b?flag=');
  assert.equal(requestLogPath('/terminal/ws?arg=x&code=SECRETCODE'), '/terminal/ws?arg=&code=');
  assert.equal(requestLogPath('/a/b'), '/a/b');
  assert.equal(requestLogPath(''), '/');
  // An absolute-form target with an invalid port makes new URL throw; the raw
  // URL must never be written down, query values included.
  assert.equal(requestLogPath('http://hive.local:99999/a/b?token=SECRET'), '/a/b?token=');
  assert.ok(!requestLogPath('http://hive.local:99999/a?token=SECRET').includes('SECRET'));
  assert.equal(requestLogPath('http://[bad/a?x=SECRET'), '/a?x=');
  assert.equal(requestLogPath(`/${'a'.repeat(REQUEST_LOG_PATH_MAX + 50)}`).length, REQUEST_LOG_PATH_MAX);
});

await test('requestLogLevel mirrors the Go level mapping', () => {
  assert.equal(requestLogLevel(200), 'info');
  assert.equal(requestLogLevel(304), 'info');
  assert.equal(requestLogLevel(0), 'info');
  assert.equal(requestLogLevel(400), 'warn');
  assert.equal(requestLogLevel(401), 'warn');
  assert.equal(requestLogLevel(403), 'warn');
  assert.equal(requestLogLevel(502), 'error');
});

await test('proxyAuthOutcome prefers a gate stamp, then the token, then public', () => {
  assert.equal(proxyAuthOutcome({ hiveAuth: 'failed' }), 'failed');
  assert.equal(proxyAuthOutcome({ hiveTokenVerified: true }), 'ok');
  assert.equal(proxyAuthOutcome({}), 'public');
});

await test('the middleware records one slog-shaped record per request', () => {
  const lines = [];
  const logger = createRequestLogger({
    emit: (l) => lines.push(l),
    now: (() => { let t = 1000; return () => (t += 500); })(),
    newId: () => 'deadbeefdeadbeef',
  });
  const { req, res } = fakeReqRes('/x?token=secret&lines=5');
  let nexted = false;
  logger.middleware(req, res, () => { nexted = true; });
  assert.ok(nexted);
  assert.equal(res.getHeader('X-Hive-Request-Id'), 'deadbeefdeadbeef');
  assert.equal(req.hiveRequestId, 'deadbeefdeadbeef');
  res.statusCode = 403;
  res.headersSent = true;
  res.handlers.finish();
  assert.equal(lines.length, 1);
  // The {"time":"...","level":"..."} prefix is what logread.parseHead reads.
  assert.match(lines[0], /^\{"time":"[^"]+","level":"warn","msg":"request"/);
  const rec = JSON.parse(lines[0]);
  assert.equal(rec.id, 'deadbeefdeadbeef');
  assert.equal(rec.method, 'GET');
  assert.equal(rec.path, '/x?token=&lines=');
  assert.equal(rec.status, 403);
  assert.equal(rec.duration_ms, 500);
  assert.equal(rec.auth, 'public');
  // close after finish records nothing further.
  res.handlers.close();
  assert.equal(lines.length, 1);
});

await test('a client hangup without a response records status 0', () => {
  const lines = [];
  const logger = createRequestLogger({ emit: (l) => lines.push(l), newId: () => 'id1' });
  const { req, res } = fakeReqRes('/y');
  req.hiveTokenVerified = true;
  logger.middleware(req, res, () => {});
  res.headersSent = false;
  res.handlers.close();
  assert.equal(lines.length, 1);
  const rec = JSON.parse(lines[0]);
  assert.equal(rec.status, 0);
  assert.equal(rec.auth, 'ok');
  // No socket accept stamp and no forward: neither pre-request field is
  // recorded, so the record's shape is unchanged from before #28839.
  assert.equal(rec.accept_ms, undefined);
  assert.equal(rec.forward_ms, undefined);
});

// #28839 — the gateway's half of the pre-handler wait: accept_ms on a
// socket's first request, forward_ms once server.js stamps the handoff to
// the Go API, and neither on a reused socket / an unforwarded request.
await test('the middleware records accept_ms and forward_ms', () => {
  const lines = [];
  let t = 5000;
  const logger = createRequestLogger({
    emit: (l) => lines.push(l),
    now: () => (t += 100),
    newId: () => 'feedfacefeedface',
  });
  const { req, res } = fakeReqRes('/z');
  req.socket = { hiveAcceptedAt: 4600 };
  logger.middleware(req, res, () => {});
  // server.js's apiProxy stamps the handoff while the request is in flight.
  req.hiveForwardAt = 5400;
  res.handlers.finish();
  assert.equal(lines.length, 1);
  const rec = JSON.parse(lines[0]);
  assert.equal(rec.duration_ms, 100);
  assert.equal(rec.accept_ms, 500); // request start (5100) - socket accept (4600)
  assert.equal(rec.forward_ms, 300); // upstream handoff (5400) - request start (5100)
});

await test('a reused socket records queue fields without accept_ms', () => {
  const lines = [];
  const logger = createRequestLogger({ emit: (l) => lines.push(l), newId: () => 'id2' });
  const socket = { hiveAcceptedAt: 100 };
  const { req: r1, res: s1 } = fakeReqRes('/a');
  r1.socket = socket;
  logger.middleware(r1, s1, () => {});
  s1.handlers.finish();
  const { req: r2, res: s2 } = fakeReqRes('/b');
  r2.socket = socket;
  logger.middleware(r2, s2, () => {});
  s2.handlers.finish();
  const first = JSON.parse(lines[0]);
  const second = JSON.parse(lines[1]);
  assert.ok(Number.isFinite(first.accept_ms), 'first request on a socket carries accept_ms');
  // A reused keep-alive socket's accept time predates the request, so no
  // accept_ms is recorded; and this request was never forwarded upstream.
  assert.equal(second.accept_ms, undefined);
  assert.equal(second.forward_ms, undefined);
});

await test('upgrade records a handshake decided outside Express and returns its id', () => {
  const lines = [];
  const logger = createRequestLogger({ emit: (l) => lines.push(l), newId: () => 'wsid42' });
  const req = { method: 'GET', url: '/terminal/ws?arg=a' };
  const id = logger.upgrade(req, 401, 'none');
  assert.equal(id, 'wsid42');
  const rec = JSON.parse(lines[0]);
  assert.equal(rec.msg, 'request');
  assert.equal(rec.method, 'GET');
  assert.equal(rec.path, '/terminal/ws?arg=');
  assert.equal(rec.status, 401);
  assert.equal(rec.level, 'warn');
  assert.equal(rec.auth, 'none');
});

await test('logLevelled prints slog-shaped JSON on the matching stream', () => {
  const origError = console.error;
  const origLog = console.log;
  const errLines = [];
  const outLines = [];
  console.error = (l) => errLines.push(l);
  console.log = (l) => outLines.push(l);
  try {
    logLevelled('error', '[proxy] GET /api/health → connect ECONNREFUSED');
    logLevelled('warn', '[terminal] 403');
    logLevelled('info', 'note');
  } finally {
    console.error = origError;
    console.log = origLog;
  }
  assert.equal(errLines.length, 2);
  assert.equal(outLines.length, 1);
  for (const [line, level] of [[errLines[0], 'error'], [errLines[1], 'warn'], [outLines[0], 'info']]) {
    assert.match(line, /^\{"time":"[^"]+","level":"/);
    const rec = JSON.parse(line);
    assert.equal(rec.level, level);
    assert.ok(rec.msg);
  }
});

// ── process half: the real server.js keeps request records in proxy.log ──────

// A key IS_HOSTED recognizes, so the terminal gate applies and its 401s can be
// exercised without a hub. Only the shape matters, not the key's owner.
const HOSTED_PUBLIC_KEY = 'a'.repeat(64);

// Ambient keys/modes a live hive host exports would make the proxy hosted (or
// not) for reasons this test does not control; strip them like server.test.js.
const AMBIENT_AUTH_ENV = [
  'HIVE_SESSION_KEY',
  'HIVE_SESSION_PUBLIC_KEY',
  'HIVE_SESSION_PUBLIC_KEY_PREV',
  'HIVE_TERMINAL_KEY',
  'HIVE_INGRESS_AUTHZ',
  'HIVE_AUTHORIZED_USERS',
  'HIVE_ID_FILE',
];
function hermeticEnv() {
  const env = { ...process.env };
  for (const k of AMBIENT_AUTH_ENV) delete env[k];
  return env;
}

function rawUpgrade(port, target, headers = {}) {
  return new Promise((resolve, reject) => {
    const sock = net.connect(port, '127.0.0.1', () => {
      sock.write(
        `GET ${target} HTTP/1.1\r\nHost: hive.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n` +
        `Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n` +
        Object.entries(headers).map(([k, v]) => `${k}: ${v}\r\n`).join('') + '\r\n',
      );
    });
    let data = '';
    const timer = setTimeout(() => { sock.destroy(); reject(new Error('upgrade timeout')); }, 8000);
    sock.on('data', (d) => { data += d.toString(); });
    sock.on('error', () => { clearTimeout(timer); resolve({ data, closed: true }); });
    sock.on('close', () => { clearTimeout(timer); resolve({ data, closed: true }); });
  });
}

async function runProxyRequestTests() {
  const dir = tempDir();
  let homeId = null;
  let health = null;
  let wsRefusal = null;
  let goSawRequestId = null;
  const mockGo = createServer((req, res) => {
    // The proxy forwards /api/health?token=secret with its query intact.
    if (new URL(req.url, 'http://go.test').pathname === '/api/health') {
      // #28839: the proxy's request id rides upstream, so the Go request
      // log can record it and join the two logs per request.
      goSawRequestId = req.headers['x-hive-request-id'];
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end('{"status":"ok"}');
      return;
    }
    res.writeHead(404);
    res.end('not found');
  });
  await new Promise((r) => mockGo.listen(GO_PORT, r));

  const env = {
    ...hermeticEnv(),
    HIVE_PROXY_PORT: String(PROXY_PORT),
    HIVE_API_PORT: String(GO_PORT),
    HIVE_TTYD_PORT: '19163',
    HIVE_DASHBOARD_TOKEN: 'req-log-test-token',
    HIVE_STATIC_DIR: TEST_STATIC_DIR,
    HIVE_SESSION_PUBLIC_KEY: HOSTED_PUBLIC_KEY,
    NODE_ENV: 'test',
    [OUTPUT_DIR_ENV]: dir,
  };
  const proc = spawn('node', ['server.js'], { cwd: __dirname, env, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  proc.stdout.on('data', (d) => { stdout += d; });
  proc.stderr.on('data', (d) => { process.stderr.write(d); });
  const started = new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`proxy start timeout\nstdout=${stdout}`)), 15000);
    proc.stdout.on('data', (d) => {
      if (d.toString().includes('[hive-proxy] Dashboard proxy on')) { clearTimeout(timer); resolve(); }
    });
    proc.on('error', reject);
  });
  try {
    await started;
    await new Promise((r) => setTimeout(r, 300));

    // A static document: 200, public, id echoed in the response header.
    const home = await fetch(`http://127.0.0.1:${PROXY_PORT}/`);
    assert.equal(home.status, 200);
    homeId = home.headers.get('x-hive-request-id');
    assert.match(homeId, /^[0-9a-f]{16}$/);

    // A token-verified forward: the record says the proxy admitted it.
    health = await fetch(`http://127.0.0.1:${PROXY_PORT}/api/health?token=secret`, {
      headers: { Authorization: 'Bearer req-log-test-token' },
    });
    assert.equal(health.status, 200);
    assert.equal(health.headers.get('x-hive-request-id').length, 16);

    // The mutation gate's 401 with no credentials, then with refused ones.
    const bare = await fetch(`http://127.0.0.1:${PROXY_PORT}/api/config/foo`, { method: 'POST' });
    assert.equal(bare.status, 401);
    const refused = await fetch(`http://127.0.0.1:${PROXY_PORT}/api/config/foo`, {
      method: 'POST',
      headers: { Authorization: 'Bearer wrong-token' },
    });
    assert.equal(refused.status, 401);

    // The terminal gate's 401: no credentials, then credentials that do not
    // verify. This is exactly the traffic the Go request log documents as its
    // own blind spot.
    const termBare = await fetch(`http://127.0.0.1:${PROXY_PORT}/terminal/token`);
    assert.equal(termBare.status, 401);
    const termBad = await fetch(`http://127.0.0.1:${PROXY_PORT}/terminal/token`, {
      headers: { Cookie: 'hive_hub_user=forged.v2.AAAA' },
    });
    assert.equal(termBad.status, 401);

    // Websocket upgrades the 'upgrade' handler records itself: a terminal
    // refusal whose raw 401 echoes the record's id, and an upgrade to a path
    // with no websocket, dropped without a response.
    wsRefusal = await rawUpgrade(PROXY_PORT, '/terminal/ws?arg=a');
    assert.match(wsRefusal.data, /^HTTP\/1\.1 401 Unauthorized\r\n/);
    assert.match(wsRefusal.data, /X-Hive-Request-Id: [0-9a-f]{16}\r\n/);
    const wsUnknown = await rawUpgrade(PROXY_PORT, '/nope');
    assert.equal(wsUnknown.closed, true);

    // Let the last records flush through the output log tee.
    await new Promise((r) => setTimeout(r, 500));
  } finally {
    proc.kill('SIGTERM');
    mockGo.close();
    await new Promise((r) => setTimeout(r, 300));
  }

  const recs = requestRecords(path.join(dir, 'proxy.log'));
  const byKey = (method, p, status) => recs.find(
    (r) => r.method === method && r.path === p && r.status === status);
  const findMany = (method, p, status) => recs.filter(
    (r) => r.method === method && r.path === p && r.status === status);

  await test('a static 200 is recorded as public with the header-echoed id', () => {
    const rec = byKey('GET', '/', 200);
    assert.ok(rec, JSON.stringify(recs));
    assert.equal(rec.auth, 'public');
    assert.equal(rec.level, 'info');
    assert.equal(rec.id, homeId);
    assert.ok(Number.isFinite(rec.duration_ms));
    assert.ok(!Number.isNaN(Date.parse(rec.time)));
    // Served by the proxy itself, never forwarded: no forward_ms.
    assert.equal(rec.forward_ms, undefined);
  });

  await test('a token-verified forward is recorded as ok with the query value removed', () => {
    const rec = byKey('GET', '/api/health?token=', 200);
    assert.ok(rec, JSON.stringify(recs));
    assert.equal(rec.auth, 'ok');
    assert.equal(rec.id, health.headers.get('x-hive-request-id'));
  });

  // #28839: the gateway's pre-handler wait — the forward to the Go API is
  // stamped, and the id the Go API received is the one the client saw, so
  // the proxy's record and the hive's record of the same request join.
  await test('a forwarded request carries forward_ms and sends its id upstream', () => {
    const rec = byKey('GET', '/api/health?token=', 200);
    assert.ok(rec, JSON.stringify(recs));
    assert.ok(Number.isFinite(rec.forward_ms), `forward_ms = ${rec.forward_ms}`);
    assert.ok(rec.forward_ms >= 0, `forward_ms = ${rec.forward_ms}`);
    assert.match(goSawRequestId, /^[0-9a-f]{16}$/);
    assert.equal(goSawRequestId, health.headers.get('x-hive-request-id'));
  });

  await test('the mutation gate 401s are recorded as none and failed', () => {
    const nones = findMany('POST', '/api/config/foo', 401);
    assert.equal(nones.length, 2, JSON.stringify(recs));
    assert.ok(nones.some((r) => r.auth === 'none'));
    assert.ok(nones.some((r) => r.auth === 'failed'));
    assert.ok(nones.every((r) => r.level === 'warn'));
  });

  await test('the terminal gate 401s are recorded as none and failed', () => {
    const nones = findMany('GET', '/terminal/token', 401);
    assert.equal(nones.length, 2, JSON.stringify(recs));
    assert.ok(nones.some((r) => r.auth === 'none'));
    assert.ok(nones.some((r) => r.auth === 'failed'));
  });

  await test('websocket refusals and dropped upgrades are recorded', () => {
    const refusal = byKey('GET', '/terminal/ws?arg=', 401);
    assert.ok(refusal, JSON.stringify(recs));
    assert.equal(refusal.auth, 'none');
    const ws401Id = /X-Hive-Request-Id: ([0-9a-f]{16})\r\n/.exec(wsRefusal.data)[1];
    assert.equal(refusal.id, ws401Id, 'the raw 401 names the record it belongs to');
    const dropped = byKey('GET', '/nope', 444);
    assert.ok(dropped, JSON.stringify(recs));
    assert.equal(dropped.auth, 'public');
  });
}

await runProxyRequestTests();

if (failures > 0) {
  console.error(`${failures} request_log test(s) failed`);
  process.exit(1);
}
console.log('request_log tests passed');
