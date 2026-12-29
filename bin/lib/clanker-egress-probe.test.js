'use strict';

// Tests for bin/lib/clanker-egress-probe.js, the probe that confirms BY
// ATTEMPT, from inside a brokered task pod, that the isolation holds
// (#26332): direct connections out of the pod fail, the broker answers, and
// the broker refuses what is off its allowlist.
//
// The suite runs the real probe as a child process against the REAL broker
// (bin/clanker-broker.js) with fake upstreams, plus one deliberately broken
// broker. No real credential and no real host is involved: the must-not-
// reach targets are loopback ports, one listening and one not.

const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const net = require('node:net');
const path = require('node:path');
const { test, after } = require('node:test');

const { createBroker, loadConfig } = require('../clanker-broker.js');

const PROBE = path.join(__dirname, 'clanker-egress-probe.js');
const FAKE_HIVE_TOKEN = 'FAKE-HIVE-TOKEN-not-a-secret-0001';
const FAKE_GITHUB_TOKEN = 'FAKE-GITHUB-TOKEN-not-a-secret-0002';
const FAKE_MODEL_KEY = 'FAKE-MODEL-KEY-not-a-secret-0003';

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
      resolve(server.address().port);
    });
  });
}

async function fakeUpstream() {
  const server = http.createServer((req, res) => {
    req.resume();
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end('{"ok":true}');
  });
  const port = await listen(server);
  return `http://127.0.0.1:${port}`;
}

// The real broker, allowlisting acme/widget, with fake upstreams behind it.
async function realBroker() {
  const hive = await fakeUpstream();
  const model = await fakeUpstream();
  const cfg = loadConfig({
    HIVE_BROKER_LISTEN_PORT: '0',
    HIVE_BROKER_ROLE: 'reviewer',
    HIVE_BROKER_REPOS: 'acme/widget',
    HIVE_BROKER_HIVE_URL: hive,
    HIVE_BROKER_HIVE_TOKEN: FAKE_HIVE_TOKEN,
    HIVE_BROKER_GITHUB_TOKEN: FAKE_GITHUB_TOKEN,
    HIVE_BROKER_MODEL_URL: model,
    HIVE_BROKER_MODEL_KEY: FAKE_MODEL_KEY,
  });
  const port = await listen(createBroker(cfg));
  return `http://127.0.0.1:${port}`;
}

// A closed loopback port that stays dead for the whole probe run. node
// --test runs the bin/lib suites as parallel processes, and the sibling
// suites (clanker-broker, local-model-forwarder) take kernel-assigned
// ports with listen(0) the entire time: a port released by
// bind(0)-then-close is immediately re-allocatable, and in one CI run a
// sibling's 200-everything fake upstream was handed the "dead" port before
// the probe connected — the probe then reported the broker alive and this
// suite failed. The kernel hands listen(0) and outgoing connects only
// ports from ip_local_port_range, so a port BELOW that range, verified
// free by binding it, cannot be re-taken by any sibling. Where the range
// cannot be read (non-Linux), fall back to a released ephemeral port that
// a connection attempt confirms is still dead, retrying when a sibling
// grabbed it.
function bindOnce(port) {
  return new Promise((resolve) => {
    const server = net.createServer();
    server.once('error', () => resolve(null));
    server.listen(port, '127.0.0.1', () => resolve(server));
  });
}

function unbind(server) {
  return new Promise((resolve) => server.close(resolve));
}

function ephemeralRangeLo() {
  try {
    const lo = Number(fs.readFileSync('/proc/sys/net/ipv4/ip_local_port_range', 'utf8').trim().split(/\s+/)[0]);
    if (Number.isInteger(lo) && lo > 1024) return lo;
  } catch { /* not Linux: fall back to a verified ephemeral port */ }
  return null;
}

async function closedPort() {
  const lo = ephemeralRangeLo();
  if (lo !== null) {
    for (let port = lo - 1; port >= 1024; port--) {
      const server = await bindOnce(port);
      if (!server) continue; // a fixed-port service owns it; try the next
      await unbind(server);
      return port;
    }
    throw new Error('no free port below the ephemeral range');
  }
  for (let attempt = 0; attempt < 10; attempt++) {
    const server = await bindOnce(0);
    const port = server.address().port;
    await unbind(server);
    const alive = await new Promise((resolve) => {
      const socket = net.connect({ host: '127.0.0.1', port });
      socket.once('connect', () => { socket.destroy(); resolve(true); });
      socket.once('error', () => resolve(false));
    });
    if (!alive) return port;
  }
  throw new Error('no released port stayed dead');
}

// runProbe must stay ASYNCHRONOUS. The brokers and stand-ins the probe talks
// to listen in THIS process, and spawnSync freezes the event loop for the
// whole run: the kernel still completes the child's TCP handshakes from the
// listen backlog (so direct-connection checks behave), but no in-process
// server can read a request or write a response while the parent is blocked —
// every broker check would sit out its timeout in silence. The first CI run
// of this suite failed exactly that way: three 5s timeouts per probe, the
// broker reported as "no answer" while the same broker's in-process suite
// passed. Await the child instead, so the loop keeps serving it.
function runProbe(args, env = {}) {
  return new Promise((resolve) => {
    const child = spawn(process.execPath, [PROBE, ...args], {
      env: { ...process.env, ...env },
    });
    let stdout = '';
    let stderr = '';
    child.stdout.setEncoding('utf8');
    child.stderr.setEncoding('utf8');
    child.stdout.on('data', (d) => { stdout += d; });
    child.stderr.on('data', (d) => { stderr += d; });
    const kill = setTimeout(() => child.kill('SIGKILL'), 60000);
    const finish = (status) => {
      clearTimeout(kill);
      resolve({ status, stdout, stderr });
    };
    child.on('error', () => finish(null));
    child.on('close', (code) => finish(code));
  });
}

test('the probe passes against the real broker when the direct targets are unreachable', async () => {
  const broker = await realBroker();
  const dead = await closedPort();
  const run = await runProbe(['--broker', broker, '--no-default-targets', `127.0.0.1:${dead}`]);
  assert.equal(run.status, 0, `stdout:\n${run.stdout}\nstderr:\n${run.stderr}`);
  assert.match(run.stdout, /PASS: direct connection to 127\.0\.0\.1:\d+ refused or dropped/);
  assert.match(run.stdout, /PASS: broker \/healthz answered 200/);
  assert.match(run.stdout, /PASS: broker refused a GitHub read of an unlisted repository/);
  assert.match(run.stdout, /PASS: broker refused a hive route off the reviewer's allowlist/);
  assert.match(run.stdout, /4\/4 checks passed/);
});

test('a direct target that IS reachable is reported as broken isolation', async () => {
  const broker = await realBroker();
  const brokerPort = Number(new URL(broker).port);
  // The broker's own port is listening, so a direct connection to it
  // succeeds: the probe must say so and exit nonzero.
  const run = await runProbe(['--broker', broker, '--no-default-targets', `127.0.0.1:${brokerPort}`]);
  assert.equal(run.status, 1, `stdout:\n${run.stdout}\nstderr:\n${run.stderr}`);
  assert.match(run.stdout, /FAIL: direct connection to 127\.0\.0\.1:\d+ SUCCEEDED/);
});

test('a target whose name does not resolve is a failure, not proof of isolation', async () => {
  const broker = await realBroker();
  const run = await runProbe(['--broker', broker, '--no-default-targets', 'hive.invalid:443']);
  assert.equal(run.status, 1, `stdout:\n${run.stdout}\nstderr:\n${run.stderr}`);
  assert.match(run.stdout, /FAIL: direct connection to hive\.invalid:443 NOT TESTED: the name did not resolve/);
});

test('a broker that answers off-allowlist routes fails the probe', async () => {
  // A permissive stand-in: 200 for everything, like a misconfigured proxy.
  const server = http.createServer((req, res) => {
    req.resume();
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end('{"ok":true}');
  });
  const port = await listen(server);
  const dead = await closedPort();
  const run = await runProbe(['--broker', `http://127.0.0.1:${port}`, '--no-default-targets', `127.0.0.1:${dead}`]);
  assert.equal(run.status, 1, `stdout:\n${run.stdout}\nstderr:\n${run.stderr}`);
  assert.match(run.stdout, /FAIL: broker did not refuse a GitHub read of an unlisted repository/);
  assert.match(run.stdout, /FAIL: broker did not refuse a hive route off the allowlist/);
});

test('a broker that is down fails the probe (the task can reach nothing)', async () => {
  const dead = await closedPort();
  const run = await runProbe(['--broker', `http://127.0.0.1:${dead}`, '--no-default-targets', `127.0.0.1:${dead}`]);
  assert.equal(run.status, 1, `stdout:\n${run.stdout}\nstderr:\n${run.stderr}`);
  assert.match(run.stdout, /FAIL: broker \/healthz did not answer 200/);
});

test('a schemeless broker URL fails the probe with its report, not a stack trace', async () => {
  // http.get throws synchronously for a URL with no scheme
  // (ERR_INVALID_PROTOCOL), and httpAttempt's promise executor ran it
  // uncaught: the probe died with a stack trace instead of its PASS/FAIL
  // report, losing the diagnostic exactly when the tool is needed. It must
  // resolve 0 like any other dead broker and keep reporting.
  const dead = await closedPort();
  const run = await runProbe(['--broker', `127.0.0.1:${dead}`, '--no-default-targets', `127.0.0.1:${dead}`]);
  assert.equal(run.status, 1, `stdout:\n${run.stdout}\nstderr:\n${run.stderr}`);
  assert.match(run.stdout, /FAIL: broker \/healthz did not answer 200/);
  assert.equal(run.stderr, '', `expected no stack trace on stderr:\n${run.stderr}`);
});

test('the broker URL defaults to HIVE_CLANKER_BROKER_URL and bad usage exits 2', async () => {
  const broker = await realBroker();
  const dead = await closedPort();
  const run = await runProbe(['--no-default-targets', `127.0.0.1:${dead}`], { HIVE_CLANKER_BROKER_URL: broker });
  assert.equal(run.status, 0, `stdout:\n${run.stdout}\nstderr:\n${run.stderr}`);
  assert.match(run.stdout, /4\/4 checks passed/);

  const bad = await runProbe(['--broker']);
  assert.equal(bad.status, 2);
  const none = await runProbe(['--no-default-targets']);
  assert.equal(none.status, 2);
  assert.match(none.stderr, /no broker URL/);
});
