'use strict';

// Local model server endpoint for a relay container (hivecommons/hive#25051
// H19, design: docs/rfc-24999-local-model-and-budget.md). The launcher calls
// this on the host: it checks the URL a contributor saved with `hivectl hives
// relay edit --model-server` again (a public host is refused) and rewrites a
// loopback host to the container runtime's host alias, so the container
// reaches the host without host networking.
//
//   node local-model-endpoint.js <url> <host-alias> [port]
//
// The optional third argument replaces the URL's port with the Linux gateway
// forwarder's random port (bin/lib/local-model-forwarder.js, #25178): the
// launcher passes it only when it started a forwarder for a loopback model
// server.

const net = require('net');
const dns = require('dns');

const HOST_ALIAS_DOCKER = 'host.docker.internal';
const HOST_ALIAS_PODMAN = 'host.containers.internal';
const EXIT_REFUSED = 2;

// Backends the launcher can point at an OpenAI-compatible or Anthropic-compatible
// base URL, and the variable each reads.
const BASE_URL_VARIABLE = {
  claude: 'ANTHROPIC_BASE_URL',
  codex: 'OPENAI_BASE_URL',
  opencode: 'OPENAI_BASE_URL',
};

function hostAliasFor(runtime) {
  return runtime === 'podman' ? HOST_ALIAS_PODMAN : HOST_ALIAS_DOCKER;
}

function isLoopbackHost(host) {
  const h = host.replace(/^\[|\]$/g, '').toLowerCase();
  if (h === 'localhost') return true;
  if (net.isIPv4(h)) return h.startsWith('127.');
  return net.isIPv6(h) && (h === '::1' || /^::ffff:127\./.test(h));
}

function isPrivateAddress(addr) {
  const a = addr.replace(/^\[|\]$/g, '').toLowerCase();
  if (isLoopbackHost(a)) return true;
  if (net.isIPv4(a)) {
    const [o1, o2] = a.split('.').map(Number);
    return o1 === 10 || (o1 === 172 && o2 >= 16 && o2 <= 31) || (o1 === 192 && o2 === 168);
  }
  return net.isIPv6(a) && /^f[cd]/.test(a);
}

// parseEndpoint returns the URL, or throws when it is not http(s) or names a
// host that is not loopback or private. A hostname is resolved when `addresses`
// is given.
function parseEndpoint(raw, addresses = []) {
  let url;
  try { url = new URL(raw); } catch (_) { throw new Error(`model server url ${JSON.stringify(raw)} is not a URL`); }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') throw new Error('model server url must use http or https');
  if (url.username || url.password) throw new Error('model server url must not carry credentials');
  const host = url.hostname;
  const literal = net.isIP(host.replace(/^\[|\]$/g, '')) !== 0;
  if (!isLoopbackHost(host) && literal && !isPrivateAddress(host)) {
    throw new Error(`model server must be on this machine or a private network: ${host} is a public address`);
  }
  if (!literal && host.toLowerCase() !== 'localhost') {
    if (!addresses.length) throw new Error(`model server host ${host} did not resolve`);
    const pub = addresses.find(a => !isPrivateAddress(a));
    if (pub) throw new Error(`model server must be on this machine or a private network: ${host} resolves to ${pub}`);
  }
  return url;
}

function containerEndpoint(raw, alias, addresses = [], port = 0) {
  const url = parseEndpoint(raw, addresses);
  if (isLoopbackHost(url.hostname)) {
    url.hostname = alias;
    // The port override is the gateway forwarder's random port, and it
    // belongs to the alias rewrite: it names where the forwarder listens for
    // the container, which exists only for a loopback server rewritten to
    // the alias. A URL that already names a reachable host keeps its own
    // port even when a port argument is passed.
    if (port) url.port = String(port);
  }
  return url.toString();
}

async function main(argv) {
  const [raw, alias, portArg] = argv;
  if (!raw || !alias || (portArg !== undefined && (!/^[0-9]+$/.test(portArg) || Number(portArg) === 0))) {
    console.error('usage: local-model-endpoint.js <url> <host-alias> [port]');
    return EXIT_REFUSED;
  }
  try {
    let addresses = [];
    const host = (() => { try { return new URL(raw).hostname; } catch (_) { return ''; } })();
    if (host && !net.isIP(host.replace(/^\[|\]$/g, '')) && host.toLowerCase() !== 'localhost') {
      addresses = (await dns.promises.lookup(host, { all: true }).catch(() => [])).map(a => a.address);
    }
    process.stdout.write(`${containerEndpoint(raw, alias, addresses, portArg ? Number(portArg) : 0)}\n`);
    return 0;
  } catch (e) {
    console.error(`ERROR: ${e.message}`);
    return EXIT_REFUSED;
  }
}

module.exports = { BASE_URL_VARIABLE, HOST_ALIAS_DOCKER, HOST_ALIAS_PODMAN, hostAliasFor, isLoopbackHost, isPrivateAddress, parseEndpoint, containerEndpoint };

if (require.main === module) main(process.argv.slice(2)).then(code => { process.exitCode = code; });
