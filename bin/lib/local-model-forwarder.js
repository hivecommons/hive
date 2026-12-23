'use strict';

// Linux loopback gateway forwarder for a relay's local model server
// (hivecommons/hive#25178, design: docs/rfc-24999-local-model-and-budget.md).
// On a Linux host the container's host alias lands on the container network's
// gateway address, so a model server bound only to loopback is not reachable
// through the alias. The launcher asks `--plan` whether a forwarder is needed;
// when it is, `--serve` runs a small TCP copier that listens on the gateway
// address on a random port and copies every byte to the loopback endpoint. It
// binds the gateway address only — never 0.0.0.0 and never a public interface
// — and exits with the launcher (SIGTERM from its cleanup trap, or the
// parent-death watch when the launcher is killed without one).
//
// Exposure note (review of #25178, #25634): the gateway address is reachable
// from every container on the runtime's default bridge and, under the Linux
// weak host model (default arp_ignore=0), the host answers ARP for it on the
// LAN, so LAN peers can also reach the forwarder's port for the launch's
// lifetime. The forwarder therefore authenticates every connection ITSELF and
// never relies on the model server having a key of its own: the first HTTP
// request on a connection must carry the relay's model server key (from
// HIVE_LOCAL_MODEL_KEY, never argv) as `Authorization: Bearer <key>` or
// `x-api-key: <key>` — the headers the claude, codex and opencode clients
// send — or the forwarder answers 401 and closes the connection without ever
// dialing the model server. Loopback peers get no exemption. `--serve` with no
// key refuses to start (fail closed), the launchers refuse to plan a forwarder
// for a relay without --model-server-key-env, and an https target is refused
// because the forwarder cannot read a request's headers through TLS.
//
// A connection is authorized once, by its first request: later keep-alive
// requests on it can only come from the same client, which already proved
// the key, and an unauthenticated peer must open its own connection.
//
//   node local-model-forwarder.js --plan <url> <runtime>
//     Prints `forward=no` plus a reason, or `forward=yes` plus `bind=`,
//     `target_host=` and `target_port=` lines for the launcher to feed
//     `--serve`. Exits 2 when the model server is not reachable on loopback
//     at all, so the launch fails before the container starts.
//
//   HIVE_LOCAL_MODEL_KEY=<key> node local-model-forwarder.js --serve \
//     --bind <ip> --target-port <port> [--port <port>] [--target-host <host>]
//     Prints `port=<n>` once listening, then forwards authenticated
//     connections until it is stopped. Exits 2 without a key. Serving-path
//     failures are not silent (#26047): every auth rejection, head timeout or
//     oversize, upstream dial failure and client socket error logs one
//     leveled stderr line per reason per minute (carrying how many were
//     suppressed in between), and a `stats:` counter summary prints on exit
//     once anything was served.

const crypto = require('crypto');
const net = require('net');
const os = require('os');
const { execFile } = require('child_process');
const { isLoopbackHost, isPrivateAddress, parseEndpoint } = require('./local-model-endpoint');

const PROBE_TIMEOUT_MS = 1000;
const PARENT_POLL_MS = 1000;
const EXIT_REFUSED = 2;
// A listen failure after the bind passed validation is a runtime error, not a
// refused configuration: keep it a distinct code from EXIT_REFUSED so the
// launcher's "did not start" report names which one happened.
const EXIT_LISTEN_FAILED = 1;
// Podman's netavark default network is `podman`; older releases called it
// `bridge`. Both are tried so the gateway lookup survives either name.
const PODMAN_DEFAULT_NETWORKS = ['podman', 'bridge'];
// The environment variable the forwarder reads its key from (never argv, so
// the key stays out of `ps` and the runtime's container config).
const KEY_ENV = 'HIVE_LOCAL_MODEL_KEY';
// Bounds on an unauthenticated connection: the request head it must send
// before anything is forwarded, and how long it may take to send it.
const MAX_REQUEST_HEAD_BYTES = 64 * 1024;
const AUTH_TIMEOUT_MS = 10000;
// Serving-path diagnostics (#26047): the serving loop used to be silent on
// every failure after `port=<n>`, so a LAN probe, a wrong-key client and a
// dead model server were indistinguishable after the fact. One leveled line
// per distinct reason per LOG_GAP_MS escapes to stderr, the count suppressed
// between two lines rides the next one (the crux/relaystats log-gap pattern),
// and the counters print on exit.
const LOG_GAP_MS = 60000;
const MAX_LOG_DETAIL = 200;

function stripBrackets(host) {
  return String(host).replace(/^\[|\]$/g, '');
}

// tcpReachable resolves true when a TCP connection to host:port succeeds
// within timeoutMs. A refused, timed-out or errored connection resolves
// false; it never rejects.
function tcpReachable(host, port, timeoutMs = PROBE_TIMEOUT_MS) {
  return new Promise((resolve) => {
    const socket = net.connect({ host, port });
    const done = (ok) => { socket.destroy(); resolve(ok); };
    socket.setTimeout(timeoutMs, () => done(false));
    socket.once('connect', () => done(true));
    socket.once('error', () => done(false));
  });
}

// inspectGateway resolves the runtime's default-network gateway address, or
// null when the runtime does not answer or reports nothing usable.
function inspectGateway(runtime, network) {
  return new Promise((resolve) => {
    execFile(runtime, ['network', 'inspect', network, '--format', '{{(index .IPAM.Config 0).Gateway}}'], (err, stdout) => {
      const gateway = stripBrackets(String(stdout || '').trim());
      resolve(!err && gateway && net.isIP(gateway) !== 0 ? gateway : null);
    });
  });
}

async function defaultGatewayOf(runtime) {
  if (runtime === 'podman') {
    for (const network of PODMAN_DEFAULT_NETWORKS) {
      const gateway = await inspectGateway(runtime, network);
      if (gateway) return gateway;
    }
    return null;
  }
  return inspectGateway('docker', 'bridge');
}

function addressOnHost(address, interfaces) {
  const wanted = stripBrackets(address).toLowerCase();
  for (const entries of Object.values(interfaces || {})) {
    for (const entry of entries || []) {
      if (stripBrackets(entry.address).toLowerCase() === wanted) return true;
    }
  }
  return false;
}

// legalForwarderBind is the ONE rule (mirrored in Go as
// relayModelForwarderBindLegal in src/pkg/hivectl/relay_model_forwarder.go;
// change both together) for which bind addresses the forwarder
// may listen on: neither wildcard, and nothing outside the private ranges
// (loopback included, as local-model-endpoint's isPrivateAddress defines it).
// plan and serve both answer through it so they cannot disagree: a bridge
// gateway outside RFC1918/ULA (a daemon-configured CGNAT range, a link-local
// netavark gateway) with a loopback-only server used to plan `forward=yes`
// that serve then refused, hard-failing a launch after it had committed.
function legalForwarderBind(bind) {
  const addr = stripBrackets(bind);
  return addr !== '0.0.0.0' && addr !== '::' && isPrivateAddress(addr);
}

// plan decides whether the launcher must start a forwarder for rawUrl on this
// host. Every host-dependent input (platform, interfaces, TCP probe, gateway
// lookup) is injectable for tests. It throws when the model server is not
// reachable on loopback at all — the launch should fail with that message,
// not start a container that cannot reach its model server. A URL whose host
// is not loopback is none of plan's business beyond saying so: the endpoint
// rewriter (local-model-endpoint.js) still validates it, DNS resolution
// included, so plan must not refuse a hostname it did not try to resolve.
async function plan(rawUrl, runtime, opts = {}) {
  const platform = opts.platform || os.platform();
  const interfaces = opts.interfaces || os.networkInterfaces();
  const probe = opts.probe || tcpReachable;
  const gatewayOf = opts.gatewayOf || defaultGatewayOf;
  let url;
  try { url = new URL(rawUrl); } catch (_) { throw new Error(`model server url ${JSON.stringify(rawUrl)} is not a URL`); }
  if (!isLoopbackHost(url.hostname)) return { forward: false, reason: 'the model server host is not loopback' };
  parseEndpoint(rawUrl); // a loopback literal needs no resolution; scheme and credentials are still checked
  if (platform !== 'linux') {
    // Docker Desktop, podman machine and Lima translate the alias to the
    // host's loopback themselves; only a plain Linux host needs the forwarder.
    return { forward: false, reason: `the host alias reaches loopback on ${platform}` };
  }
  const port = Number(url.port) || (url.protocol === 'https:' ? 443 : 80);
  const gateway = await gatewayOf(runtime);
  if (!gateway) return { forward: false, reason: `no ${runtime} default-network gateway could be read` };
  if (!addressOnHost(gateway, interfaces)) {
    // The gateway is not an address of this host: the runtime translates the
    // alias itself (Docker Desktop, rootless runtimes, podman machine) or
    // lives elsewhere (a remote docker host). Keep the alias endpoint as it
    // is; there is nothing on this host to bind a forwarder to.
    return { forward: false, reason: 'the gateway address is not on this host' };
  }
  if (await probe(gateway, port)) {
    // The server already listens on the gateway address (bound to 0.0.0.0 or
    // to the bridge itself), so the container reaches it through the alias.
    return { forward: false, reason: 'the gateway already reaches the model server' };
  }
  if (url.protocol === 'https:') {
    // The forwarder authenticates each connection by reading its first
    // request's headers, which TLS hides; it never forwards a connection it
    // could not authenticate, so an https server that needs it is refused.
    throw new Error(
      'an https model server on loopback cannot be reached through the authenticating gateway forwarder; '
      + 'serve it over http on loopback, or bind it to an address the container can reach');
  }
  if (!legalForwarderBind(gateway)) {
    // The server needs a forwarder (it answered nowhere on the gateway) and
    // this bridge is outside the ranges the forwarder may bind — the same
    // rule serve enforces, checked here so the launch fails with this
    // message instead of a forwarder that serve refuses to start.
    throw new Error(
      `the container network's gateway ${gateway} is not an address the forwarder may bind; `
      + 'reconfigure the runtime\'s bridge to a private range, or bind the model server to an address the container can reach');
  }
  // The server is loopback-only (or down). Find the loopback address that
  // actually answers, in the URL's own order first, so the forwarder targets
  // the interface the server really bound — a `localhost` URL on a host that
  // resolves it to ::1 must forward to ::1, not to 127.0.0.1.
  const loopbackTargets = [...new Set([stripBrackets(url.hostname), '127.0.0.1', '::1'])];
  let targetHost = '';
  for (const host of loopbackTargets) {
    if (await probe(host, port)) { targetHost = host; break; }
  }
  if (!targetHost) {
    throw new Error(
      `the model server is not reachable on loopback port ${port} (tried ${loopbackTargets.join(', ')}); `
      + 'start it, or bind it to an address the container can reach');
  }
  return { forward: true, bind: gateway, targetHost, targetPort: port };
}

// keyMatches compares a presented credential to the key in constant time.
function keyMatches(presented, key) {
  const a = Buffer.from(String(presented));
  const b = Buffer.from(String(key));
  return a.length === b.length && crypto.timingSafeEqual(a, b);
}

// requestHeadAuthorized reports whether an HTTP request head (everything up to
// the blank line) carries key as `Authorization: Bearer <key>` or
// `x-api-key: <key>`. An empty key authorizes nothing.
function requestHeadAuthorized(head, key) {
  if (!key) return false;
  const lines = String(head).split('\r\n');
  if (!/^[A-Z]+ \S+ HTTP\/1\.[01]$/.test(lines[0] || '')) return false;
  for (const line of lines.slice(1)) {
    const colon = line.indexOf(':');
    if (colon <= 0) continue;
    const name = line.slice(0, colon).trim().toLowerCase();
    const value = line.slice(colon + 1).trim();
    if (name === 'x-api-key' && keyMatches(value, key)) return true;
    if (name === 'authorization') {
      const bearer = /^Bearer\s+(\S+)$/i.exec(value);
      if (bearer && keyMatches(bearer[1], key)) return true;
    }
  }
  return false;
}

// makeServeLog builds the serving loop's diagnostics: leveled stderr lines
// throttled per distinct reason — one escapes per gapMs, so a probing client
// cannot flood the log while a sustained fault keeps logging — plus the
// counters the exit summary prints. `now`, `gapMs` and `write` are injectable
// for tests.
function makeServeLog({ now = Date.now, gapMs = LOG_GAP_MS, write = (line) => console.error(line) } = {}) {
  const buckets = new Map(); // reason -> { suppressed, lastMs }
  const counts = { connections: 0, rejections: 0, upstream_failures: 0, client_errors: 0 };
  const record = (level, counter, reason, detail = '') => {
    if (Object.prototype.hasOwnProperty.call(counts, counter)) counts[counter] += 1;
    const t = now();
    const bucket = buckets.get(reason) || { suppressed: 0, lastMs: -Infinity };
    if (t - bucket.lastMs < gapMs) {
      bucket.suppressed += 1;
      buckets.set(reason, bucket);
      return;
    }
    const suppressed = bucket.suppressed;
    buckets.set(reason, { suppressed: 0, lastMs: t });
    let line = `${level}: ${reason}${detail ? ` ${String(detail).slice(0, MAX_LOG_DETAIL)}` : ''}`;
    if (suppressed > 0) line += ` [${suppressed} suppressed]`;
    write(line);
  };
  const summary = () => `stats: connections=${counts.connections} rejections=${counts.rejections}`
    + ` upstream_failures=${counts.upstream_failures} client_errors=${counts.client_errors}`;
  return { record, counts, summary };
}

// authRejectReason names why a first request head failed the key check, for
// the rejection's log line: bytes that are not an HTTP request head at all,
// no credential header presented, or a presented credential that did not
// match the key.
function authRejectReason(head) {
  const lines = String(head).split('\r\n');
  if (!/^[A-Z]+ \S+ HTTP\/1\.[01]$/.test(lines[0] || '')) return 'bad_head';
  for (const line of lines.slice(1)) {
    const colon = line.indexOf(':');
    if (colon <= 0) continue;
    const name = line.slice(0, colon).trim().toLowerCase();
    if (name === 'authorization' || name === 'x-api-key') return 'bad_key';
  }
  return 'missing_key';
}

// handleConnection gates one client connection: it buffers the client's first
// request head (bounded in size and time), answers 401 and closes unless that
// head carries the key, and only then dials targetHost:targetPort, replays
// the buffered bytes and copies both directions. An unauthenticated client
// never reaches the model server, whatever address it connects from. Every
// refusal and failure on the path is counted and logged through serveLog
// (#26047): rejections at WARN with the peer's address and a bounded reason,
// upstream failures at ERROR with the target, so "model server unreachable"
// and "client unauthorized" are distinguishable after the fact.
function handleConnection(socket, {
  key, targetHost, targetPort, connect = net.connect, authTimeoutMs = AUTH_TIMEOUT_MS, serveLog = makeServeLog(),
}) {
  let buffered = Buffer.alloc(0);
  let decided = false;
  let rejected = false;
  const peer = socket.remoteAddress || 'unknown';
  const reject = (status, reason) => {
    decided = true;
    rejected = true;
    socket.removeListener('data', onData);
    serveLog.record('WARN', 'rejections', reason, `from ${peer}`);
    socket.end(`HTTP/1.1 ${status}\r\nContent-Type: text/plain\r\nContent-Length: 0\r\nConnection: close\r\n\r\n`);
    setTimeout(() => socket.destroy(), 1000).unref();
  };
  const timer = setTimeout(() => { if (!decided) reject('408 Request Timeout', 'head_timeout'); }, authTimeoutMs);
  timer.unref();
  socket.on('error', (e) => {
    clearTimeout(timer);
    // A client that resets after its 401 is the rejection already logged, not
    // a second fault; only errors on a live path are counted as their own.
    if (!rejected) serveLog.record('WARN', 'client_errors', 'client_error', `from ${peer} (${e.code || e.message})`);
    socket.destroy();
  });
  function onData(chunk) {
    buffered = Buffer.concat([buffered, chunk]);
    const end = buffered.indexOf('\r\n\r\n');
    if (end < 0) {
      if (buffered.length > MAX_REQUEST_HEAD_BYTES) { clearTimeout(timer); reject('431 Request Header Fields Too Large', 'head_too_large'); }
      return;
    }
    clearTimeout(timer);
    const head = buffered.subarray(0, end).toString('latin1');
    if (!requestHeadAuthorized(head, key)) {
      reject('401 Unauthorized', authRejectReason(head));
      return;
    }
    decided = true;
    socket.removeListener('data', onData);
    socket.pause();
    const upstream = connect(targetPort, targetHost);
    let upstreamConnected = false;
    const teardown = () => { socket.destroy(); upstream.destroy(); };
    upstream.once('connect', () => { upstreamConnected = true; });
    upstream.on('error', (e) => {
      serveLog.record('ERROR', 'upstream_failures', upstreamConnected ? 'upstream_error' : 'upstream_connect_failed',
        `${targetHost}:${targetPort} (${e.code || e.message})`);
      teardown();
    });
    socket.on('close', () => upstream.destroy());
    upstream.write(buffered);
    buffered = null;
    socket.pipe(upstream);
    upstream.pipe(socket);
    socket.resume();
  }
  socket.on('data', onData);
}

// serve listens on bind:port (port 0 lets the kernel pick a free port) and
// forwards every AUTHENTICATED connection (handleConnection) to
// targetHost:targetPort. It refuses to start without a key: the forwarder
// never exposes a loopback-only server unauthenticated. It prints `port=<n>`
// once listening and keeps running until it is stopped: SIGTERM or SIGINT
// (the launcher's cleanup trap), or its parent's death (a launcher killed
// without a cleanup trap must not leak the forwarder). Every failure on a
// served connection is counted and logged (makeServeLog) rather than
// swallowed, and the counters print to stderr on exit once anything was
// served, so a dead model server and a wrong-key client are distinguishable
// from the logs alone (#26047).
function serve({ bind, port = 0, targetHost, targetPort, key = process.env[KEY_ENV] || '', serveLog = makeServeLog() }) {
  if (!legalForwarderBind(bind)) {
    console.error(`ERROR: the forwarder binds the container network's gateway address only, never ${bind}`);
    process.exitCode = EXIT_REFUSED;
    return;
  }
  if (!key) {
    console.error(`ERROR: the forwarder refuses to start without the model server key in ${KEY_ENV}: `
      + 'it would expose the loopback-only model server unauthenticated on the container gateway');
    process.exitCode = EXIT_REFUSED;
    return;
  }
  const server = net.createServer();
  server.on('connection', (socket) => {
    serveLog.counts.connections += 1;
    handleConnection(socket, { key, targetHost, targetPort, serveLog });
  });
  server.on('error', (e) => {
    console.error(`ERROR: the forwarder could not listen on ${bind}: ${e.message}`);
    process.exit(EXIT_LISTEN_FAILED);
  });
  server.listen(port, bind, () => {
    process.stdout.write(`port=${server.address().port}\n`);
  });
  // One bounded counter summary on the way out, so a support report from a
  // local-model contributor says which side failed (#26047); skipped when
  // nothing was ever served. The write's callback exits, with an unref'd
  // fallback so a pipe that never acknowledges cannot hold the process.
  const exit = () => {
    if (serveLog.counts.connections > 0) {
      process.stderr.write(`${serveLog.summary()}\n`, () => process.exit(0));
      setTimeout(() => process.exit(0), 1000).unref();
      return;
    }
    process.exit(0);
  };
  process.on('SIGTERM', exit);
  process.on('SIGINT', exit);
  // Parent-death watch: poll the launcher's PID once a second and exit when
  // it is gone. (A since-reused PID would keep the forwarder alive; the
  // cleanup trap and the container's own exit bound that risk.)
  setInterval(() => {
    try { process.kill(process.ppid, 0); } catch (_) { exit(); }
  }, PARENT_POLL_MS).unref();
}

function usage() {
  console.error('usage: local-model-forwarder.js --plan <url> <runtime>');
  console.error('       HIVE_LOCAL_MODEL_KEY=<key> local-model-forwarder.js --serve --bind <ip> --target-port <port> [--port <port>] [--target-host <host>]');
}

function parseServeArgs(argv) {
  const opts = { bind: '', port: 0, targetHost: '127.0.0.1', targetPort: 0 };
  for (let i = 0; i < argv.length; i += 2) {
    const flag = argv[i];
    const value = argv[i + 1];
    if (value === undefined) return null;
    if (flag === '--bind') opts.bind = stripBrackets(value);
    else if (flag === '--port') opts.port = Number(value);
    else if (flag === '--target-host') opts.targetHost = stripBrackets(value);
    else if (flag === '--target-port') opts.targetPort = Number(value);
    else return null;
  }
  if (!opts.bind || !opts.targetPort || !Number.isInteger(opts.port) || opts.port < 0) return null;
  return opts;
}

async function main(argv) {
  if (argv[0] === '--plan') {
    const [rawUrl, runtime] = argv.slice(1);
    if (!rawUrl || !runtime) { usage(); return EXIT_REFUSED; }
    try {
      const result = await plan(rawUrl, runtime);
      if (result.forward) {
        process.stdout.write(
          `forward=yes\nbind=${result.bind}\ntarget_host=${result.targetHost}\ntarget_port=${result.targetPort}\n`);
      } else {
        process.stdout.write(`forward=no\nreason=${result.reason}\n`);
      }
      return 0;
    } catch (e) {
      console.error(`ERROR: ${e.message}`);
      return EXIT_REFUSED;
    }
  }
  if (argv[0] === '--serve') {
    const opts = parseServeArgs(argv.slice(1));
    if (!opts) { usage(); return EXIT_REFUSED; }
    serve(opts);
    return null; // serve keeps the process alive; the exit code comes from its own exits.
  }
  usage();
  return EXIT_REFUSED;
}

module.exports = {
  addressOnHost, authRejectReason, defaultGatewayOf, handleConnection, legalForwarderBind, makeServeLog, plan, requestHeadAuthorized, serve, stripBrackets, tcpReachable,
};

if (require.main === module) main(process.argv.slice(2)).then(code => { if (code !== null) process.exitCode = code; });
