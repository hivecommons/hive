#!/usr/bin/env node
// clanker-broker.js - the credential broker for an isolated ClankeR worker.
//
// A ClankeR worker runs a coding-agent CLI, and that CLI executes commands the
// model wrote. Today the same process tree holds the worker's hive token, its
// GitHub token and its model API key, so model output can read all three.
//
// The broker is the other half of an opt-in split: it runs OUTSIDE the
// boundary that executes model-written code (its own pod), holds the three
// credentials, and is the only thing the task can talk to. The task holds no
// credential at all. It sends plain HTTP to the broker; the broker decides
// whether the request is on its allowlist, strips whatever credential headers
// arrived, adds the real credential, and forwards to ONE fixed upstream per
// route family:
//
//   /hive/<path>    -> HIVE_BROKER_HIVE_URL     (the role's contribute routes)
//   /github/<path>  -> https://api.github.com   (GET/HEAD under /repos/<allowed repo>/;
//                          with the scanner role also POST /repos/<allowed repo>/pulls)
//   /git/<o>/<r>... -> https://github.com       (fetch only: git-upload-pack;
//                          with the scanner role also push: git-receive-pack,
//                          restricted to refs/heads/<HIVE_BROKER_PUSH_PREFIX>/)
//   /model/<path>   -> HIVE_BROKER_MODEL_URL    (inference routes only)
//
// It is a reverse proxy, not a forward proxy: there is no CONNECT, no
// absolute-URI request and no caller-chosen upstream host, so it needs no TLS
// interception and the task trusts no extra certificate authority.
//
// What it refuses, always:
//   - any route, method or repository that is not on the allowlist;
//   - GraphQL, and every GitHub write except the scanner's pull-request
//     create; git push except to the scanner's own prefixed branches;
//   - websocket upgrades and CONNECT;
//   - forwarding without a credential (a missing credential is a 503, never
//     an unauthenticated pass-through);
//   - following redirects (the credential never travels to a second host);
//   - a response that contains one of its own credentials (the connection is
//     cut before those bytes reach the task).
//
// It has no endpoint that returns, describes or rotates a credential.
//
// Configuration (environment; each credential is read from <NAME>_FILE when
// set, otherwise from <NAME>; a file is re-read per request so a rotated
// Secret volume is picked up without a restart):
//
//   HIVE_BROKER_ROLE            worker role whose hive routes are allowed:
//                               "reviewer" (read-only GitHub) or "scanner"
//                               (may also push and open pull requests under
//                               its own branch prefix).
//   HIVE_BROKER_LISTEN_HOST     listen address (default 0.0.0.0)
//   HIVE_BROKER_LISTEN_PORT     listen port (default 8377)
//   HIVE_BROKER_REPOS           comma-separated owner/name (or owner/*) list.
//                               Required for the GitHub and git routes; also
//                               applied to hive calls that name a repository.
//   HIVE_BROKER_PUSH_PREFIX     scanner only: the branch prefix (for example
//                               "clanker") whose refs/heads/<prefix>/... the
//                               worker may push to and open a pull request
//                               from. Refused with any other role.
//   HIVE_BROKER_HIVE_URL        hive base URL
//   HIVE_BROKER_HIVE_TOKEN[_FILE]    the worker's hive bearer token
//   HIVE_BROKER_GITHUB_TOKEN[_FILE]  GitHub token (write access to the listed
//                               repositories' prefixed branches is needed for
//                               the scanner role; read access is enough
//                               otherwise)
//   HIVE_BROKER_GITHUB_API_URL  default https://api.github.com
//   HIVE_BROKER_GITHUB_GIT_URL  default https://github.com
//   HIVE_BROKER_MODEL_URL       model endpoint base (what precedes /v1/...)
//   HIVE_BROKER_MODEL_KEY[_FILE]     model API key
//   HIVE_BROKER_MODEL_AUTH      how the key is sent: bearer (default),
//                               x-api-key, or both
//
// Design and threat model: src/docs/clanker-isolation.md.
'use strict';

const http = require('node:http');
const https = require('node:https');
const fs = require('node:fs');

const DEFAULT_LISTEN_HOST = '0.0.0.0';
const DEFAULT_LISTEN_PORT = 8377;
const DEFAULT_GITHUB_API_URL = 'https://api.github.com';
const DEFAULT_GITHUB_GIT_URL = 'https://github.com';
const DEFAULT_ROLE = 'reviewer';
const DEFAULT_MODEL_AUTH = 'bearer';
const MODEL_AUTH_MODES = ['bearer', 'x-api-key', 'both'];
// A hive request body is parsed (role and repository checks), so it is
// buffered and capped. A review verdict carries the whole review comment.
const MAX_INSPECTED_BODY_BYTES = 4 * 1024 * 1024;
// A git push body is buffered whole so its ref-update commands can be read
// and the exact bytes that were checked are the bytes that are forwarded.
// A scanner's fix push is source text, orders of magnitude below this; a
// larger push is refused (413) rather than trusted unseen.
const MAX_PUSH_BODY_BYTES = 32 * 1024 * 1024;
// Model turns stream for minutes; a silent upstream is cut after this long.
const UPSTREAM_IDLE_TIMEOUT_MS = 15 * 60 * 1000;
// The user name GitHub expects in front of a token on git-over-https.
const GIT_BASIC_USER = 'x-access-token';
const MAX_PORT = 65535;
const GIT_UPLOAD_PACK = 'git-upload-pack';
const GIT_RECEIVE_PACK = 'git-receive-pack';
// The body fields the hive routes are checked on.
const INSPECTED_BODY_FIELDS = ['role', 'repo', 'items'];
// The hive matches JSON field names the way Go's strings.EqualFold does.
// That folds two non-ASCII letters to ASCII ones: U+017F (long s) to "s"
// and U+212A (Kelvin sign) to "k". toLowerCase() leaves U+017F alone, so
// both are folded by hand before lower-casing.
function foldFieldName(key) {
  return key.replace(/ſ/g, 's').replace(/K/g, 'k').toLowerCase();
}

const STATUS_BAD_REQUEST = 400;
const STATUS_FORBIDDEN = 403;
const STATUS_METHOD_NOT_ALLOWED = 405;
const STATUS_TOO_LARGE = 413;
const STATUS_BAD_GATEWAY = 502;
const STATUS_UNAVAILABLE = 503;

// The hive routes a worker of each role needs, and nothing else. `role`
// says where the request names its role (it must be the broker's own), and
// `repo` where it names a repository (it must be on HIVE_BROKER_REPOS when
// that list is set).
const HIVE_ROUTES = {
  reviewer: [
    { method: 'GET', path: '/api/contribute/role-trust', role: 'query' },
    { method: 'GET', path: '/api/contribute/role-work', role: 'query' },
    { method: 'GET', path: '/api/contribute/review-queue' },
    { method: 'GET', path: '/api/contribute/pr-read', repo: 'query' },
    { method: 'GET', path: '/api/contribute/review-verdict' },
    { method: 'POST', path: '/api/contribute/review-verdict', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/role-work/claim', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/role-work/renew', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/role-work/release', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/worker-presence', role: 'body', items: true },
  ],
  // bin/scanner-worker.sh: the gate, the lane and the claims it shares with
  // the reviewer (bin/lib/lane-claims.sh), and its presence heartbeat. Its
  // result lands on the forge, not through the hive, so there is no verdict
  // route. The read routes a reviewer has (review-queue, pr-read,
  // review-verdict) are deliberately absent: the scanner never needs them.
  scanner: [
    { method: 'GET', path: '/api/contribute/role-trust', role: 'query' },
    { method: 'GET', path: '/api/contribute/role-work', role: 'query' },
    { method: 'POST', path: '/api/contribute/role-work/claim', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/role-work/renew', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/role-work/release', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/worker-presence', role: 'body', items: true },
  ],
};

// The roles whose task may write to GitHub under its own branch prefix. The
// reviewer never pushes, so a push prefix configured for it is a mistake the
// broker refuses to guess about.
const PUSH_ROLES = ['scanner'];

// Inference only: no key management, no file upload, no admin surface.
const MODEL_ROUTES = [
  { method: 'POST', path: '/v1/messages' },
  { method: 'POST', path: '/v1/messages/count_tokens' },
  { method: 'POST', path: '/v1/chat/completions' },
  { method: 'POST', path: '/v1/responses' },
  { method: 'GET', path: '/v1/models' },
];

// Never forwarded upstream: the caller's own credentials (the task has none,
// and whatever it sends is not trusted), and per-hop headers.
const DROPPED_REQUEST_HEADERS = new Set([
  'authorization', 'proxy-authorization', 'x-api-key', 'api-key', 'cookie',
  'host', 'connection', 'keep-alive', 'proxy-connection', 'te', 'trailer',
  'transfer-encoding', 'upgrade', 'forwarded', 'x-forwarded-for',
  'x-forwarded-host', 'x-forwarded-proto', 'accept-encoding', 'content-length',
  // An upstream that honours a method override would turn an allowed GET
  // into a write the allowlist never saw.
  'x-http-method-override', 'x-http-method', 'x-method-override',
]);
// Headers the hive reads as identity when a trusted proxy sends them. The
// task is not that proxy.
const DROPPED_REQUEST_HEADER_PREFIX = 'x-hive-';
const DROPPED_RESPONSE_HEADERS = new Set([
  'set-cookie', 'connection', 'keep-alive', 'transfer-encoding', 'trailer',
  'upgrade', 'proxy-authenticate', 'www-authenticate',
]);

const SEGMENT_RE = /^[A-Za-z0-9_.-]+$/;
// Escapes that would let a path mean something other than what was matched:
// an encoded dot, slash, backslash, or a control character.
const UNSAFE_ESCAPE_RE = /%(?:2e|2f|5c|[01][0-9a-f]|7f)/i;

function readCredential(env, name) {
  const file = env[`${name}_FILE`];
  if (file) {
    try {
      return fs.readFileSync(file, 'utf8').replace(/[\r\n]+$/, '').trim();
    } catch {
      return '';
    }
  }
  return String(env[name] || '').trim();
}

function parseBase(name, value) {
  let u;
  try {
    u = new URL(value);
  } catch {
    throw new Error(`${name} is not a URL`);
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') {
    throw new Error(`${name} must be http or https`);
  }
  if (u.username || u.password) {
    throw new Error(`${name} must not carry credentials in the URL`);
  }
  if (u.search || u.hash) {
    throw new Error(`${name} must not carry a query or fragment`);
  }
  // The path prefix is kept apart from the URL: assigning an empty pathname
  // back to a URL restores "/", which would double the slash on every join.
  return { origin: u.origin, prefix: u.pathname.replace(/\/+$/, '') };
}

function parseRepos(value) {
  const out = [];
  for (const raw of String(value || '').split(',')) {
    const entry = raw.trim().toLowerCase();
    if (!entry) continue;
    const parts = entry.split('/');
    const validName = parts.length === 2 && SEGMENT_RE.test(parts[0]) &&
      (parts[1] === '*' || SEGMENT_RE.test(parts[1]));
    if (!validName || parts[0] === '.' || parts[0] === '..' || parts[1] === '.' || parts[1] === '..') {
      throw new Error(`HIVE_BROKER_REPOS entry "${raw.trim()}" is not owner/name or owner/*`);
    }
    out.push(entry);
  }
  return out;
}

// validRefTail SEGMENTS - true when every path segment is a plain ref-name
// component: non-empty, the refname alphabet, and never "." or ".." (git
// refuses those as components, and the broker must not rely on a parser
// further down the line to notice a traversal).
function validRefTail(segments) {
  return segments.length > 0 && segments.every((seg) =>
    SEGMENT_RE.test(seg) && seg !== '.' && seg !== '..');
}

// parsePushPrefix reads HIVE_BROKER_PUSH_PREFIX: one to three segments, the
// shape above. Returns null when unset, throws when set but not that shape.
function parsePushPrefix(value) {
  const raw = String(value || '').trim();
  if (!raw) return null;
  const segments = raw.split('/');
  if (segments.length > 3 || !validRefTail(segments)) {
    throw new Error(`HIVE_BROKER_PUSH_PREFIX "${raw}" is not one to three branch-name segments (for example "clanker" or "clanker/worker")`);
  }
  return segments.join('/');
}

// pushRefAllowed REF PREFIX - a receive-pack ref-update command may touch
// refs/heads/<prefix>/... and nothing else: not the default branch, not a
// tag, not another worker's or a contributor's branch.
function pushRefAllowed(ref, prefix) {
  const head = `refs/heads/${prefix}/`;
  if (!ref.startsWith(head)) return false;
  return validRefTail(ref.slice(head.length).split('/'));
}

// branchNameAllowed HEAD PREFIX - the same rule for the `head` field of a
// pull-request create: the branch the pull request is opened from must be
// one of the worker's own prefixed branches.
function branchNameAllowed(head, prefix) {
  const rest = String(head || '').split(`${prefix}/`);
  if (rest.length !== 2 || rest[0] !== '') return false;
  return validRefTail(rest[1].split('/'));
}

// parsePushCommands reads the ref-update command list at the head of a
// git-receive-pack request body and returns the refs it updates, or null
// when the body is not a well-formed command list (which refuses the push:
// anything the broker cannot read, it does not forward). The format is
// pkt-lines: a four-hex-digit length, then that many bytes of
// "<old-sha> <new-sha> <ref>"; the first command carries the negotiated
// capabilities after a NUL; a zero-length pkt ("0000") ends the list, and
// the packfile follows. The forwarded body is the same buffer that was
// parsed here, so what was checked is exactly what is sent.
function parsePushCommands(body) {
  const refs = [];
  let off = 0;
  let first = true;
  for (;;) {
    if (off + 4 > body.length) return null;
    const hex = body.toString('latin1', off, off + 4);
    if (!/^[0-9a-fA-F]{4}$/.test(hex)) return null;
    const len = parseInt(hex, 16);
    if (len === 0) return refs; // flush-pkt: end of the command list
    if (len < 4 || off + len > body.length) return null;
    let line = body.toString('utf8', off + 4, off + len);
    off += len;
    if (first) {
      const nul = line.indexOf('\0');
      if (nul !== -1) line = line.slice(0, nul);
      first = false;
    }
    // A command line is newline-terminated inside its pkt-line; anything
    // else trailing the ref is not a command list this broker can read.
    const m = /^([0-9a-f]{40,64}) ([0-9a-f]{40,64}) (refs\/\S+)\n?$/.exec(line);
    if (!m) return null;
    refs.push(m[3]);
  }
}

// loadConfig reads and validates the configuration. It throws on anything
// it does not understand: a broker that guessed would be a broker that
// allowed.
function loadConfig(env) {
  const role = String(env.HIVE_BROKER_ROLE || DEFAULT_ROLE).trim();
  if (!Object.prototype.hasOwnProperty.call(HIVE_ROUTES, role)) {
    throw new Error(`HIVE_BROKER_ROLE "${role}" is not supported (supported: ${Object.keys(HIVE_ROUTES).join(', ')})`);
  }
  const port = Number(env.HIVE_BROKER_LISTEN_PORT || DEFAULT_LISTEN_PORT);
  if (!Number.isInteger(port) || port < 0 || port > MAX_PORT) {
    throw new Error('HIVE_BROKER_LISTEN_PORT is not a port number');
  }
  const modelAuth = String(env.HIVE_BROKER_MODEL_AUTH || DEFAULT_MODEL_AUTH).trim().toLowerCase();
  if (!MODEL_AUTH_MODES.includes(modelAuth)) {
    throw new Error(`HIVE_BROKER_MODEL_AUTH must be one of ${MODEL_AUTH_MODES.join(', ')}`);
  }
  const pushPrefix = parsePushPrefix(env.HIVE_BROKER_PUSH_PREFIX);
  if (pushPrefix && !PUSH_ROLES.includes(role)) {
    throw new Error(`HIVE_BROKER_PUSH_PREFIX is only valid with the roles ${PUSH_ROLES.join(', ')}; role ${role} never writes to GitHub`);
  }
  return {
    env,
    role,
    host: env.HIVE_BROKER_LISTEN_HOST || DEFAULT_LISTEN_HOST,
    port,
    modelAuth,
    pushPrefix,
    repos: parseRepos(env.HIVE_BROKER_REPOS),
    hiveBase: env.HIVE_BROKER_HIVE_URL ? parseBase('HIVE_BROKER_HIVE_URL', env.HIVE_BROKER_HIVE_URL) : null,
    modelBase: env.HIVE_BROKER_MODEL_URL ? parseBase('HIVE_BROKER_MODEL_URL', env.HIVE_BROKER_MODEL_URL) : null,
    githubApiBase: parseBase('HIVE_BROKER_GITHUB_API_URL', env.HIVE_BROKER_GITHUB_API_URL || DEFAULT_GITHUB_API_URL),
    githubGitBase: parseBase('HIVE_BROKER_GITHUB_GIT_URL', env.HIVE_BROKER_GITHUB_GIT_URL || DEFAULT_GITHUB_GIT_URL),
  };
}

function repoAllowed(cfg, owner, name) {
  const o = String(owner).toLowerCase();
  const n = String(name).toLowerCase();
  return cfg.repos.includes(`${o}/${n}`) || cfg.repos.includes(`${o}/*`);
}

// repoStringAllowed checks an "owner/name" value taken from a query or body.
function repoStringAllowed(cfg, value) {
  if (typeof value !== 'string') return false;
  const parts = value.split('/');
  if (parts.length !== 2 || !SEGMENT_RE.test(parts[0]) || !SEGMENT_RE.test(parts[1])) return false;
  return repoAllowed(cfg, parts[0], parts[1]);
}

// splitTarget validates the request target and returns its path segments and
// raw query, or null when the target is not a plain, unambiguous origin-form
// path. Matching and forwarding both use the SAME raw path, so what was
// allowed is exactly what is sent.
function splitTarget(rawUrl) {
  if (typeof rawUrl !== 'string' || rawUrl[0] !== '/') return null;
  const q = rawUrl.indexOf('?');
  const path = q === -1 ? rawUrl : rawUrl.slice(0, q);
  const query = q === -1 ? '' : rawUrl.slice(q + 1);
  if (/[\x00-\x20\x7f\\#]/.test(rawUrl) || UNSAFE_ESCAPE_RE.test(path)) return null;
  const segments = path.split('/').slice(1);
  for (const seg of segments) {
    if (seg === '' || seg === '.' || seg === '..') return null;
  }
  return { path, segments, query };
}

function deny(res, status, reason) {
  if (res.headersSent) {
    res.destroy();
    return;
  }
  const body = JSON.stringify({ error: `clanker-broker: ${reason}` });
  // A refusal may be sent before the request body was read, so the
  // connection is not offered for reuse.
  res.writeHead(status, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body), connection: 'close' });
  res.end(body);
}

function readBody(req, limit) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    req.on('data', (chunk) => {
      size += chunk.length;
      if (size > limit) {
        reject(Object.assign(new Error('body too large'), { tooLarge: true }));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on('end', () => resolve(Buffer.concat(chunks)));
    req.on('error', reject);
  });
}

// leakGuard scans an upstream response for the broker's own credentials. It
// holds back the last (longest secret - 1) bytes between chunks, so a secret
// split across two chunks is seen whole before its first byte is released.
function leakGuard(secrets) {
  const needles = secrets.filter((s) => s.length > 0).map((s) => Buffer.from(s));
  const hold = needles.reduce((max, n) => Math.max(max, n.length), 1) - 1;
  let tail = Buffer.alloc(0);
  return {
    // push returns the bytes that are safe to release, or null on a leak.
    push(chunk) {
      const buf = Buffer.concat([tail, chunk]);
      for (const needle of needles) {
        if (buf.includes(needle)) return null;
      }
      const keep = Math.min(hold, buf.length);
      tail = buf.subarray(buf.length - keep);
      return buf.subarray(0, buf.length - keep);
    },
    flush() {
      const rest = tail;
      tail = Buffer.alloc(0);
      return rest;
    },
    textLeaks(text) {
      return needles.some((needle) => String(text).includes(needle.toString()));
    },
  };
}

// forward sends one allowlisted request upstream with the broker's credential
// and relays the answer. `plan` is { base, path, query, auth, secrets, body }.
function forward(cfg, req, res, plan, log) {
  // plan.path was validated segment by segment, so this join cannot leave
  // the configured origin or its path prefix.
  const target = new URL(`${plan.base.origin}${plan.base.prefix}${plan.path}${plan.query ? `?${plan.query}` : ''}`);

  const headers = {};
  for (const [name, value] of Object.entries(req.headers)) {
    const lower = name.toLowerCase();
    if (DROPPED_REQUEST_HEADERS.has(lower) || lower.startsWith(DROPPED_REQUEST_HEADER_PREFIX)) continue;
    headers[name] = value;
  }
  // Identity encoding keeps the leak guard able to read what comes back.
  headers['accept-encoding'] = 'identity';
  headers.host = target.host;
  Object.assign(headers, plan.auth);
  // Every upstream request gets its own connection and closes it. A reused
  // upstream socket would let one request's declared-but-unsent body swallow
  // the head of the next request, which is a way to smuggle a request line
  // past the allowlist. For the same reason a body length is only ever
  // declared for a body that is really sent.
  headers.connection = 'close';
  const bodyless = req.method === 'GET' || req.method === 'HEAD';
  if (plan.body) headers['content-length'] = plan.body.length;
  else if (!bodyless && /^[0-9]+$/.test(req.headers['content-length'] || '')) {
    headers['content-length'] = req.headers['content-length'];
  }

  const guard = leakGuard(plan.secrets);
  const client = target.protocol === 'https:' ? https : http;
  const upstream = client.request(target, { method: req.method, headers, agent: false }, (up) => {
    const out = {};
    for (const [name, value] of Object.entries(up.headers)) {
      if (DROPPED_RESPONSE_HEADERS.has(name.toLowerCase())) continue;
      if (name.toLowerCase() === 'content-length') continue;
      if (guard.textLeaks(Array.isArray(value) ? value.join(',') : value)) continue;
      out[name] = value;
    }
    try {
      res.writeHead(up.statusCode, out);
    } catch {
      up.destroy();
      res.destroy();
      return;
    }
    up.on('data', (chunk) => {
      const safe = guard.push(chunk);
      if (safe === null) {
        log(`leak-guard tripped family=${plan.family} path=${plan.path}; connection cut`);
        up.destroy();
        res.destroy();
        return;
      }
      // Backpressure: a caller that stops reading must stall the upstream,
      // not fill this process's memory.
      if (safe.length > 0 && !res.write(safe)) {
        up.pause();
        res.once('drain', () => up.resume());
      }
    });
    up.on('end', () => {
      if (res.destroyed) return;
      res.end(guard.flush());
    });
    up.on('error', () => res.destroy());
    log(`${req.method} family=${plan.family} path=${plan.path} status=${up.statusCode}`);
  });
  upstream.setTimeout(UPSTREAM_IDLE_TIMEOUT_MS, () => upstream.destroy(new Error('upstream idle timeout')));
  upstream.on('error', (err) => {
    log(`${req.method} family=${plan.family} path=${plan.path} upstream error: ${err.code || 'failed'}`);
    deny(res, STATUS_BAD_GATEWAY, 'the upstream could not be reached');
  });
  res.on('close', () => upstream.destroy());
  if (plan.body) {
    upstream.end(plan.body);
  } else if (bodyless) {
    req.resume();
    upstream.end();
  } else {
    req.pipe(upstream);
  }
}

async function planHive(cfg, req, target, rest) {
  if (!cfg.hiveBase) return { status: STATUS_UNAVAILABLE, reason: 'no hive upstream is configured' };
  const path = `/${rest.join('/')}`;
  const route = HIVE_ROUTES[cfg.role].find((r) => r.method === req.method && r.path === path);
  if (!route) return { status: STATUS_FORBIDDEN, reason: `the hive route is not allowed for role ${cfg.role}` };
  const token = readCredential(cfg.env, 'HIVE_BROKER_HIVE_TOKEN');
  if (!token) return { status: STATUS_UNAVAILABLE, reason: 'the hive credential is not available' };

  const query = new URLSearchParams(target.query);
  let body = null;
  let parsed = null;
  if (req.method === 'POST') {
    try {
      body = await readBody(req, MAX_INSPECTED_BODY_BYTES);
    } catch (err) {
      return err.tooLarge
        ? { status: STATUS_TOO_LARGE, reason: 'the request body is too large' }
        : { status: STATUS_BAD_REQUEST, reason: 'the request body could not be read' };
    }
    try {
      parsed = JSON.parse(body.toString('utf8'));
    } catch {
      parsed = null;
    }
    if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return { status: STATUS_BAD_REQUEST, reason: 'the request body must be a JSON object' };
    }
    // The hive decodes JSON with case-insensitive field names, so "Role" or
    // "REPO" beside the checked field could carry a second value past the
    // checks below. Such a key is refused, and the body is re-serialised so
    // the hive decodes exactly the object that was checked (no duplicate
    // keys, no bytes the parser skipped).
    for (const key of Object.keys(parsed)) {
      const folded = foldFieldName(key);
      if (INSPECTED_BODY_FIELDS.includes(folded) && !INSPECTED_BODY_FIELDS.includes(key)) {
        return { status: STATUS_BAD_REQUEST, reason: `the request body field "${folded}" must be spelled in lower case` };
      }
    }
    body = Buffer.from(JSON.stringify(parsed));
  }
  if (route.role) {
    const named = route.role === 'query' ? query.getAll('role') : [parsed.role];
    if (named.length !== 1 || named[0] !== cfg.role) {
      return { status: STATUS_FORBIDDEN, reason: `this broker only serves role ${cfg.role}` };
    }
  }
  if (route.repo && cfg.repos.length > 0) {
    const named = route.repo === 'query' ? query.getAll('repo') : [parsed.repo];
    if (named.length !== 1 || !repoStringAllowed(cfg, named[0])) {
      return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
    }
  }
  if (route.items && cfg.repos.length > 0 && parsed.items !== undefined) {
    // A presence row lists the items the worker holds; each names a repository.
    const items = parsed.items;
    const listed = Array.isArray(items) && items.every((item) => item !== null && typeof item === 'object' &&
      !Object.keys(item).some((key) => key.toLowerCase() === 'repo' && key !== 'repo') &&
      (item.repo === undefined || repoStringAllowed(cfg, item.repo)));
    if (!listed) {
      return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
    }
  }
  return {
    family: 'hive', base: cfg.hiveBase, path, query: target.query, body,
    auth: { authorization: `Bearer ${token}` }, secrets: [token],
  };
}

function githubSecrets(token) {
  return [token, Buffer.from(`${GIT_BASIC_USER}:${token}`).toString('base64')];
}

// planGithubPullCreate is the one GitHub write a role with a branch prefix
// (the scanner) is allowed: POST /repos/<owner>/<name>/pulls, opening a pull
// request from one of its own prefixed branches. Merges, label and issue
// edits, comments and GraphQL stay refused, for every role.
async function planGithubPullCreate(cfg, req, target, rest) {
  if (rest.length !== 4 || rest[0] !== 'repos' || rest[3] !== 'pulls' ||
    !SEGMENT_RE.test(rest[1]) || !SEGMENT_RE.test(rest[2])) {
    return { status: STATUS_FORBIDDEN, reason: 'the only GitHub write allowed here is POST /repos/<owner>/<name>/pulls' };
  }
  if (!repoAllowed(cfg, rest[1], rest[2])) {
    return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
  }
  const token = readCredential(cfg.env, 'HIVE_BROKER_GITHUB_TOKEN');
  if (!token) return { status: STATUS_UNAVAILABLE, reason: 'the GitHub credential is not available' };
  let body;
  try {
    body = await readBody(req, MAX_INSPECTED_BODY_BYTES);
  } catch (err) {
    return err.tooLarge
      ? { status: STATUS_TOO_LARGE, reason: 'the request body is too large' }
      : { status: STATUS_BAD_REQUEST, reason: 'the request body could not be read' };
  }
  let parsed = null;
  try {
    parsed = JSON.parse(body.toString('utf8'));
  } catch {
    parsed = null;
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return { status: STATUS_BAD_REQUEST, reason: 'the request body must be a JSON object' };
  }
  // The head field decides which branch the pull request is opened from, so
  // a differently-spelled key that a lenient decoder would fold onto it is
  // refused, and the body is re-serialised so GitHub decodes exactly the
  // object that was checked (no duplicate keys, no skipped bytes).
  for (const key of Object.keys(parsed)) {
    if (foldFieldName(key) === 'head' && key !== 'head') {
      return { status: STATUS_BAD_REQUEST, reason: 'the request body field "head" must be spelled in lower case' };
    }
  }
  if (!branchNameAllowed(parsed.head, cfg.pushPrefix)) {
    return { status: STATUS_FORBIDDEN, reason: `a pull request head must be a branch under ${cfg.pushPrefix}/, this worker's own prefix` };
  }
  return {
    family: 'github', base: cfg.githubApiBase, path: `/${rest.join('/')}`, query: target.query,
    body: Buffer.from(JSON.stringify(parsed)),
    auth: { authorization: `Bearer ${token}` }, secrets: githubSecrets(token),
  };
}

async function planGithubApi(cfg, req, target, rest) {
  if (req.method === 'POST' && cfg.pushPrefix) {
    return planGithubPullCreate(cfg, req, target, rest);
  }
  if (req.method !== 'GET' && req.method !== 'HEAD') {
    return { status: STATUS_FORBIDDEN, reason: 'GitHub is read-only through this broker' };
  }
  if (rest.length < 3 || rest[0] !== 'repos' || !SEGMENT_RE.test(rest[1]) || !SEGMENT_RE.test(rest[2])) {
    return { status: STATUS_FORBIDDEN, reason: 'only /repos/<owner>/<name>/... is allowed on GitHub' };
  }
  if (!repoAllowed(cfg, rest[1], rest[2])) {
    return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
  }
  const token = readCredential(cfg.env, 'HIVE_BROKER_GITHUB_TOKEN');
  if (!token) return { status: STATUS_UNAVAILABLE, reason: 'the GitHub credential is not available' };
  return {
    family: 'github', base: cfg.githubApiBase, path: `/${rest.join('/')}`, query: target.query,
    auth: { authorization: `Bearer ${token}` }, secrets: githubSecrets(token),
  };
}

async function planGit(cfg, req, target, rest) {
  // /git/<owner>/<name>[.git]/info/refs?service=git-upload-pack    (GET, fetch)
  // /git/<owner>/<name>[.git]/git-upload-pack                      (POST, fetch)
  // /git/<owner>/<name>[.git]/info/refs?service=git-receive-pack   (GET, push:
  //   only for a role with its own branch prefix)
  // /git/<owner>/<name>[.git]/git-receive-pack                     (POST, push:
  //   only for a role with its own branch prefix, and only when every
  //   ref-update command in the body names refs/heads/<prefix>/...)
  if (rest.length < 3 || !SEGMENT_RE.test(rest[0]) || !SEGMENT_RE.test(rest[1])) {
    return { status: STATUS_FORBIDDEN, reason: 'not a git fetch route' };
  }
  const name = rest[1].replace(/\.git$/i, '');
  const tail = rest.slice(2).join('/');
  const refs = req.method === 'GET' && tail === 'info/refs' && target.query === `service=${GIT_UPLOAD_PACK}`;
  const pack = req.method === 'POST' && tail === GIT_UPLOAD_PACK && target.query === '';
  const pushRefs = req.method === 'GET' && tail === 'info/refs' && target.query === `service=${GIT_RECEIVE_PACK}`;
  const pushPack = req.method === 'POST' && tail === GIT_RECEIVE_PACK && target.query === '';
  if ((pushRefs || pushPack) && !cfg.pushPrefix) {
    return { status: STATUS_FORBIDDEN, reason: 'only git fetch (git-upload-pack) is allowed; pushes are refused' };
  }
  if (!refs && !pack && !pushRefs && !pushPack) {
    return { status: STATUS_FORBIDDEN, reason: 'only git fetch (git-upload-pack) is allowed; pushes are refused' };
  }
  if (!name || !repoAllowed(cfg, rest[0], name)) {
    return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
  }
  const token = readCredential(cfg.env, 'HIVE_BROKER_GITHUB_TOKEN');
  if (!token) return { status: STATUS_UNAVAILABLE, reason: 'the GitHub credential is not available' };
  const secrets = githubSecrets(token);
  if (pushPack) {
    // The push body is buffered and its command list read, so the exact
    // bytes that were checked are the bytes that are forwarded.
    let body;
    try {
      body = await readBody(req, MAX_PUSH_BODY_BYTES);
    } catch (err) {
      return err.tooLarge
        ? { status: STATUS_TOO_LARGE, reason: 'the push is larger than this broker forwards' }
        : { status: STATUS_BAD_REQUEST, reason: 'the push body could not be read' };
    }
    const commands = parsePushCommands(body);
    if (commands === null || commands.length === 0 ||
      !commands.every((ref) => pushRefAllowed(ref, cfg.pushPrefix))) {
      return { status: STATUS_FORBIDDEN, reason: `git push is allowed only to refs/heads/${cfg.pushPrefix}/..., this worker's own branches; the default branch, tags and every other ref are refused` };
    }
    return {
      family: 'git', base: cfg.githubGitBase, path: `/${rest[0]}/${name}.git/${tail}`, query: target.query,
      body, auth: { authorization: `Basic ${secrets[1]}` }, secrets,
    };
  }
  return {
    family: 'git', base: cfg.githubGitBase, path: `/${rest[0]}/${name}.git/${tail}`, query: target.query,
    auth: { authorization: `Basic ${secrets[1]}` }, secrets,
  };
}

function planModel(cfg, req, target, rest) {
  if (!cfg.modelBase) return { status: STATUS_UNAVAILABLE, reason: 'no model upstream is configured' };
  const path = `/${rest.join('/')}`;
  if (!MODEL_ROUTES.some((r) => r.method === req.method && r.path === path)) {
    return { status: STATUS_FORBIDDEN, reason: 'only inference routes are allowed on the model endpoint' };
  }
  const key = readCredential(cfg.env, 'HIVE_BROKER_MODEL_KEY');
  if (!key) return { status: STATUS_UNAVAILABLE, reason: 'the model credential is not available' };
  const auth = {};
  if (cfg.modelAuth !== 'x-api-key') auth.authorization = `Bearer ${key}`;
  if (cfg.modelAuth !== 'bearer') auth['x-api-key'] = key;
  return { family: 'model', base: cfg.modelBase, path, query: target.query, auth, secrets: [key] };
}

// createBroker returns an http.Server that enforces the allowlist. `log`
// receives one line per decision; it is never handed a header or a body.
function createBroker(cfg, log = () => {}) {
  const server = http.createServer(async (req, res) => {
    try {
      const target = splitTarget(req.url);
      if (!target) {
        req.resume();
        deny(res, STATUS_BAD_REQUEST, 'the request target is not a plain path');
        return;
      }
      const [family, ...rest] = target.segments;
      if (family === 'healthz' && rest.length === 0 && req.method === 'GET') {
        req.resume();
        const body = JSON.stringify({ ok: true, role: cfg.role });
        res.writeHead(200, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) });
        res.end(body);
        return;
      }
      let plan;
      if (family === 'hive') plan = await planHive(cfg, req, target, rest);
      else if (family === 'github') plan = await planGithubApi(cfg, req, target, rest);
      else if (family === 'git') plan = await planGit(cfg, req, target, rest);
      else if (family === 'model') plan = planModel(cfg, req, target, rest);
      else plan = { status: STATUS_FORBIDDEN, reason: 'unknown route family' };

      if (plan.status) {
        req.resume();
        log(`${req.method} family=${family || '-'} path=${target.path} refused: ${plan.reason}`);
        deny(res, plan.status, plan.reason);
        return;
      }
      forward(cfg, req, res, plan, log);
    } catch {
      log(`${req.method} internal error; request refused`);
      deny(res, STATUS_BAD_GATEWAY, 'internal error');
    }
  });
  // No tunnels: a CONNECT or an upgrade would hand the caller a raw socket
  // to a host of its choosing, which is the one thing this process is not.
  const refuse = (req, socket) => {
    // Node hands the socket over with no error listener; a reset here must
    // not become an unhandled error that ends the process.
    socket.on('error', () => {});
    log(`${req.method} refused: tunnels and upgrades are not supported`);
    socket.end(`HTTP/1.1 ${STATUS_METHOD_NOT_ALLOWED} Method Not Allowed\r\nConnection: close\r\nContent-Length: 0\r\n\r\n`,
      () => socket.destroy());
  };
  server.on('clientError', (err, socket) => {
    socket.on('error', () => {});
    socket.destroy();
  });
  server.on('connect', refuse);
  server.on('upgrade', refuse);
  return server;
}

function main() {
  let cfg;
  try {
    cfg = loadConfig(process.env);
  } catch (err) {
    console.error(`clanker-broker: ${err.message}`);
    process.exit(2);
  }
  const log = (line) => console.log(`${new Date().toISOString()} [clanker-broker] ${line}`);
  const server = createBroker(cfg, log);
  server.listen(cfg.port, cfg.host, () => {
    log(`listening on ${cfg.host}:${server.address().port} role=${cfg.role} repos=${cfg.repos.length} push=${cfg.pushPrefix ? `refs/heads/${cfg.pushPrefix}/` : 'no'} hive=${cfg.hiveBase ? 'yes' : 'no'} model=${cfg.modelBase ? 'yes' : 'no'}`);
  });
  const stop = () => server.close(() => process.exit(0));
  process.on('SIGTERM', stop);
  process.on('SIGINT', stop);
}

if (require.main === module) main();

module.exports = { createBroker, loadConfig, splitTarget, leakGuard, parsePushCommands, HIVE_ROUTES, MODEL_ROUTES };
