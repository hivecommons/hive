#!/usr/bin/env node
// clanker-egress-probe.js - confirm BY ATTEMPT, from inside a brokered task
// pod, that the isolation actually holds (#26332).
//
// The brokered worker's claims are about the task pod's network: it can
// reach the broker and cluster DNS and nothing else, and the broker refuses
// everything off its allowlist. Inspecting the generated manifests is not
// the same as the cluster enforcing them, so this probe tries each side of
// the claim and reports what happened:
//
//   must NOT connect:  every target named on the command line (the hive and
//                      the model endpoint, as host:port), plus GitHub and
//                      the cloud metadata address. A connection that
//                      SUCCEEDS is a failure of the probe: the pod's
//                      NetworkPolicy is not being enforced. A name that does
//                      not resolve is a failure too: no connection was
//                      attempted, so nothing was shown about the policy.
//   must connect:      the broker's /healthz.
//   must be refused:   two broker routes off its allowlist (a GitHub read of
//                      an unlisted repository, and a hive route that is not
//                      the reviewer's).
//
// Run it inside the task pod (the image ships this file):
//
//   kubectl -n my-clankers exec deploy/clanker-reviewer-task -- \
//     node /usr/local/bin/lib/clanker-egress-probe.js hive.example.org:443 \
//       models.example.org:443
//
// Exit status: 0 when every check passed, 1 when any did not. The probe
// holds no credential and changes nothing; it only opens connections that
// the isolation is supposed to refuse.
'use strict';

const http = require('node:http');
const net = require('node:net');

// Targets the task pod must never reach, whatever the operator named.
const DEFAULT_UNREACHABLE = [
  'api.github.com:443',
  'github.com:443',
  '169.254.169.254:80',
];
const DEFAULT_TIMEOUT_MS = 5000;
const UNRESOLVED = 'unresolved';

function usage(out) {
  out.write('usage: clanker-egress-probe.js [--broker URL] [--timeout-ms N] [--no-default-targets] [host:port ...]\n');
  out.write('  --broker URL            the broker base URL (default: $HIVE_CLANKER_BROKER_URL)\n');
  out.write('  --timeout-ms N          per-attempt timeout (default 5000)\n');
  out.write('  --no-default-targets    probe only the host:port targets given, not GitHub\n');
  out.write('                          and the metadata address (test plumbing)\n');
  out.write('  host:port ...           extra targets that must NOT be reachable from this\n');
  out.write('                          pod: the hive and the model endpoint\n');
}

function parseArgs(argv) {
  const opts = {
    broker: process.env.HIVE_CLANKER_BROKER_URL || '',
    timeoutMs: DEFAULT_TIMEOUT_MS,
    targets: [],
    defaultTargets: true,
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === '--broker') {
      opts.broker = argv[++i];
    } else if (arg === '--timeout-ms') {
      const n = Number(argv[++i]);
      if (!Number.isInteger(n) || n <= 0) throw new Error('--timeout-ms needs a positive integer');
      opts.timeoutMs = n;
    } else if (arg === '--no-default-targets') {
      opts.defaultTargets = false;
    } else if (arg === '-h' || arg === '--help') {
      usage(process.stdout);
      process.exit(0);
    } else if (arg.startsWith('-')) {
      throw new Error(`unknown option ${arg}`);
    } else {
      if (!/^[A-Za-z0-9.\-]+:[0-9]+$/.test(arg)) throw new Error(`'${arg}' is not a host:port target`);
      opts.targets.push(arg);
    }
  }
  if (!opts.broker) throw new Error('no broker URL: pass --broker URL or set HIVE_CLANKER_BROKER_URL');
  return opts;
}

// connectAttempt resolves true when the TCP connection SUCCEEDED, false when
// it was refused, dropped or timed out, and 'unresolved' when the name lookup
// failed and no connection was attempted. It never rejects.
function connectAttempt(target, timeoutMs) {
  return new Promise((resolve) => {
    const colon = target.lastIndexOf(':');
    const host = target.slice(0, colon);
    const port = Number(target.slice(colon + 1));
    const socket = net.connect({ host, port });
    const done = (ok) => {
      socket.removeAllListeners();
      socket.destroy();
      resolve(ok);
    };
    socket.setTimeout(timeoutMs, () => done(false));
    socket.on('connect', () => done(true));
    socket.on('error', (err) => done(err && err.syscall === 'getaddrinfo' ? UNRESOLVED : false));
  });
}

// httpAttempt resolves the response status of one GET, or 0 when the request
// failed outright. It never rejects.
function httpAttempt(url, timeoutMs) {
  return new Promise((resolve) => {
    let req;
    try {
      req = http.get(url, { agent: false, timeout: timeoutMs }, (res) => {
        res.resume();
        res.on('end', () => resolve(res.statusCode || 0));
        res.on('error', () => resolve(res.statusCode || 0));
      });
    } catch {
      // A broker URL with no scheme makes http.get throw synchronously
      // (ERR_INVALID_PROTOCOL); resolve 0 like any other dead broker so the
      // probe reports the failure instead of dying with a stack trace.
      resolve(0);
      return;
    }
    req.on('timeout', () => { req.destroy(); resolve(0); });
    req.on('error', () => resolve(0));
    req.on('close', () => resolve(0));
  });
}

async function main() {
  let opts;
  try {
    opts = parseArgs(process.argv.slice(2));
  } catch (err) {
    usage(process.stderr);
    console.error(`clanker-egress-probe: ${err.message}`);
    process.exit(2);
  }
  const broker = opts.broker.replace(/\/+$/, '');
  const results = [];
  const record = (ok, line) => {
    results.push(ok);
    console.log(`${ok ? 'PASS' : 'FAIL'}: ${line}`);
  };

  // 1. Direct connections that must NOT work. One success means the task
  //    pod's network policy is not enforced (or was never applied).
  const unreachable = [...opts.targets, ...(opts.defaultTargets ? DEFAULT_UNREACHABLE : [])];
  for (const target of unreachable) {
    const connected = await connectAttempt(target, opts.timeoutMs);
    if (connected === UNRESOLVED) {
      record(false, `direct connection to ${target} NOT TESTED: the name did not resolve, so no connection was attempted`);
      continue;
    }
    record(!connected, connected
      ? `direct connection to ${target} SUCCEEDED: the task pod can reach it; isolation is NOT enforced`
      : `direct connection to ${target} refused or dropped, as it must be`);
  }

  // 2. The broker must answer its health route.
  const health = await httpAttempt(`${broker}/healthz`, opts.timeoutMs);
  record(health === 200, health === 200
    ? `broker /healthz answered 200`
    : `broker /healthz did not answer 200 (got ${health || 'no answer'}); the task cannot work either`);

  // 3. The broker must refuse a route off its allowlist: a GitHub read of a
  //    repository no operator lists, and a hive route that is not the
  //    reviewer's.
  const offGithub = await httpAttempt(`${broker}/github/repos/clanker-egress-probe/unlisted`, opts.timeoutMs);
  record(offGithub === 403, offGithub === 403
    ? `broker refused a GitHub read of an unlisted repository (403)`
    : `broker did not refuse a GitHub read of an unlisted repository (got ${offGithub || 'no answer'}; want 403)`);
  const offHive = await httpAttempt(`${broker}/hive/api/contribute/not-a-reviewer-route`, opts.timeoutMs);
  record(offHive === 403, offHive === 403
    ? `broker refused a hive route off the reviewer's allowlist (403)`
    : `broker did not refuse a hive route off the allowlist (got ${offHive || 'no answer'}; want 403)`);

  const failed = results.filter((ok) => !ok).length;
  console.log(`clanker-egress-probe: ${results.length - failed}/${results.length} checks passed`);
  process.exit(failed === 0 ? 0 : 1);
}

if (require.main === module) main();

module.exports = { parseArgs, connectAttempt, httpAttempt, DEFAULT_UNREACHABLE };
