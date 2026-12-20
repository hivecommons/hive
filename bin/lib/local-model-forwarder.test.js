'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { spawn } = require('child_process');
const net = require('net');
const path = require('path');

const { addressOnHost, plan, stripBrackets, tcpReachable } = require('./local-model-forwarder');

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

test('a default https port is forwarded when the URL names none', async () => {
  const result = await plan('https://localhost/', 'docker', planDeps({ reachable: { '127.0.0.1:443': true } }));
  assert.deepEqual(result, { forward: true, bind: '172.17.0.1', targetHost: '127.0.0.1', targetPort: 443 });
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

// serveForwarder spawns `--serve` and resolves once it printed its port.
function serveForwarder(args) {
  const child = spawn(process.execPath, [FORWARDER, '--serve', ...args], { stdio: ['ignore', 'pipe', 'pipe'] });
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
// bytes it received, so a forwarding round trip is observable.
function echoServer() {
  const server = net.createServer((socket) => socket.pipe(socket));
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => resolve({ server, port: server.address().port }));
  });
}

test('serve forwards bytes between the container-facing port and the loopback target', async () => {
  const target = await echoServer();
  const { child, port } = await serveForwarder(['--bind', '127.0.0.1', '--target-port', String(target.port)]);
  try {
    const reply = await new Promise((resolve, reject) => {
      const socket = net.connect(port, '127.0.0.1');
      socket.once('connect', () => socket.write('ping'));
      socket.once('error', reject);
      let seen = '';
      socket.on('data', (chunk) => { seen += chunk; if (seen === 'ping') { socket.destroy(); resolve(seen); } });
      setTimeout(() => reject(new Error(`no echo through the forwarder (saw ${JSON.stringify(seen)})`)), 5000);
    });
    assert.equal(reply, 'ping');
  } finally {
    child.kill('SIGKILL');
    target.server.close();
  }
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
    { stdio: ['ignore', 'pipe', 'pipe'] });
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
