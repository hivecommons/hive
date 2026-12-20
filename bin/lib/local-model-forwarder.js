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
// Exposure note (review of #25178): the gateway address is reachable from
// every container on the runtime's default bridge and, under the Linux weak
// host model (default arp_ignore=0), the host answers ARP for it on the LAN,
// so LAN peers can also reach the forwarder's port for the launch's lifetime.
// That is the same exposure the old "bind the server to a private address"
// advice carried, narrowed by the random port and the launch-owned lifetime;
// the model server's own key still authenticates every client end to end.
//
//   node local-model-forwarder.js --plan <url> <runtime>
//     Prints `forward=no` plus a reason, or `forward=yes` plus `bind=`,
//     `target_host=` and `target_port=` lines for the launcher to feed
//     `--serve`. Exits 2 when the model server is not reachable on loopback
//     at all, so the launch fails before the container starts.
//
//   node local-model-forwarder.js --serve --bind <ip> --target-port <port> \
//     [--port <port>] [--target-host <host>]
//     Prints `port=<n>` once listening, then forwards until it is stopped.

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

// legalForwarderBind is the ONE rule for which bind addresses the forwarder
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

// serve listens on bind:port (port 0 lets the kernel pick a free port) and
// copies every byte of every connection to targetHost:targetPort. It prints
// `port=<n>` once listening and keeps running until it is stopped: SIGTERM or
// SIGINT (the launcher's cleanup trap), or its parent's death (a launcher
// killed without a cleanup trap must not leak the forwarder).
function serve({ bind, port = 0, targetHost, targetPort }) {
  if (!legalForwarderBind(bind)) {
    console.error(`ERROR: the forwarder binds the container network's gateway address only, never ${bind}`);
    process.exitCode = EXIT_REFUSED;
    return;
  }
  const server = net.createServer();
  server.on('connection', (socket) => {
    const upstream = net.connect(targetPort, targetHost);
    socket.pipe(upstream);
    upstream.pipe(socket);
    const teardown = () => { socket.destroy(); upstream.destroy(); };
    socket.on('error', teardown);
    upstream.on('error', teardown);
  });
  server.on('error', (e) => {
    console.error(`ERROR: the forwarder could not listen on ${bind}: ${e.message}`);
    process.exit(EXIT_LISTEN_FAILED);
  });
  server.listen(port, bind, () => {
    process.stdout.write(`port=${server.address().port}\n`);
  });
  const exit = () => process.exit(0);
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
  console.error('       local-model-forwarder.js --serve --bind <ip> --target-port <port> [--port <port>] [--target-host <host>]');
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

module.exports = { addressOnHost, defaultGatewayOf, legalForwarderBind, plan, serve, stripBrackets, tcpReachable };

if (require.main === module) main(process.argv.slice(2)).then(code => { if (code !== null) process.exitCode = code; });
