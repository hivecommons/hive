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
//                                                for role scanner also POST .../pulls
//                                                from a head under the push prefix)
//   /git/<o>/<r>... -> https://github.com       (fetch: git-upload-pack; for role
//                                                scanner also a push whose every ref
//                                                is a branch under the push prefix)
//   /model/<path>   -> HIVE_BROKER_MODEL_URL    (inference routes only)
//
// With HIVE_BROKER_ROLE=relay the broker is the trusted half of a split
// contributor relay (src/docs/clanker-isolation.md): the relay process runs
// beside it in the same pod, owns the hub websocket and hands each task's CLI
// to a task pod. Two more families exist in that role:
//
//   /relay/task/{claim,result,status}
//                  -> HIVE_BROKER_RELAY_URL     (the relay's task API on
//                                                loopback; the task pod's only
//                                                way to ask for work)
//   /internal/task  (loopback only, never forwarded)
//                  the relay declares the task in hand: its repository list
//                  and the hub-minted task token. The broker injects that
//                  token on the task pod's GitHub and git calls, and the
//                  write allowlist (push to the task's branches, open or
//                  update its pull request) is open only while a task is
//                  declared and only for its repositories.
//
// In relay mode there is no long-lived GitHub credential at all: the task
// token the hub mints per assignment is the only GitHub credential, and it
// stays in this pod.
//
// It is a reverse proxy, not a forward proxy: there is no CONNECT, no
// absolute-URI request and no caller-chosen upstream host, so it needs no TLS
// interception and the task trusts no extra certificate authority.
//
// What it refuses, always:
//   - any route, method or repository that is not on the allowlist;
//   - GraphQL and every GitHub write; git push (git-receive-pack). The one
//     exception is role scanner: a push whose ref updates all name branches
//     under HIVE_BROKER_PUSH_PREFIX (read from the start of the push body
//     before a byte goes upstream), and POST /repos/<o>/<n>/pulls whose head
//     is such a branch. Never a delete, a tag, the default branch, a merge,
//     a label or an issue edit;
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
//                               "reviewer" (default, read-only on GitHub),
//                               "scanner" (adds the push / pull-request
//                               allowlist below), or "relay" for the split
//                               contributor relay.
//   HIVE_BROKER_PUSH_PREFIX     role scanner only, and required for it: the
//                               branch prefix the worker owns, ending in "/"
//                               (for example "clanker/"). Pushes and pull
//                               request heads must be branches under it.
//   HIVE_BROKER_LISTEN_HOST     listen address (default 0.0.0.0)
//   HIVE_BROKER_LISTEN_PORT     listen port (default 8377)
//   HIVE_BROKER_REPOS           comma-separated owner/name (or owner/*) list.
//                               Required for the GitHub and git routes in the
//                               reviewer role; also applied to hive calls that
//                               name a repository. In the relay role it is
//                               optional extra READ reach: the repositories of
//                               the task in hand are always readable.
//   HIVE_BROKER_HIVE_URL        hive base URL
//   HIVE_BROKER_HIVE_TOKEN[_FILE]    the worker's hive bearer token
//   HIVE_BROKER_GITHUB_TOKEN[_FILE]  GitHub token (read access is enough for
//                                    reviewer; scanner needs contents and pull
//                                    request write on the listed repositories).
//                                    REFUSED in the relay role: there the
//                                    hub-minted task token is the only GitHub
//                                    credential.
//   HIVE_BROKER_GITHUB_API_URL  default https://api.github.com
//   HIVE_BROKER_GITHUB_GIT_URL  default https://github.com
//   HIVE_BROKER_MODEL_URL       model endpoint base (what precedes /v1/...)
//   HIVE_BROKER_MODEL_KEY[_FILE]     model API key
//   HIVE_BROKER_MODEL_AUTH      how the key is sent: bearer (default),
//                               x-api-key, or both
//   HIVE_BROKER_HTTPS_PROXY     http(s)://host:port of a CONNECT proxy for the
//                               https upstreams (default: none, connect
//                               directly). The ambient HTTPS_PROXY is NOT
//                               read. TLS runs through the tunnel to the
//                               upstream, so the proxy never sees a
//                               credential; a plain-http upstream is never
//                               sent through it.
//   HIVE_BROKER_NO_PROXY        comma-separated hosts reached directly although
//                               a proxy is set (NO_PROXY syntax)
//   HIVE_BROKER_TASK_KEY[_FILE] optional key every request must present, as a
//                               bearer token or the password of basic auth.
//                               Set by bin/reviewer-farm.sh, whose broker
//                               listens on the host's loopback, where any local
//                               user can connect. Unset in a pod, where the
//                               network policy decides who can connect.
//   HIVE_BROKER_RELAY_URL       relay role only: base URL of the relay's task
//                               API (http://127.0.0.1:8388 in the generated
//                               manifests; same pod, so loopback)
//
// Design and threat model: src/docs/clanker-isolation.md.
'use strict';

const crypto = require('node:crypto');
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
// Model turns stream for minutes; a silent upstream is cut after this long.
const UPSTREAM_IDLE_TIMEOUT_MS = 15 * 60 * 1000;
// The user name GitHub expects in front of a token on git-over-https.
const GIT_BASIC_USER = 'x-access-token';
const MAX_PORT = 65535;
const GIT_UPLOAD_PACK = 'git-upload-pack';
const GIT_RECEIVE_PACK = 'git-receive-pack';
// The ref-update commands of a push sit before its pack data. They are read
// and checked before anything is sent upstream; this caps how much of the
// body that may take (one command is ~100 bytes).
const MAX_PUSH_COMMANDS_BYTES = 1024 * 1024;
// The fields a pull-request create may carry. Anything else (head_repo,
// issue, ...) is refused: each would change which branch or issue is used.
const PULL_CREATE_FIELDS = ['title', 'body', 'head', 'base', 'draft', 'maintainer_can_modify'];
// Roles that may write to GitHub through the narrow allowlist.
const GITHUB_WRITE_ROLES = ['scanner'];
// A branch name (or the part of one after the prefix): plain segments, no
// "." or ".." segment, no segment that starts with "." or ends in ".lock".
const BRANCH_SEGMENT_RE = /^[A-Za-z0-9_-][A-Za-z0-9._-]*$/;
const OID_RE = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;
const ZERO_OID_RE = /^0+$/;
// The body fields the hive routes are checked on.
const INSPECTED_BODY_FIELDS = ['role', 'repo', 'items'];
// The hive matches JSON field names the way Go's strings.EqualFold does.
// That folds two non-ASCII letters to ASCII ones: U+017F (long s) to "s"
// and U+212A (Kelvin sign) to "k". toLowerCase() leaves U+017F alone, so
// both are folded by hand before lower-casing.
function foldFieldName(key) {
  return key.replace(/ſ/g, 's').replace(/K/g, 'k').toLowerCase();
}
// The relay's task hand-off: a claim is one small JSON body, a result carries
// the CLI's captured output (bounded by the same cap the relay applies), and
// the relay's declaration of the task in hand is tiny. A declared
// content-length over this is refused rather than buffered.
const MAX_RELAY_BODY_BYTES = 32 * 1024 * 1024;
const MAX_INTERNAL_BODY_BYTES = 64 * 1024;
// A git push request starts with its ref-update commands in pkt-line format
// and ends with the packfile. Only the command list is inspected; it is a few
// hundred bytes even for a wide push, and anything past the flush packet is
// packfile bytes the broker forwards without reading.
const MAX_RELAY_PUSH_LIST_BYTES = 64 * 1024;
const MAX_PUSH_COMMANDS = 64;
// The exact routes of the relay task hand-off. Like every other route table
// here the paths are family-stripped — what follows the /relay family prefix
// is both what planRelayHandoff matches and what the relay's task API serves
// (a task pod asks the broker for /relay/task/claim; the relay upstream is
// asked for /task/claim).
const RELAY_HANDOFF_ROUTES = [
  { method: 'POST', path: '/task/claim' },
  { method: 'POST', path: '/task/result' },
  { method: 'GET', path: '/task/status' },
];
const ROLE_RELAY = 'relay';

const STATUS_BAD_REQUEST = 400;
const STATUS_FORBIDDEN = 403;
const STATUS_METHOD_NOT_ALLOWED = 405;
const STATUS_TOO_LARGE = 413;
const STATUS_UNAUTHORIZED = 401;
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
  // bin/scanner-worker.sh: the gate, the ranked lane, the lane claim and its
  // lease, and presence. A turn's result is recorded with the release
  // (outcome, superseded_by, reason), so there is no separate result route.
  scanner: [
    { method: 'GET', path: '/api/contribute/role-trust', role: 'query' },
    { method: 'GET', path: '/api/contribute/role-work', role: 'query' },
    { method: 'POST', path: '/api/contribute/role-work/claim', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/role-work/renew', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/role-work/release', role: 'body', repo: 'body' },
    { method: 'POST', path: '/api/contribute/worker-presence', role: 'body', items: true },
  ],
  // The relay role serves no hive routes to task pods at all: the relay
  // process in this pod owns the hub websocket, and a task pod has no reason
  // to talk to the hive. An empty table keeps planHive's exact-match refusal
  // honest rather than special-casing the family away.
  relay: [],
};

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
  // The broker answers the caller's 100-continue itself; the upstream gets
  // the body without waiting for one.
  'expect',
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

// taskKeyRefused answers whether the request lacks the key this broker was
// told to ask for. A key that is configured but unreadable refuses everything.
function taskKeyRefused(cfg, req) {
  if (!cfg.env.HIVE_BROKER_TASK_KEY && !cfg.env.HIVE_BROKER_TASK_KEY_FILE) return false;
  const want = readCredential(cfg.env, 'HIVE_BROKER_TASK_KEY');
  if (!want) return true;
  const [scheme, value = ''] = String(req.headers.authorization || '').split(' ');
  let got = '';
  if (scheme.toLowerCase() === 'bearer') got = value;
  else if (scheme.toLowerCase() === 'basic') got = Buffer.from(value, 'base64').toString('utf8').replace(/^[^:]*:/, '');
  const digest = (text) => crypto.createHash('sha256').update(text).digest();
  return !crypto.timingSafeEqual(digest(got), digest(want));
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

// nodeSupportsProxyEnv: https.Agent's `proxyEnv` option exists from Node
// 22.21 and 24.5. An older Node ignores the option without an error.
function nodeSupportsProxyEnv(version = process.versions.node) {
  const [major, minor] = version.split('.').map(Number);
  return major > 24 || (major === 24 && minor >= 5) || (major === 22 && minor >= 21);
}

// parseProxy returns the proxyEnv for the https upstreams, or null when no
// proxy is configured. It throws instead of falling back to a direct
// connection the operator did not ask for.
function parseProxy(env, supported = nodeSupportsProxyEnv()) {
  const value = String(env.HIVE_BROKER_HTTPS_PROXY || '').trim();
  const noProxy = String(env.HIVE_BROKER_NO_PROXY || '').trim();
  if (!value) {
    if (noProxy) throw new Error('HIVE_BROKER_NO_PROXY is set without HIVE_BROKER_HTTPS_PROXY');
    return null;
  }
  const base = parseBase('HIVE_BROKER_HTTPS_PROXY', value);
  if (base.prefix) throw new Error('HIVE_BROKER_HTTPS_PROXY must not carry a path');
  if (!supported) throw new Error('HIVE_BROKER_HTTPS_PROXY needs Node 22.21, 24.5 or newer');
  return { HTTPS_PROXY: base.origin, NO_PROXY: noProxy };
}

// upstreamAgent returns the agent for one upstream request: always a fresh
// connection (see forward), through the configured proxy for https only.
function upstreamAgent(cfg, target) {
  if (!cfg.proxyEnv || target.protocol !== 'https:') return false;
  return new https.Agent({ keepAlive: false, proxyEnv: cfg.proxyEnv });
}

// branchSegmentsValid reports whether every "/"-separated part of `name` is
// a plain branch-name segment.
function branchSegmentsValid(name) {
  if (typeof name !== 'string' || name === '') return false;
  return name.split('/').every((seg) => BRANCH_SEGMENT_RE.test(seg) && !seg.endsWith('.lock'));
}

function parsePushPrefix(role, value) {
  const prefix = String(value || '').trim();
  if (!GITHUB_WRITE_ROLES.includes(role)) {
    if (prefix) throw new Error(`HIVE_BROKER_PUSH_PREFIX only applies to role ${GITHUB_WRITE_ROLES.join(', ')}`);
    return '';
  }
  if (!prefix) throw new Error(`HIVE_BROKER_PUSH_PREFIX is required for role ${role}: the branch prefix the worker owns, ending in "/"`);
  if (!prefix.endsWith('/') || !branchSegmentsValid(prefix.slice(0, -1))) {
    throw new Error('HIVE_BROKER_PUSH_PREFIX must be branch-name segments ending in "/" (for example "clanker/")');
  }
  return prefix;
}

// branchAllowed reports whether `branch` (a name, not a ref) is a branch the
// worker owns: under the push prefix, with something after it.
function branchAllowed(cfg, branch) {
  if (!cfg.pushPrefix || typeof branch !== 'string') return false;
  if (!branch.startsWith(cfg.pushPrefix) || branch.length === cfg.pushPrefix.length) return false;
  return branchSegmentsValid(branch);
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
  if (role === ROLE_RELAY) {
    // The task token the hub mints per assignment is the only GitHub
    // credential in this mode. A configured long-lived token would be a
    // second credential this pod holds for no route that needs it, and a
    // write allowlist that quietly outlived every task.
    if (readCredential(env, 'HIVE_BROKER_GITHUB_TOKEN')) {
      throw new Error('HIVE_BROKER_GITHUB_TOKEN is not used in the relay role: the hub-minted task token is the only GitHub credential');
    }
    if (!env.HIVE_BROKER_RELAY_URL) {
      throw new Error('HIVE_BROKER_RELAY_URL is required in the relay role: the relay task API the /relay routes forward to');
    }
  }
  return {
    env,
    role,
    host: env.HIVE_BROKER_LISTEN_HOST || DEFAULT_LISTEN_HOST,
    port,
    modelAuth,
    proxyEnv: parseProxy(env),
    pushPrefix: parsePushPrefix(role, env.HIVE_BROKER_PUSH_PREFIX),
    repos: parseRepos(env.HIVE_BROKER_REPOS),
    hiveBase: env.HIVE_BROKER_HIVE_URL ? parseBase('HIVE_BROKER_HIVE_URL', env.HIVE_BROKER_HIVE_URL) : null,
    relayBase: role === ROLE_RELAY ? parseBase('HIVE_BROKER_RELAY_URL', env.HIVE_BROKER_RELAY_URL) : null,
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

// isLoopbackAddress answers whether a connected peer is this pod itself. The
// /internal routes are the relay's, and the relay runs in this pod; a task pod
// can only arrive over the pod network, never over this namespace's loopback,
// so the peer address is the whole boundary. (Kube-proxy never rewrites a
// source address to loopback; a Service connection arrives from the caller's
// pod IP.)
function isLoopbackAddress(addr) {
  return addr === '127.0.0.1' || addr === '::1' || addr === '::ffff:127.0.0.1';
}

// createTaskScope holds the relay's declaration of the task in hand: which
// repositories the task may write to, and the hub-minted token the broker
// injects on its GitHub and git calls. One instance lives inside each broker
// server, set over the loopback /internal routes and cleared when the task
// ends, so a token never outlives its assignment on this side either.
//
// Validation is total: a malformed declaration is refused, never trimmed into
// a weaker scope that happens to parse.
function createTaskScope() {
  let current = null; // { taskId, taskGen, repos: [lower-cased owner/name], token }
  const scopeRepoList = (value) => {
    if (!Array.isArray(value)) return null;
    const out = [];
    for (const raw of value) {
      const entry = String(raw || '').toLowerCase();
      const parts = entry.split('/');
      if (parts.length !== 2 || !SEGMENT_RE.test(parts[0]) || !SEGMENT_RE.test(parts[1]) ||
        parts[0] === '.' || parts[0] === '..' || parts[1] === '.' || parts[1] === '..') return null;
      out.push(entry);
    }
    return out;
  };
  return {
    // set declares the task in hand. Returns an error string, or null.
    set(body) {
      if (!body || typeof body !== 'object' || Array.isArray(body)) return 'the declaration must be a JSON object';
      if (typeof body.task_id !== 'string' || !body.task_id) return 'task_id is required';
      if (typeof body.github_token !== 'string' || !body.github_token) return 'github_token is required';
      const repos = scopeRepoList(body.repos);
      if (!repos) return 'repos must be a list of owner/name entries';
      if (repos.length === 0) return 'repos must name at least one repository';
      current = {
        taskId: body.task_id,
        taskGen: body.task_gen,
        repos,
        token: body.github_token,
      };
      return null;
    },
    clear() { current = null; },
    get() { return current; },
    // writeRepo: the repository a write (push, pull request) is for.
    writeRepo(owner, name) {
      return !!current && current.repos.includes(`${String(owner).toLowerCase()}/${String(name).toLowerCase()}`);
    },
    // readRepo: the repositories readable while this task runs. Reads are
    // strictly wider than writes on purpose: a fixer reads neighbouring
    // repositories the operator listed, and the task token the hub minted
    // already scopes what GitHub would answer.
    readRepo(cfg, owner, name) {
      return this.writeRepo(owner, name) || repoAllowed(cfg, owner, name);
    },
  };
}

// parsePushCommands inspects the head of a git-receive-pack request body and
// returns { ok, consumed, commands, reason }: ok with the byte length of the
// command list (through its flush packet) when every ref update creates or
// updates a branch, and a refusal otherwise. Everything after `consumed` is
// packfile the broker forwards without reading.
//
// The wire format (protocol v0, the only receive-pack protocol): a sequence of
// pkt-lines — 4 hex digits of total length, then the payload — each naming one
// ref update as "<old-oid> <new-oid> <refname>", the first with a NUL and the
// client's capabilities after the refname, then a "0000" flush packet, then
// the packfile. A delete is a command whose new oid is all zeros; git sends
// those for `git push :branch` and `git push --delete`, and they are refused
// here: a fixer creates and updates branches, it does not erase anyone's.
// A shallow checkout announces its grafts as "shallow <oid>" lines before the
// ref updates; they update no ref and are not counted as commands.
function parsePushCommands(buf) {
  let off = 0;
  let commands = 0;
  for (;;) {
    if (buf.length < off + 4) return { ok: false, reason: 'incomplete', incomplete: true };
    const len = parseInt(buf.slice(off, off + 4).toString('ascii'), 16);
    // The flush packet ("0000") is a length of zero, not a malformed length:
    // it ends the command list, and only a non-flush length below 4 (the
    // prefix itself) or above the protocol maximum is refused.
    if (len === 0) return { ok: true, consumed: off + 4, commands };
    if (!Number.isInteger(len) || len < 4 || len > 65524) {
      return { ok: false, reason: 'the request is not a pkt-line command stream' };
    }
    if (buf.length < off + len) return { ok: false, reason: 'incomplete', incomplete: true };
    const payload = buf.slice(off + 4, off + len).toString('utf8');
    if (payload.startsWith('shallow ')) {
      if (!OID_RE.test(payload.slice('shallow '.length).replace(/\n$/, ''))) {
        return { ok: false, reason: 'a shallow line is malformed' };
      }
      off += len;
      continue;
    }
    const m = /^([0-9a-f]{40,64}) ([0-9a-f]{40,64}) (refs\/heads\/[A-Za-z0-9][A-Za-z0-9._\/-]*)/.exec(payload);
    if (!m) return { ok: false, reason: 'every ref update must create or update a branch under refs/heads/' };
    if (/^0+$/.test(m[2])) return { ok: false, reason: 'branch deletion is not allowed through this broker' };
    if (m[3].includes('..') || m[3].endsWith('.lock')) {
      return { ok: false, reason: 'the branch name is not allowed through this broker' };
    }
    commands += 1;
    if (commands > MAX_PUSH_COMMANDS) {
      return { ok: false, reason: `a push may update at most ${MAX_PUSH_COMMANDS} refs` };
    }
    off += len;
  }
}

// readPushCommands reads the head of a git-receive-pack request stream: the
// bytes up to and including the command list's flush packet, bounded by
// MAX_RELAY_PUSH_LIST_BYTES. The stream is paused at whatever boundary was
// reached, so the caller can forward the remainder plus any bytes read past
// the flush without re-reading; `buffered` is everything consumed so far
// (which may include packfile bytes that arrived in the same chunk as the
// flush) and must be forwarded in full before the stream resumes.
function readPushCommands(req) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    let done = false;
    const finish = (result) => {
      if (done) return;
      done = true;
      req.pause();
      cleanup();
      resolve(result);
    };
    const onChunk = (chunk) => {
      chunks.push(chunk);
      size += chunk.length;
      const buf = Buffer.concat(chunks);
      const parsed = parsePushCommands(buf);
      if (!parsed.incomplete) finish({ ...parsed, buffered: buf });
      else if (size > MAX_RELAY_PUSH_LIST_BYTES) {
        finish({ ok: false, reason: 'the push command list is too large' });
      }
    };
    const onEnd = () => finish({ ok: false, reason: 'the request ended before its ref commands did' });
    const onError = (err) => {
      if (done) return;
      done = true;
      cleanup();
      reject(err);
    };
    const cleanup = () => {
      req.off('data', onChunk);
      req.off('end', onEnd);
      req.off('error', onError);
    };
    req.on('data', onChunk);
    req.on('end', onEnd);
    req.on('error', onError);
  });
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
  // plan.head is the start of a body that was read for inspection; the rest
  // is still in `req`. The two together are the whole body as received, so a
  // declared length still holds.
  if (plan.body) headers['content-length'] = plan.body.length;
  else if (!bodyless && /^[0-9]+$/.test(req.headers['content-length'] || '')) {
    headers['content-length'] = req.headers['content-length'];
  }

  const guard = leakGuard(plan.secrets);
  const client = target.protocol === 'https:' ? https : http;
  const upstream = client.request(target, { method: req.method, headers, agent: upstreamAgent(cfg, target) }, (up) => {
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
  } else if (plan.head) {
    upstream.write(plan.head);
    req.pipe(upstream);
  } else if (bodyless) {
    req.resume();
    upstream.end();
  } else if (plan.prime) {
    // The request head was read and validated (a push's ref commands); those
    // bytes plus everything the same chunk carried past them go first, then
    // the paused stream is piped through. The declared content-length still
    // covers exactly these bytes, so nothing is re-measured.
    upstream.write(plan.prime);
    req.pipe(upstream);
  } else {
    req.pipe(upstream);
  }
}

// readJsonObject parses an inspected body; null unless it is a JSON object.
function readJsonObject(body) {
  let parsed;
  try {
    parsed = JSON.parse(body.toString('utf8'));
  } catch {
    return null;
  }
  return parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : null;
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
    parsed = readJsonObject(body);
    if (!parsed) return { status: STATUS_BAD_REQUEST, reason: 'the request body must be a JSON object' };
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

// readPullCreateBody enforces the create-field allowlist every write role
// shares: a pull request create may carry only the plain fields, so no
// caller — scanner or task pod — can smuggle `issue` (converting an
// arbitrary open issue of the repository into a pull request) or any other
// field past the broker (hivecommons/hive#26382 review). Returns the
// re-serialised body GitHub decodes exactly the object that was checked, or
// a refusal plan.
async function readPullCreateBody(req, target) {
  if (target.query !== '') return { refusal: { status: STATUS_FORBIDDEN, reason: 'a pull request create takes no query' } };
  let body;
  try {
    body = await readBody(req, MAX_INSPECTED_BODY_BYTES);
  } catch (err) {
    return { refusal: err.tooLarge
      ? { status: STATUS_TOO_LARGE, reason: 'the request body is too large' }
      : { status: STATUS_BAD_REQUEST, reason: 'the request body could not be read' } };
  }
  const parsed = readJsonObject(body);
  if (!parsed) return { refusal: { status: STATUS_BAD_REQUEST, reason: 'the request body must be a JSON object' } };
  const extra = Object.keys(parsed).filter((key) => !PULL_CREATE_FIELDS.includes(key));
  if (extra.length > 0) {
    return { refusal: { status: STATUS_FORBIDDEN, reason: `a pull request create may carry only ${PULL_CREATE_FIELDS.join(', ')}` } };
  }
  return { body: Buffer.from(JSON.stringify(parsed)), parsed };
}

// planPullCreate checks POST /repos/<owner>/<name>/pulls for a write role:
// the head must be a branch under the push prefix in the SAME repository,
// and the body may carry only the plain create fields.
async function planPullCreate(cfg, req, target, rest) {
  const checked = await readPullCreateBody(req, target);
  if (checked.refusal) return checked.refusal;
  const parsed = checked.parsed;
  let head = parsed.head;
  if (typeof head === 'string' && head.includes(':')) {
    // "owner:branch" names a branch in owner's repository; only this
    // repository's own owner is a branch the push allowlist could have made.
    const owner = head.slice(0, head.indexOf(':'));
    if (owner.toLowerCase() !== String(rest[1]).toLowerCase()) {
      return { status: STATUS_FORBIDDEN, reason: 'the pull request head must be a branch of the same repository' };
    }
    head = head.slice(head.indexOf(':') + 1);
  }
  if (!branchAllowed(cfg, head)) {
    return { status: STATUS_FORBIDDEN, reason: `the pull request head must be a branch under ${cfg.pushPrefix}` };
  }
  if (!branchSegmentsValid(parsed.base)) {
    return { status: STATUS_BAD_REQUEST, reason: 'the pull request base must be a branch name' };
  }
  const token = readCredential(cfg.env, 'HIVE_BROKER_GITHUB_TOKEN');
  if (!token) return { status: STATUS_UNAVAILABLE, reason: 'the GitHub credential is not available' };
  return {
    family: 'github', base: cfg.githubApiBase, path: `/${rest.join('/')}`, query: '',
    // Re-serialised, so GitHub decodes exactly the object that was checked.
    body: checked.body,
    auth: { authorization: `Bearer ${token}` }, secrets: githubSecrets(token),
  };
}

// githubCredential is the credential the GitHub and git routes carry: the
// broker's long-lived read token in the reviewer role, and the task token of
// the task in hand in the relay role (there is no long-lived GitHub
// credential there). Null means "not available", which the callers turn into
// a 503 — never an unauthenticated forward.
function githubCredential(cfg, scope) {
  if (cfg.role === ROLE_RELAY) {
    const s = scope.get();
    return s ? { token: s.token, secrets: githubSecrets(s.token) } : null;
  }
  const token = readCredential(cfg.env, 'HIVE_BROKER_GITHUB_TOKEN');
  return token ? { token, secrets: githubSecrets(token) } : null;
}

// The GitHub REST writes a fixer needs, and nothing else: opening a pull
// request, updating any pull request of the task's repositories (the broker
// does not track which one the task opened — per-repository granularity, as
// the docs' limits state), and commenting on any issue or pull request in
// them. Every other write — including creating issues, editing labels,
// merging, and anything under another user's namespace — is refused; reads of
// the listed repositories cover the rest of a fixer's work.
const GITHUB_WRITE_ROUTES = [
  { method: 'POST', tail: ['pulls'] },
  { method: 'PATCH', tail: ['pulls', /^\d+$/] },
  { method: 'POST', tail: ['issues', /^\d+$/, 'comments'] },
];

function githubWriteRoute(method, tail) {
  return GITHUB_WRITE_ROUTES.some((r) => r.method === method &&
    r.tail.length === tail.length &&
    r.tail.every((want, i) => (want instanceof RegExp ? want.test(tail[i]) : want === tail[i])));
}

async function planGithubApi(cfg, req, target, rest, scope) {
  if (rest.length < 3 || rest[0] !== 'repos' || !SEGMENT_RE.test(rest[1]) || !SEGMENT_RE.test(rest[2])) {
    return { status: STATUS_FORBIDDEN, reason: 'only /repos/<owner>/<name>/... is allowed on GitHub' };
  }
  const owner = rest[1];
  const name = rest[2];
  const tail = rest.slice(3);
  // Set only for a relay-role pull create, whose body the allowlist check
  // below reads and re-serialises; null means "stream the caller's body".
  let forwardBody = null;
  if (req.method !== 'GET' && req.method !== 'HEAD') {
    if (cfg.role !== ROLE_RELAY) {
      if (GITHUB_WRITE_ROLES.includes(cfg.role)) {
        if (req.method === 'POST' && tail.length === 1 && tail[0] === 'pulls') {
          if (!repoAllowed(cfg, owner, name)) {
            return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
          }
          return planPullCreate(cfg, req, target, rest);
        }
        return { status: STATUS_FORBIDDEN, reason: 'the only GitHub write through this broker is opening a pull request' };
      }
      return { status: STATUS_FORBIDDEN, reason: 'GitHub is read-only through this broker' };
    }
    if (!githubWriteRoute(req.method, tail)) {
      return { status: STATUS_FORBIDDEN, reason: 'only opening or updating a pull request, and commenting, are allowed on GitHub in this mode' };
    }
    if (!scope.writeRepo(owner, name)) {
      return { status: STATUS_FORBIDDEN, reason: 'writes are allowed only for the repository of the task in hand' };
    }
    // A pull create gets the same field allowlist the scanner role enforces
    // (hivecommons/hive#26382 review): the task's agent may open a pull
    // request, not convert an arbitrary open issue of the repository into
    // one (`issue`) or reach for fields the create route never needed. The
    // head/base branch checks stay scanner-only — the relay role pushes and
    // opens on any branch of the declared repositories, with no push prefix.
    if (req.method === 'POST' && tail.length === 1 && tail[0] === 'pulls') {
      const checked = await readPullCreateBody(req, target);
      if (checked.refusal) return checked.refusal;
      forwardBody = checked.body;
    }
  } else if (!(cfg.role === ROLE_RELAY ? scope.readRepo(cfg, owner, name) : repoAllowed(cfg, owner, name))) {
    return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
  }
  const cred = githubCredential(cfg, scope);
  if (!cred) {
    return { status: STATUS_UNAVAILABLE, reason: cfg.role === ROLE_RELAY
      ? 'no task is in hand, so no GitHub credential is available'
      : 'the GitHub credential is not available' };
  }
  return {
    family: 'github', base: cfg.githubApiBase, path: `/${rest.join('/')}`, query: target.query,
    // Set only for a pull create, whose body was read and re-serialised by
    // the allowlist check above; every other write streams through as-is.
    body: forwardBody,
    auth: { authorization: `Bearer ${cred.token}` }, secrets: cred.secrets,
  };
}

// checkPushCommand checks one pkt-line payload of a push's update request.
// It returns null when the line is allowed, else the reason it is not.
function checkPushCommand(cfg, payload, first) {
  let line = payload.toString('latin1');
  if (line.endsWith('\n')) line = line.slice(0, -1);
  if (line.startsWith('shallow ')) {
    return OID_RE.test(line.slice('shallow '.length)) ? null : 'a shallow line is malformed';
  }
  // A signed push carries its commands inside a certificate block; it is
  // refused rather than parsed a second way.
  if (line.startsWith('push-cert')) return 'signed pushes are not supported through this broker';
  const nul = line.indexOf('\0');
  if (nul !== -1) {
    // Capabilities follow a NUL on the first command only.
    if (!first) return 'a ref update is malformed';
    line = line.slice(0, nul);
  }
  const parts = line.split(' ');
  if (parts.length !== 3 || !OID_RE.test(parts[0]) || !OID_RE.test(parts[1])) return 'a ref update is malformed';
  const ref = parts[2];
  if (!ref.startsWith('refs/heads/') || !branchAllowed(cfg, ref.slice('refs/heads/'.length))) {
    return `only branches under ${cfg.pushPrefix} may be pushed (refused ${ref.slice(0, 200)})`;
  }
  if (ZERO_OID_RE.test(parts[1])) return 'deleting a branch is not allowed through this broker';
  return null;
}

// readPushCommands reads the start of a git-receive-pack request body up to
// the flush packet that ends its ref-update commands, and checks every
// command. It resolves { head } (the bytes read so far, which may run into
// the pack) or { reason }. The rest of the body is left unread in `req`,
// paused; piping `req` afterwards sends it on (and ends the upstream request
// even when the body had already ended).
function readScannerPushCommands(cfg, req) {
  return new Promise((resolve) => {
    let buf = Buffer.alloc(0);
    let pos = 0;
    let commands = 0;
    // A body that is nothing but a flush packet is git's auth probe, sent
    // before a push too large for one buffer. It updates no ref; it is
    // forwarded only once the body is known to hold nothing else.
    let probe = false;
    let settled = false;
    const finish = (result) => {
      if (settled) return;
      settled = true;
      req.pause();
      req.removeListener('data', onData);
      req.removeListener('end', onEnd);
      req.removeListener('error', onError);
      resolve(result);
    };
    // parse walks the complete pkt-lines in buf. It returns true once it has
    // settled the request (the flush was reached, or a line was refused) and
    // false when it needs more input.
    const parse = () => {
      while (buf.length - pos >= 4) {
        const hex = buf.subarray(pos, pos + 4).toString('latin1');
        const len = /^[0-9a-f]{4}$/i.test(hex) ? parseInt(hex, 16) : -1;
        if (len === 0) {
          if (commands > 0) {
            finish({ head: buf });
            return true;
          }
          if (buf.length > pos + 4) {
            finish({ reason: 'a push with no ref update is not allowed' });
            return true;
          }
          probe = true;
          return false;
        }
        if (len < 4) {
          // Not hex, or a v2 delimiter / response-end packet: not a v0/v1
          // update request.
          finish({ reason: 'the push body is not a git pkt-line update request' });
          return true;
        }
        if (buf.length - pos < len) return false;
        const payload = buf.subarray(pos + 4, pos + len);
        const shallow = payload.toString('latin1', 0, 8) === 'shallow ';
        const refused = checkPushCommand(cfg, payload, commands === 0 && !shallow);
        if (refused) {
          finish({ reason: refused });
          return true;
        }
        if (!shallow) commands += 1;
        pos += len;
      }
      return false;
    };
    function onData(chunk) {
      if (probe) {
        finish({ reason: 'a push with no ref update is not allowed' });
        return;
      }
      buf = Buffer.concat([buf, chunk]);
      if (parse()) return;
      if (buf.length > MAX_PUSH_COMMANDS_BYTES) finish({ reason: 'the push ref-update list is too large' });
    }
    function onEnd() {
      if (probe) {
        finish({ head: buf });
        return;
      }
      finish({ reason: 'the push body ended before its ref-update list did' });
    }
    function onError() {
      finish({ reason: 'the request body could not be read' });
    }
    req.on('data', onData);
    req.on('end', onEnd);
    req.on('error', onError);
  });
}

async function planGit(cfg, req, target, rest, scope) {
  // /git/<owner>/<name>[.git]/info/refs?service=git-upload-pack   (GET, fetch)
  // /git/<owner>/<name>[.git]/git-upload-pack                     (POST, fetch)
  // /git/<owner>/<name>[.git]/info/refs?service=git-receive-pack  (GET, push)
  // /git/<owner>/<name>[.git]/git-receive-pack                    (POST, push)
  if (rest.length < 3 || !SEGMENT_RE.test(rest[0]) || !SEGMENT_RE.test(rest[1])) {
    return { status: STATUS_FORBIDDEN, reason: 'not a git route' };
  }
  const name = rest[1].replace(/\.git$/i, '');
  const tail = rest.slice(2).join('/');
  const fetchRefs = req.method === 'GET' && tail === 'info/refs' && target.query === `service=${GIT_UPLOAD_PACK}`;
  const fetchPack = req.method === 'POST' && tail === GIT_UPLOAD_PACK && target.query === '';
  const scannerPush = GITHUB_WRITE_ROLES.includes(cfg.role) && Boolean(cfg.pushPrefix);
  const writes = cfg.role === ROLE_RELAY || scannerPush;
  const pushRefs = writes && req.method === 'GET' && tail === 'info/refs' && target.query === `service=${GIT_RECEIVE_PACK}`;
  const pushPack = writes && req.method === 'POST' && tail === GIT_RECEIVE_PACK && target.query === '';
  if (!fetchRefs && !fetchPack && !pushRefs && !pushPack) {
    return { status: STATUS_FORBIDDEN, reason: scannerPush
      ? `only git fetch and a push to branches under ${cfg.pushPrefix} are allowed`
      : cfg.role === ROLE_RELAY
        ? 'only git fetch and, in the relay role, a push of the task in hand are allowed'
        : 'only git fetch (git-upload-pack) is allowed; pushes are refused' };
  }
  if (!name) {
    return { status: STATUS_FORBIDDEN, reason: 'the repository is not on this broker\'s allowlist' };
  }
  const pushing = pushRefs || pushPack;
  const readOK = cfg.role === ROLE_RELAY ? scope.readRepo(cfg, rest[0], name) : repoAllowed(cfg, rest[0], name);
  const writeOK = cfg.role === ROLE_RELAY ? scope.writeRepo(rest[0], name) : repoAllowed(cfg, rest[0], name);
  if (pushing ? !writeOK : !readOK) {
    return { status: STATUS_FORBIDDEN, reason: pushing
      ? 'a push is allowed only for the repository of the task in hand'
      : 'the repository is not on this broker\'s allowlist' };
  }
  const cred = githubCredential(cfg, scope);
  if (!cred) {
    return { status: STATUS_UNAVAILABLE, reason: cfg.role === ROLE_RELAY
      ? 'no task is in hand, so no GitHub credential is available'
      : 'the GitHub credential is not available' };
  }
  const plan = {
    family: 'git', base: cfg.githubGitBase, path: `/${rest[0]}/${name}.git/${tail}`, query: target.query,
    auth: { authorization: `Basic ${cred.secrets[1]}` }, secrets: cred.secrets,
  };
  if (pushPack) {
    // Both roles read the ref names from the body itself, so a body the broker
    // cannot read as plain bytes is refused rather than passed on unchecked
    // (hivecommons/hive#26382 review).
    const encoding = String(req.headers['content-encoding'] || 'identity').trim().toLowerCase();
    if (encoding !== 'identity') {
      return { status: STATUS_FORBIDDEN, reason: 'a compressed push body cannot be checked; it is refused' };
    }
  }
  if (pushPack && cfg.role !== ROLE_RELAY) {
    return readScannerPushCommands(cfg, req).then((got) => (got.reason
      ? { status: STATUS_FORBIDDEN, reason: got.reason }
      : { ...plan, head: got.head }));
  }
  if (pushPack) {
    // The ref commands are inspected before anything is forwarded: only
    // branch creates and updates of the task's repository pass, and the
    // packfile behind them is streamed, not buffered (a push can be large).
    let parsed;
    try {
      parsed = await readPushCommands(req);
    } catch {
      return { status: STATUS_BAD_REQUEST, reason: 'the push request could not be read' };
    }
    if (!parsed.ok) {
      req.resume();
      return { status: STATUS_FORBIDDEN, reason: parsed.reason };
    }
    plan.prime = parsed.buffered;
  }
  return plan;
}

// planRelayHandoff forwards the task hand-off to the relay's task API. The
// broker adds no credential in either direction: the relay's answer carries
// the task's prompt and command, never a token, and the task pod's claim and
// result bodies are its own words. The current task token is in the leak
// guard anyway, so a relay bug that echoed it would be cut before the task
// pod saw it.
async function planRelayHandoff(cfg, req, target, rest, scope) {
  if (!cfg.relayBase) return { status: STATUS_UNAVAILABLE, reason: 'no relay upstream is configured' };
  const path = `/${rest.join('/')}`;
  if (!RELAY_HANDOFF_ROUTES.some((r) => r.method === req.method && r.path === path)) {
    return { status: STATUS_FORBIDDEN, reason: 'unknown relay task route' };
  }
  if (req.method !== 'GET') {
    const declared = /^[0-9]+$/.test(req.headers['content-length'] || '') ? Number(req.headers['content-length']) : 0;
    if (declared > MAX_RELAY_BODY_BYTES) {
      return { status: STATUS_TOO_LARGE, reason: 'the relay task request body is too large' };
    }
  }
  const secrets = [];
  const s = scope.get();
  if (s) secrets.push(s.token);
  return { family: 'relay', base: cfg.relayBase, path, query: target.query, secrets };
}

// handleInternalTask serves the relay's declaration of the task in hand. It
// answers the broker itself and is never forwarded. Loopback only: the relay
// runs in this pod, and nothing that arrives over the pod network may declare
// a task scope or clear one.
async function handleInternalTask(cfg, req, res, target, rest, scope, log) {
  if (cfg.role !== ROLE_RELAY) {
    req.resume();
    deny(res, STATUS_FORBIDDEN, 'the internal routes exist only in the relay role');
    return;
  }
  if (!isLoopbackAddress(req.socket.remoteAddress || '')) {
    req.resume();
    log(`${req.method} internal route refused: not loopback`);
    deny(res, STATUS_FORBIDDEN, 'the internal routes are for the relay in this pod');
    return;
  }
  const path = `/${rest.join('/')}`;
  // The path is family-stripped (the /internal prefix named the family), so
  // the relay's declaration route is /task: /internal/task on the wire.
  if (req.method === 'DELETE' && path === '/task' && !target.query) {
    req.resume();
    scope.clear();
    log('task scope cleared');
    const body = JSON.stringify({ ok: true });
    res.writeHead(200, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) });
    res.end(body);
    return;
  }
  if (req.method === 'POST' && path === '/task' && !target.query) {
    let body;
    try {
      body = await readBody(req, MAX_INTERNAL_BODY_BYTES);
    } catch (err) {
      deny(res, err.tooLarge ? STATUS_TOO_LARGE : STATUS_BAD_REQUEST, 'the task declaration could not be read');
      return;
    }
    let parsed = null;
    try {
      parsed = JSON.parse(body.toString('utf8'));
    } catch {
      parsed = null;
    }
    const problem = scope.set(parsed);
    if (problem) {
      deny(res, STATUS_BAD_REQUEST, problem);
      return;
    }
    const s = scope.get();
    log(`task scope declared task=${s.taskId} repos=${s.repos.length}`);
    const out = JSON.stringify({ ok: true });
    res.writeHead(200, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(out) });
    res.end(out);
    return;
  }
  req.resume();
  deny(res, STATUS_FORBIDDEN, 'unknown internal route');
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
  // The relay's declaration of the task in hand. Empty (and every GitHub and
  // git route closed) until the relay declares one over loopback.
  const scope = createTaskScope();
  const server = http.createServer(async (req, res) => {
    try {
      const target = splitTarget(req.url);
      if (!target) {
        req.resume();
        deny(res, STATUS_BAD_REQUEST, 'the request target is not a plain path');
        return;
      }
      const [family, ...rest] = target.segments;
      if (taskKeyRefused(cfg, req)) {
        req.resume();
        log(`${req.method} refused: no valid task key`);
        // git sends the key in its URL only after a basic challenge.
        res.setHeader('www-authenticate', 'Basic realm="clanker-broker"');
        deny(res, STATUS_UNAUTHORIZED, 'this broker needs its task key');
        return;
      }
      if (family === 'healthz' && rest.length === 0 && req.method === 'GET') {
        req.resume();
        const body = JSON.stringify(cfg.pushPrefix
          ? { ok: true, role: cfg.role, push_prefix: cfg.pushPrefix }
          : { ok: true, role: cfg.role });
        res.writeHead(200, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) });
        res.end(body);
        return;
      }
      if (family === 'internal') {
        await handleInternalTask(cfg, req, res, target, rest, scope, log);
        return;
      }
      let plan;
      if (family === 'hive') plan = await planHive(cfg, req, target, rest);
      else if (family === 'github') plan = await planGithubApi(cfg, req, target, rest, scope);
      else if (family === 'git') plan = await planGit(cfg, req, target, rest, scope);
      else if (family === 'model') plan = planModel(cfg, req, target, rest);
      else if (family === 'relay') plan = await planRelayHandoff(cfg, req, target, rest, scope);
      else plan = { status: STATUS_FORBIDDEN, reason: 'unknown route family' };
      // Only a plan that must read the body (a pull request create, a push)
      // is awaited. Any other plan is settled in this tick: a refusal is
      // written before the parser reaches bytes a client sent unframed after
      // a GET or DELETE, which would otherwise end in a clientError that
      // destroys the socket before the refusal is sent.
      if (plan && typeof plan.then === 'function') plan = await plan;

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
    log(`listening on ${cfg.host}:${server.address().port} role=${cfg.role}${cfg.pushPrefix ? ` push_prefix=${cfg.pushPrefix}` : ''} repos=${cfg.repos.length} hive=${cfg.hiveBase ? 'yes' : 'no'} model=${cfg.modelBase ? 'yes' : 'no'} proxy=${cfg.proxyEnv ? 'yes' : 'no'}`);
    if (!cfg.proxyEnv && (process.env.HTTPS_PROXY || process.env.https_proxy)) {
      log('HTTPS_PROXY is set but not used; set HIVE_BROKER_HTTPS_PROXY to send the https upstreams through a proxy');
    }
  });
  const stop = () => server.close(() => process.exit(0));
  process.on('SIGTERM', stop);
  process.on('SIGINT', stop);
}

if (require.main === module) main();

module.exports = {
  createBroker, loadConfig, splitTarget, leakGuard, HIVE_ROUTES, MODEL_ROUTES,
  parseProxy, nodeSupportsProxyEnv, createTaskScope, parsePushCommands, isLoopbackAddress, RELAY_HANDOFF_ROUTES,
};
