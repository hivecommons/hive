'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { spawn } = require('child_process');
const net = require('net');
const os = require('os');
const path = require('path');

const { addressOnHost, authRejectReason, legalForwarderBind, makeServeLog, plan, requestHeadAuthorized, stripBrackets, tcpReachable } = require('./local-model-forwarder');

const FORWARDER = path.join(__dirname, 'local-model-forwarder.js');
// os.networkInterfaces()-shaped fixture: the loopback pair plus a container
// bridge gateway, as a plain rootful Linux host shows them.
const LINUX_INTERFACES = {
  lo: [{ address: '127.0.0.1', family: 'IPv4' }, { address: '::1', family: 'IPv6' }],
  docker0: [{ address: '172.17.0.1', family: 'IPv4' }],
};

// planDeps builds injectable plan dependencies: a fixed platform, the
// interfaces above (or a variant without the gateway) and a probe that
// answers from a map of `host:port` keys.
function planDeps({ platform = 'linux', interfaces = LINUX_INTERFACES, reachable = {}, gateway = '172.17.0.1' } = {}) {
  return {
    platform,
    interfaces,
    probe: (host, port) => Promise.resolve(Boolean(reachable[`${host}:${port}`])),
    gatewayOf: () => Promise.resolve(gateway),
  };
}

test('a loopback model server on a plain Linux host needs the forwarder', async () => {
  const result = await plan('http://127.0.0.1:11434/v1', 'docker', planDeps({ reachable: { '127.0.0.1:11434': true } }));
  assert.deepEqual(result, { forward: true, bind: '172.17.0.1', targetHost: '127.0.0.1', targetPort: 11434 });
});

test('the loopback target follows the address that answers, not a hardcoded one', async () => {
  // A `localhost` URL on a host whose server is only on IPv4 loopback: the
  // forwarder must target 127.0.0.1, the address that answered.
  const result = await plan('http://localhost:8080', 'docker', planDeps({ reachable: { '127.0.0.1:8080': true } }));
  assert.equal(result.forward, true);
  assert.equal(result.targetHost, '127.0.0.1');
  // The URL's own host is tried first: an ::1-only server forwards to ::1.
  const v6 = await plan('http://localhost:8080', 'docker', planDeps({ reachable: { '::1:8080': true } }));
  assert.equal(v6.targetHost, '::1');
});

test('no forwarder when the model server is not loopback, the host is not Linux, or the gateway already reaches it', async () => {
  const notLoopback = await plan('http://192.168.1.20:8000/v1', 'docker', planDeps());
  assert.equal(notLoopback.forward, false);
  assert.match(notLoopback.reason, /not loopback/);

  // A non-loopback hostname is not plan's to validate: the endpoint rewriter
  // resolves and checks it, so an unresolvable name must not fail the plan.
  const named = await plan('https://model-box.internal:8443/v1', 'docker', planDeps());
  assert.equal(named.forward, false);
  assert.match(named.reason, /not loopback/);

  const darwin = await plan('http://127.0.0.1:11434', 'docker', planDeps({ platform: 'darwin' }));
  assert.equal(darwin.forward, false);
  assert.match(darwin.reason, /reaches loopback on darwin/);

  const noGateway = await plan('http://127.0.0.1:11434', 'podman', planDeps({ gateway: null }));
  assert.equal(noGateway.forward, false);
  assert.match(noGateway.reason, /gateway/);

  // Docker Desktop, rootless runtimes and remote docker hosts: the gateway
  // from `network inspect` is not an address of this host.
  const offHost = await plan('http://127.0.0.1:11434', 'docker', planDeps({ interfaces: { lo: LINUX_INTERFACES.lo } }));
  assert.equal(offHost.forward, false);
  assert.match(offHost.reason, /not on this host/);

  // A server bound to 0.0.0.0 (or to the bridge itself) answers on the
  // gateway address, so the container reaches it through the alias directly.
  const gwReachable = await plan('http://127.0.0.1:11434', 'docker',
    planDeps({ reachable: { '172.17.0.1:11434': true, '127.0.0.1:11434': true } }));
  assert.equal(gwReachable.forward, false);
  assert.match(gwReachable.reason, /already reaches/);
});

test('a model server that answers nowhere on loopback fails the plan', async () => {
  await assert.rejects(
    plan('http://127.0.0.1:11434', 'docker', planDeps({})),
    /not reachable on loopback port 11434/,
  );
});

test('plan and serve agree on which bind addresses are legal', async () => {
  // A loopback-only server behind a bridge gateway outside RFC1918/ULA (a
  // daemon-configured CGNAT range that IS a host address): plan must fail
  // HERE, with this message — not print forward=yes for a bind serve would
  // refuse after the launcher has committed.
  const cgnatInterfaces = { lo: LINUX_INTERFACES.lo, cgnat0: [{ address: '100.64.0.1', family: 'IPv4' }] };
  await assert.rejects(
    plan('http://127.0.0.1:11434', 'docker',
      planDeps({ gateway: '100.64.0.1', interfaces: cgnatInterfaces, reachable: { '127.0.0.1:11434': true } })),
    /not an address the forwarder may bind/,
  );
  // A server that ANSWERS on such a gateway (bound to 0.0.0.0) still needs
  // no forwarder: the alias endpoint reaches it directly.
  const gwReachable = await plan('http://127.0.0.1:11434', 'docker',
    planDeps({ gateway: '100.64.0.1', interfaces: cgnatInterfaces, reachable: { '100.64.0.1:11434': true, '127.0.0.1:11434': true } }));
  assert.equal(gwReachable.forward, false);
  assert.match(gwReachable.reason, /already reaches/);
});

test('an https loopback server that needs the forwarder is refused, not forwarded unauthenticated', async () => {
  // The forwarder authenticates a connection by its first request's headers,
  // which TLS hides, so it must never be planned for an https target.
  await assert.rejects(plan('https://localhost/', 'docker', planDeps({ reachable: { '127.0.0.1:443': true } })),
    /https model server on loopback cannot be reached through the authenticating gateway forwarder/);
  // An https server that already answers on the gateway needs no forwarder.
  const direct = await plan('https://localhost/', 'docker', planDeps({ reachable: { '172.17.0.1:443': true } }));
  assert.equal(direct.forward, false);
});

test('requestHeadAuthorized accepts the key only as a bearer token or x-api-key', () => {
  const key = 'sk-local-123';
  const head = (...headers) => ['POST /v1/messages HTTP/1.1', 'Host: host.docker.internal', ...headers].join('\r\n');
  assert.equal(requestHeadAuthorized(head(`Authorization: Bearer ${key}`), key), true);
  assert.equal(requestHeadAuthorized(head(`authorization: bearer ${key}`), key), true);
  assert.equal(requestHeadAuthorized(head(`x-api-key: ${key}`), key), true);
  assert.equal(requestHeadAuthorized(head(`X-Api-Key:${key}`), key), true);
  assert.equal(requestHeadAuthorized(head(), key), false);
  assert.equal(requestHeadAuthorized(head('Authorization: Bearer sk-local-12'), key), false);
  assert.equal(requestHeadAuthorized(head(`Authorization: Basic ${key}`), key), false);
  assert.equal(requestHeadAuthorized(head(`X-Forwarded-Key: ${key}`), key), false);
  // An empty key authorizes nothing, even a request presenting an empty one.
  assert.equal(requestHeadAuthorized(head('x-api-key: '), ''), false);
  // Not an HTTP request line: nothing to authorize.
  assert.equal(requestHeadAuthorized(`garbage\r\nx-api-key: ${key}`, key), false);
});

test('addressOnHost matches gateway addresses with and without brackets', () => {
  assert.equal(addressOnHost('172.17.0.1', LINUX_INTERFACES), true);
  assert.equal(addressOnHost('[::1]', LINUX_INTERFACES), true);
  assert.equal(addressOnHost('172.17.0.2', LINUX_INTERFACES), false);
  assert.equal(stripBrackets('[::1]'), '::1');
});

test('tcpReachable resolves false for a closed port instead of rejecting', async () => {
  assert.equal(await tcpReachable('127.0.0.1', 1, 250), false);
});

test('authRejectReason distinguishes a non-HTTP head, a missing key and a wrong key', () => {
  const head = (...headers) => ['POST /v1/messages HTTP/1.1', 'Host: gw', ...headers].join('\r\n');
  assert.equal(authRejectReason('ping'), 'bad_head');
  assert.equal(authRejectReason(head()), 'missing_key');
  assert.equal(authRejectReason(head('X-Nothing: here')), 'missing_key');
  assert.equal(authRejectReason(head('Authorization: Bearer wrong-key')), 'bad_key');
  assert.equal(authRejectReason(head('x-api-key: wrong-key')), 'bad_key');
});

test('makeServeLog emits one line per reason per gap and carries the suppressed count', () => {
  const lines = [];
  let nowMs = 0;
  const log = makeServeLog({ now: () => nowMs, gapMs: 60000, write: (l) => lines.push(l) });
  log.record('WARN', 'rejections', 'missing_key', 'from 172.17.0.2');
  log.record('WARN', 'rejections', 'missing_key', 'from 172.17.0.3'); // same reason, inside the gap
  log.record('WARN', 'rejections', 'bad_key', 'from 172.17.0.4'); // a different reason logs at once
  assert.deepEqual(lines, ['WARN: missing_key from 172.17.0.2', 'WARN: bad_key from 172.17.0.4']);
  assert.equal(log.counts.rejections, 3);
  nowMs = 60000; // the gap has passed: the next line carries what was suppressed
  log.record('WARN', 'rejections', 'missing_key', 'from 172.17.0.5');
  assert.deepEqual(lines[2], 'WARN: missing_key from 172.17.0.5 [1 suppressed]');
  assert.equal(log.summary(), 'stats: connections=0 rejections=4 upstream_failures=0 client_errors=0');
});

// serveForwarder spawns `--serve` and resolves once it printed its port.
const KEY = 'sk-forwarder-test';

function serveForwarder(args, key = KEY) {
  const env = { ...process.env, HIVE_LOCAL_MODEL_KEY: key };
  const child = spawn(process.execPath, [FORWARDER, '--serve', ...args], { stdio: ['ignore', 'pipe', 'pipe'], env });
  return new Promise((resolve, reject) => {
    let out = '';
    let settled = false;
    const fail = (msg) => {
      if (settled) return;
      settled = true;
      child.kill('SIGKILL');
      reject(new Error(`${msg}: ${out}`));
    };
    child.stdout.on('data', (chunk) => {
      out += chunk;
      const port = /(?:^|\n)port=(\d+)/.exec(out);
      if (port && !settled) { settled = true; resolve({ child, port: Number(port[1]) }); }
    });
    child.stderr.on('data', (chunk) => { out += chunk; });
    child.on('exit', (code) => fail(`the forwarder exited with ${code} before listening`));
    setTimeout(() => fail('the forwarder did not report a port'), 5000);
  });
}

// echoServer listens on 127.0.0.1:0 and answers every connection with the
// bytes it received, so a forwarding round trip is observable; connections
// counts how many connections ever reached it.
function echoServer() {
  const state = { connections: 0 };
  const server = net.createServer((socket) => { state.connections += 1; socket.pipe(socket); });
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => resolve({ server, port: server.address().port, state }));
  });
}

// exchange connects to host:port (from localAddress when given), writes
// payload and resolves with everything read until the peer closes or until
// `until` matches, plus the address the forwarder saw the client connect from.
function exchange({ host, port, localAddress, payload, until }) {
  return new Promise((resolve, reject) => {
    const socket = net.connect({ host, port, localAddress });
    let seen = '';
    // The local address is read at connect: once the peer has closed the
    // connection (the forwarder's 401 path), socket.localAddress is undefined.
    let from;
    const finish = () => { socket.destroy(); resolve({ seen, from }); };
    socket.once('connect', () => { from = socket.localAddress; socket.write(payload); });
    socket.once('error', reject);
    socket.on('data', (chunk) => { seen += chunk; if (until && seen.includes(until)) finish(); });
    socket.once('end', finish);
    setTimeout(() => reject(new Error(`no reply through the forwarder (saw ${JSON.stringify(seen)})`)), 5000);
  });
}

const authedRequest = (header) => `POST /v1/messages HTTP/1.1\r\nHost: gw\r\n${header}\r\nContent-Length: 4\r\n\r\nping`;

test('serve forwards an authenticated connection between the container-facing port and the loopback target', async () => {
  const target = await echoServer();
  const { child, port } = await serveForwarder(['--bind', '127.0.0.1', '--target-port', String(target.port)]);
  try {
    for (const header of [`Authorization: Bearer ${KEY}`, `x-api-key: ${KEY}`]) {
      const request = authedRequest(header);
      const { seen } = await exchange({ host: '127.0.0.1', port, payload: request, until: 'ping' });
      // The whole request, head included, reaches the target byte for byte.
      assert.equal(seen, request);
    }
    assert.equal(target.state.connections, 2);
  } finally {
    child.kill('SIGKILL');
    target.server.close();
  }
});

// nonLoopbackPrivateIPv4 returns a private, non-loopback IPv4 address of this
// host (a CI runner's eth0), or '' when the host has none.
function nonLoopbackPrivateIPv4() {
  for (const entries of Object.values(os.networkInterfaces())) {
    for (const entry of entries || []) {
      if (entry.family === 'IPv4' && !entry.internal && legalForwarderBind(entry.address)) return entry.address;
    }
  }
  return '';
}

test('serve rejects an unauthenticated request from a non-loopback address without reaching the model server', async (t) => {
  // The forwarder's whole exposure is to non-loopback peers (other
  // containers on the bridge, LAN hosts), so this binds a private,
  // non-loopback address of this host the way the forwarder binds the
  // bridge gateway, and connects from that address.
  const address = nonLoopbackPrivateIPv4();
  if (!address) { t.skip('this host has no private non-loopback IPv4 address'); return; }
  const target = await echoServer();
  const { child, port } = await serveForwarder(['--bind', address, '--target-port', String(target.port)]);
  try {
    for (const header of ['X-Nothing: here', 'Authorization: Bearer wrong-key', 'x-api-key: wrong-key']) {
      const { seen, from } = await exchange({ host: address, port, localAddress: address, payload: authedRequest(header) });
      assert.equal(from, address);
      assert.match(seen, /^HTTP\/1\.1 401 Unauthorized\r\n/);
      assert.doesNotMatch(seen, /ping/);
    }
    // Raw bytes that are not an authenticated HTTP request are refused too.
    const raw = await exchange({ host: address, port, localAddress: address, payload: 'ping\r\n\r\n' });
    assert.match(raw.seen, /^HTTP\/1\.1 401 Unauthorized\r\n/);
    assert.equal(target.state.connections, 0, 'an unauthenticated client must never reach the model server');
    // The same peer with the key is forwarded.
    const ok = await exchange({ host: address, port, localAddress: address, payload: authedRequest(`x-api-key: ${KEY}`), until: 'ping' });
    assert.match(ok.seen, /ping$/);
    assert.equal(target.state.connections, 1);
  } finally {
    child.kill('SIGKILL');
    target.server.close();
  }
});

test('serve gives loopback clients no exemption from the key', async () => {
  const target = await echoServer();
  const { child, port } = await serveForwarder(['--bind', '127.0.0.1', '--target-port', String(target.port)]);
  try {
    const { seen } = await exchange({ host: '127.0.0.1', port, payload: authedRequest('X-Nothing: here') });
    assert.match(seen, /^HTTP\/1\.1 401 Unauthorized\r\n/);
    assert.equal(target.state.connections, 0);
  } finally {
    child.kill('SIGKILL');
    target.server.close();
  }
});

test('serve refuses to start without the model server key (fail closed)', async () => {
  const env = { ...process.env };
  delete env.HIVE_LOCAL_MODEL_KEY;
  const refused = spawn(process.execPath, [FORWARDER, '--serve', '--bind', '127.0.0.1', '--target-port', '1'],
    { stdio: ['ignore', 'pipe', 'pipe'], env });
  const [code, out] = await new Promise((resolve) => {
    let text = '';
    refused.stderr.on('data', (c) => { text += c; });
    refused.stdout.on('data', (c) => { text += c; });
    refused.once('exit', (c) => resolve([c, text]));
  });
  assert.equal(code, 2);
  assert.match(out, /refuses to start without the model server key in HIVE_LOCAL_MODEL_KEY/);
  assert.doesNotMatch(out, /port=/);
});

test('serve exits on SIGTERM and refuses to bind anything but a private address', async () => {
  const target = await echoServer();
  const { child, port } = await serveForwarder(['--bind', '127.0.0.1', '--target-port', String(target.port)]);
  const exited = new Promise((resolve) => child.once('exit', (code) => resolve(code)));
  child.kill('SIGTERM');
  assert.equal(await exited, 0);
  assert.notEqual(port, target.port);

  // The design allows the container network's gateway address only: a public
  // or wildcard bind is refused up front, not started and failed later.
  const refused = spawn(process.execPath, [FORWARDER, '--serve', '--bind', '0.0.0.0', '--target-port', String(target.port)],
    { stdio: ['ignore', 'pipe', 'pipe'], env: { ...process.env, HIVE_LOCAL_MODEL_KEY: KEY } });
  const [code, err] = await new Promise((resolve) => {
    let out = '';
    refused.stderr.on('data', (c) => { out += c; });
    refused.stdout.on('data', (c) => { out += c; });
    refused.once('exit', (c) => resolve([c, out]));
  });
  assert.equal(code, 2);
  assert.match(err, /never 0\.0\.0\.0/);
  target.server.close();
});

// captureStderr accumulates a spawned forwarder's stderr so a test can assert
// on its diagnostic lines.
function captureStderr(child) {
  const state = { text: '' };
  child.stderr.on('data', (c) => { state.text += c; });
  return state;
}

const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

test('serve logs auth rejections to stderr, throttled, and prints its counters on exit', async () => {
  const target = await echoServer();
  const { child, port } = await serveForwarder(['--bind', '127.0.0.1', '--target-port', String(target.port)]);
  const err = captureStderr(child);
  try {
    for (let i = 0; i < 2; i++) {
      const { seen } = await exchange({ host: '127.0.0.1', port, payload: authedRequest('X-Nothing: here') });
      assert.match(seen, /^HTTP\/1\.1 401 Unauthorized\r\n/);
    }
    // The first rejection logs at once with the reason and the peer's
    // address; the second, inside the log gap, is only counted.
    await delay(500);
    assert.equal((err.text.match(/^WARN: /gm) || []).length, 1);
    assert.match(err.text, /^WARN: missing_key from /m);
    assert.equal(target.state.connections, 0);
    // The exit summary names which side failed, so a support report can tell
    // a wrong-key client from a dead model server.
    const exited = new Promise((resolve) => child.once('exit', (code) => resolve(code)));
    child.kill('SIGTERM');
    assert.equal(await exited, 0);
    assert.match(err.text, /stats: connections=2 rejections=2 upstream_failures=0 client_errors=0/);
  } finally {
    child.kill('SIGKILL');
    target.server.close();
  }
});

test('serve logs an upstream dial failure with the target before tearing down', async () => {
  // A port that nothing listens on: bind an ephemeral one, then close it.
  const gone = await echoServer();
  const deadPort = gone.port;
  await new Promise((resolve) => gone.server.close(resolve));
  const { child, port } = await serveForwarder(['--bind', '127.0.0.1', '--target-port', String(deadPort)]);
  const err = captureStderr(child);
  try {
    const client = net.connect({ host: '127.0.0.1', port });
    await new Promise((resolve) => client.once('connect', resolve));
    client.end(authedRequest(`x-api-key: ${KEY}`));
    await delay(500);
    assert.match(err.text, new RegExp(`^ERROR: upstream_connect_failed 127\\.0\\.0\\.1:${deadPort} \\(`));
    client.destroy();
    const exited = new Promise((resolve) => child.once('exit', (code) => resolve(code)));
    child.kill('SIGTERM');
    assert.equal(await exited, 0);
    assert.match(err.text, /stats: connections=1 rejections=0 upstream_failures=1 client_errors=0/);
  } finally {
    child.kill('SIGKILL');
  }
});
