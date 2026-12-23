'use strict';

// Task-split broker for the contributor relay (hivecommons/hive#26330).
//
// WHY THIS EXISTS. By default the relay spawns the coding CLI as its own
// child, so the process that runs model-written code shares the relay's
// user and environment: the registration token, the hub-delivered GitHub
// token and the model API key are all within its reach (the token cache
// file is 0600 but same-user, and the entrypoint's git credential helper
// writes GH_TOKEN into the shared HOME). The split mode turns the relay
// itself into the trusted side — the issue puts it "in the broker pod, or
// as the broker" — and moves every coding-CLI execution out to a task
// executor that holds NONE of the three credentials:
//
//   relay (trusted)                      executor + coding CLI (task side)
//   - registration token                 - the task API bearer token only
//   - hub-delivered GitHub token         - a placeholder model key
//   - model API key                      - git rewritten to the broker
//   - the websocket, the hub frames      - the CLI and its children
//
// The hand-off is a POLL, not a per-task Job: the executor asks
// GET /task/next and runs what it is given. A Job-launching relay would
// need a ServiceAccount token and create-Job rights — a fourth credential
// and a permission nothing else on this path needs — while polling needs
// none, works identically outside Kubernetes (which is how the tests
// exercise it), and leaves the task lifecycle (leases, progress frames,
// completion) with the relay, which already owns it.
//
// WHAT THE TASK SIDE CAN ASK FOR (everything else is 404):
//   GET  /task/next?workspace=  the next task hand-off (204 when idle)
//   POST /task/:id/progress    keepalive while a task runs (409 once revoked)
//   POST /task/:id/result      the run's exit status and captured output
//   GET  /identity             the git identity for the task-side .gitconfig
//   GET  /knowledge            the hub knowledge export, served read-only
//   /git/...                   git smart HTTP for the task's repository,
//                              push restricted to the task's own branch
//   /github/...                GitHub REST: reads for the task's repository,
//                              open a PR from the task's branch, fork it
//   /model/...                 model inference with the placeholder key
//                              replaced by the real one
//
// The GitHub routes are scoped to the repository of the task in hand
// (plus the contributor's fork of it, where a fork-model contributor
// pushes), and the write surface is a fixer's: push to the task's branch,
// open or update the pull request from it. The task token never leaves
// this process: the broker adds it on the way out and strips anything
// the client tried to send.
//
// Fail-closed rules shared with the reviewer broker (#26326): CONNECT,
// upgrades and absolute-URI targets are refused; a missing credential is
// a 503, never an unauthenticated forward; a response that contains one
// of the broker's credentials is cut before it reaches the task side.
//
// Opt-in: nothing here starts unless the relay runs with
// HIVE_RELAY_TASK_SPLIT=1. A relay that does not set it is unchanged.

const http = require('http');
const https = require('https');
const crypto = require('crypto');
const { URL } = require('url');

// The model key the task side is given. It is a placeholder, never a real
// credential: the broker replaces it (and any Authorization header) with
// the real key before the request leaves the trusted side.
const TASK_MODEL_KEY_PLACEHOLDER = 'hive-task-broker-placeholder';

// Env vars whose presence in the executor's environment means a credential
// leaked into the task pod: the executor refuses to start and names the
// variable (never the value). The three credentials of the threat model
// plus the other long-lived keys the entrypoint can stage.
const EXECUTOR_FORBIDDEN_ENV = [
  'GH_TOKEN',
  'GITHUB_TOKEN',
  'GH_ENTERPRISE_TOKEN',
  'GITHUB_PAT',
  'HIVE_REGISTRATION_TOKEN',
  'HIVE_LITELLM_API_KEY',
  'AGENT_ROUTER_USAGE_KEY',
  'HIVE_LOCAL_MODEL_KEY',
  'HIVE_CLAUDE_CREDENTIALS_B64',
  'ANTHROPIC_API_KEY',
  'OPENAI_API_KEY',
  'GEMINI_API_KEY',
  'BOB_API_KEY',
  'BOBSHELL_API_KEY',
  'OPENROUTER_API_KEY',
  'DEEPSEEK_API_KEY',
  'DASHSCOPE_API_KEY',
  'QWEN_API_KEY',
];

// Files whose presence in the executor's HOME means the same thing.
const EXECUTOR_FORBIDDEN_HOME_FILES = [
  '.git-credential-hive',      // the entrypoint's credential helper payload
  '.claude/.credentials.json', // a delivered Claude OAuth credential
];

// Backends whose model access is a (base URL, API key) pair the broker can
// hold. A backend that authenticates by an interactive login (claude with
// its OAuth credential, agy's Google flow, copilot) cannot be split: the
// login IS the model credential and the CLI must hold it, so the mode
// refuses to start for them rather than ship a weaker mode under the same
// name (the issue's rule for a credential that cannot be kept out).
const TASK_SPLIT_BACKENDS = new Set(['claude', 'litellm', 'codex', 'opencode']);

// Model paths the broker forwards. Inference and model listing only: no
// key management, no files, nothing else a stolen session could spend.
const MODEL_ALLOWED_PATHS = new Set([
  '/v1/messages',
  '/v1/messages/count_tokens',
  '/v1/chat/completions',
  '/v1/responses',
  '/v1/models',
]);

// How much of a GitHub REST request body the broker will parse. A pull
// request description is a few kilobytes; anything bigger is not a PR the
// fixer path opens.
const MAX_JSON_BODY_BYTES = 1024 * 1024;

// How much of a git-receive-pack body the broker will inspect for the ref
// command block. Commands are one pkt-line each; 64KB is hundreds of refs.
const MAX_PUSH_HEAD_BYTES = 64 * 1024;

// parseTaskSplitConfig reads the opt-in and its knobs. Returns
// { enabled, addr, token, modelUpstream, modelKey, errors } — errors is a
// list of refuse-to-start reasons (empty when the mode is off entirely).
function parseTaskSplitConfig(env) {
  const enabled = env.HIVE_RELAY_TASK_SPLIT === '1';
  const errors = [];
  if (!enabled) return { enabled: false, errors };
  if (!env.HIVE_RELAY_TASK_API_TOKEN) {
    errors.push('HIVE_RELAY_TASK_SPLIT=1 requires HIVE_RELAY_TASK_API_TOKEN: the bearer the task executor authenticates with. Generate one (e.g. openssl rand -hex 32) and give it to the relay and the executor only.');
  }
  const addr = env.HIVE_RELAY_TASK_API_ADDR || '127.0.0.1:8379';
  const modelUpstream = (env.HIVE_RELAY_TASK_MODEL_UPSTREAM || '').replace(/\/+$/, '');
  const modelKey = env.HIVE_RELAY_TASK_MODEL_KEY || '';
  if (!modelUpstream) errors.push('HIVE_RELAY_TASK_SPLIT=1 requires HIVE_RELAY_TASK_MODEL_UPSTREAM: the model endpoint base URL (the part before /v1/...), which the broker calls with the real key.');
  if (!modelKey) errors.push('HIVE_RELAY_TASK_SPLIT=1 requires HIVE_RELAY_TASK_MODEL_KEY: the model API key the broker injects. The task side never sees it.');
  return { enabled: true, addr, token: env.HIVE_RELAY_TASK_API_TOKEN || '', modelUpstream, modelKey, errors };
}

// isSafeRepoName mirrors the relay's TASK_REPO_SHAPE check: owner/name of
// plain characters, no traversal.
function isSafeRepoName(repo) {
  return typeof repo === 'string' && /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo) &&
    !repo.split('/').some(seg => seg === '.' || seg === '..');
}

// assignedTaskBranch is the one branch a task may push and open its pull
// request from. Same shape as the relay's forgejoTaskBranch, so a split
// GitHub task and a Forgejo task name branches identically.
function assignedTaskBranch(taskId) {
  const id = String(taskId || '').replace(/[^A-Za-z0-9._-]+/g, '-').replace(/^[-.]+|[-.]+$/g, '');
  return id ? `hive-task/${id}` : '';
}

// parseReceivePackCommands reads the pkt-line command block at the start of
// a git-receive-pack request body and returns the ref updates it asks for:
// [{ old, new, ref }]. Returns null when the buffer does not hold a whole
// command block (the caller keeps reading) and { commands } never when the
// block is malformed — see parseReceivePackHead for the wrapper.
function parseReceivePackCommands(buf) {
  if (!Buffer.isBuffer(buf) || buf.length < 4) return null;
  const commands = [];
  let off = 0;
  let first = true;
  while (off + 4 <= buf.length) {
    const len = parseInt(buf.toString('ascii', off, off + 4), 16);
    if (!Number.isFinite(len)) return null;
    if (len === 0) return commands; // flush-pkt: end of the command block
    if (len < 4 || off + len > buf.length) return null;
    let line = buf.toString('utf8', off + 4, off + len).replace(/\n$/, '');
    if (first) {
      // The first command line carries a NUL-separated capability list.
      const nul = line.indexOf('\0');
      if (nul >= 0) {
        const caps = line.slice(nul + 1);
        line = line.slice(0, nul);
        // A signed push replaces the command block with a signed payload
        // this parser does not model; refuse rather than guess.
        if (/\bpush-cert\b/.test(caps)) return null;
      }
      first = false;
    }
    const m = /^([0-9a-f]{40}) ([0-9a-f]{40}) (.+)$/.exec(line) ||
      /^([0-9a-f]{64}) ([0-9a-f]{64}) (.+)$/.exec(line);
    if (!m) return null;
    commands.push({ old: m[1], new: m[2], ref: m[3] });
    off += len;
  }
  return null; // no flush-pkt within what we have: keep reading
}

// secretScrubber returns a Transform stream that copies its input through
// and destroys the stream when any of the given secret values appears —
// including one spanning a chunk boundary, via a small carry buffer. Used
// on every proxied response so an upstream that echoes a credential (an
// error message, a debug endpoint) cannot hand it to the task side.
function secretScrubber(secrets) {
  const { Transform } = require('stream');
  const needles = secrets.filter(s => typeof s === 'string' && s.length >= 8);
  const carryLen = needles.reduce((n, s) => Math.max(n, s.length), 8) - 1;
  let carry = Buffer.alloc(0);
  return new Transform({
    transform(chunk, _enc, cb) {
      const window = carry.length ? Buffer.concat([carry, chunk]) : chunk;
      for (const needle of needles) {
        if (window.includes(needle)) {
          this.destroy(new Error('response contained a broker credential; cut'));
          return;
        }
      }
      carry = window.length > carryLen ? window.slice(window.length - carryLen) : window;
      cb(null, chunk);
    },
  });
}

// splitListenAddr splits "host:port" on the last colon (an IPv6 literal in
// brackets works; a bare IPv6 address is refused by the caller's config
// check because nobody writes one there).
function splitListenAddr(addr) {
  const s = String(addr);
  const idx = s.lastIndexOf(':');
  if (idx < 1) return { host: '127.0.0.1', port: 8379 };
  return { host: s.slice(0, idx).replace(/^\[|\]$/g, ''), port: Number(s.slice(idx + 1)) };
}

// createTaskBroker builds the split-mode HTTP server. config:
//   token, modelUpstream, modelKey   from parseTaskSplitConfig + the relay's
//                                    model route
//   addr                             the listen address
//   gitUpstream                      default https://github.com (test seam)
//   githubApiUpstream                default https://api.github.com (test seam)
// hooks:
//   getTaskToken()          the GitHub token for the task in hand (or '')
//   getContributorLogin()   the contributor's GitHub login (or '')
//   getRegistrationToken()  the relay registration token (or ''), scrub-only
//   getIdentity()           { name, email } for /identity (or null)
//   getKnowledge()          the knowledge export text for /knowledge (or '')
//   log(msg)                diagnostics
// The server is created stopped; start() returns a promise that resolves
// with its address once listening (port 0 picks a free one).
function createTaskBroker(config, hooks) {
  const state = {
    server: null,
    address: '',
    startPromise: null,
    queue: [],
    // The task currently offered to / running on the executor:
    // { spec, build, onClose, openedPRs, startedAt, result, revoked, executorCtx }
    active: null,
  };

  function refuse(res, code, message) {
    if (res.headersSent) { try { res.destroy(); } catch (_) { /* already gone */ } return; }
    res.writeHead(code, { 'Content-Type': 'text/plain; charset=utf-8' });
    res.end(message);
  }

  function sendJSON(res, code, obj) {
    const body = JSON.stringify(obj);
    res.writeHead(code, { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(body) });
    res.end(body);
  }

  // authed checks the executor bearer. Every route requires it: the task
  // API because it hands out work, the proxy routes because they spend the
  // task token. 401, never a passthrough. Constant-time on the digest so
  // the comparison leaks nothing about the token.
  function authed(req) {
    const m = /^Bearer (.+)$/.exec(req.headers.authorization || '');
    if (!m || !config.token) return false;
    const a = crypto.createHash('sha256').update(m[1]).digest();
    const b = crypto.createHash('sha256').update(config.token).digest();
    return crypto.timingSafeEqual(a, b);
  }

  // currentTaskScope is what the proxy routes are scoped to, or null when
  // the executor holds no task (git/GitHub/model calls then all refuse:
  // there is no "repository of the task in hand" to allow).
  function currentTaskScope() {
    const entry = state.active;
    if (!entry || entry.revoked || entry.result) return null;
    return entry;
  }

  // allowedGitRepos: the task's repository plus the contributor's fork of
  // it (same repo name under the contributor's login), which is where a
  // fork-model contributor pushes. Nothing else.
  function allowedGitRepos(scope) {
    const repos = new Set([scope.spec.repo]);
    const login = hooks.getContributorLogin();
    const name = scope.spec.repo.split('/')[1];
    if (login && isSafeRepoName(`${login}/${name}`)) repos.add(`${login}/${name}`);
    return repos;
  }

  // ---- shared proxy plumbing --------------------------------------------

  function pickHeaders(req, names) {
    const out = {};
    for (const name of names) {
      if (req.headers[name] !== undefined) out[name] = req.headers[name];
    }
    return out;
  }

  // scrubList is what every proxied response is scanned for: the
  // credentials this process holds — the task token, the model key, the
  // registration token and the task API token itself.
  function scrubList() {
    const list = [];
    const taskToken = hooks.getTaskToken();
    if (taskToken) list.push(taskToken);
    if (config.modelKey) list.push(config.modelKey);
    if (hooks.getRegistrationToken) {
      const registration = hooks.getRegistrationToken();
      if (registration) list.push(registration);
    }
    if (config.token) list.push(config.token);
    return list;
  }

  function bodyContainsSecret(buf) {
    for (const needle of scrubList()) {
      if (typeof needle === 'string' && needle.length >= 8 && buf.includes(needle)) return true;
    }
    return false;
  }

  // forward issues the upstream request and pipes the answer back through
  // the credential scrubber. onResponse (optional) sees the status, the
  // picked response headers and the buffered body first — used by the
  // GitHub PR bookkeeping — and its buffered path is scrubbed too.
  // Redirects are handed back to the client and never followed, so a
  // credential travels to one configured host only.
  function forward(upstream, req, res, opts, onResponse) {
    const transport = upstream.protocol === 'https:' ? https : http;
    const headers = { ...opts.headers, host: upstream.host };
    const out = transport.request(upstream, { method: opts.method, headers }, (up) => {
      const status = up.statusCode || 502;
      const respHeaders = {};
      for (const [name, value] of Object.entries(up.headers)) {
        if (['transfer-encoding', 'connection', 'keep-alive', 'content-length'].includes(name)) continue;
        respHeaders[name] = value;
      }
      if (onResponse) {
        const chunks = [];
        up.on('data', c => chunks.push(c));
        up.on('end', () => {
          const body = Buffer.concat(chunks);
          if (onResponse(status, respHeaders, body) === false) return;
          if (bodyContainsSecret(body)) {
            hooks.log('task broker: cutting a buffered response that contained a broker credential');
            return refuse(res, 502, 'response contained a broker credential; cut');
          }
          res.writeHead(status, respHeaders);
          res.end(body);
        });
        up.on('error', () => refuse(res, 502, 'upstream error'));
        return;
      }
      res.writeHead(status, respHeaders);
      up.pipe(secretScrubber(scrubList())).on('error', err => {
        hooks.log(`task broker: cutting a response: ${err.message}`);
        try { res.destroy(); } catch (_) { /* already gone */ }
      }).pipe(res);
      up.on('error', () => refuse(res, 502, 'upstream error'));
    });
    out.on('error', err => refuse(res, 502, `upstream error: ${err.message}`));
    if (opts.body) out.end(opts.body);
    else if (opts.head !== undefined) {
      // head + rest: the inspected prefix of a streamed body, then the rest.
      if (opts.head.length) out.write(opts.head);
      if (opts.rest) opts.rest.pipe(out);
      else out.end();
    } else if (req.method === 'POST' || req.method === 'PUT' || req.method === 'PATCH') req.pipe(out);
    else out.end();
  }

  // readBody buffers the whole request (bounded).
  function readBody(req, limit, then, res) {
    const chunks = [];
    let size = 0;
    let done = false;
    req.on('data', chunk => {
      if (done) return;
      size += chunk.length;
      if (size > limit) {
        done = true;
        refuse(res, 413, 'request body too large');
        try { req.destroy(); } catch (_) { /* already gone */ }
        return;
      }
      chunks.push(chunk);
    });
    req.on('end', () => { if (!done) { done = true; then(Buffer.concat(chunks)); } });
    req.on('error', () => { if (!done) { done = true; then(null); } });
  }

  // readBodyHead buffers only until `haveEnough(headBuffer)` returns true
  // (or the limit hits), then calls back with (head, restStream) — the
  // inspected prefix plus the still-streaming remainder. Used for the
  // receive-pack ref check, so a push's pack data never sits in memory.
  function readBodyHead(req, limit, haveEnough, then, res) {
    const chunks = [];
    let size = 0;
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      then(Buffer.concat(chunks), req);
    };
    req.on('data', chunk => {
      if (done) return;
      chunks.push(chunk);
      size += chunk.length;
      if (size > limit) {
        done = true;
        refuse(res, 413, 'push command block too large');
        try { req.destroy(); } catch (_) { /* already gone */ }
        return;
      }
      if (haveEnough(Buffer.concat(chunks))) finish();
    });
    req.on('end', finish);
    req.on('error', finish);
  }

  // ---- git smart HTTP ---------------------------------------------------

  function proxyGit(req, res, repo, rest) {
    const scope = currentTaskScope();
    if (!scope) return refuse(res, 409, 'no task in hand: the git routes serve the current task only');
    if (!allowedGitRepos(scope).has(repo)) return refuse(res, 403, `git access is scoped to the task's repository (${scope.spec.repo}), not ${repo}`);
    const url = new URL(req.url, 'http://localhost');
    const service = url.searchParams.get('service') || '';
    if (rest === 'info/refs') {
      if (req.method !== 'GET' || (service !== 'git-upload-pack' && service !== 'git-receive-pack')) {
        return refuse(res, 403, 'only git smart HTTP fetch and push are proxied');
      }
    } else if (rest !== 'git-upload-pack' && rest !== 'git-receive-pack') {
      return refuse(res, 403, 'only git smart HTTP fetch and push are proxied');
    }
    const token = hooks.getTaskToken();
    if (!token) return refuse(res, 503, 'no task GitHub token: refusing to forward unauthenticated');
    const branch = scope.spec.branch;
    if ((rest === 'git-receive-pack' || (rest === 'info/refs' && service === 'git-receive-pack')) && !branch) {
      return refuse(res, 403, 'push is not allowed for this task');
    }
    const headers = pickHeaders(req, ['user-agent', 'accept', 'accept-encoding', 'content-type', 'git-protocol', 'content-length']);
    // The credential the relay's helper has always sent for git-over-HTTPS.
    headers.authorization = 'Basic ' + Buffer.from(`x-access-token:${token}`).toString('base64');
    const upstream = new URL(`${config.gitUpstream || 'https://github.com'}/${repo}/${rest}${url.search}`);

    if (rest === 'git-upload-pack' && req.method === 'POST') {
      // Fetch negotiation: no validation, stream the body through.
      return forward(upstream, req, res, { method: req.method, headers });
    }
    if (rest === 'git-receive-pack' && req.method === 'POST') {
      // Push: read the ref command block (tiny), enforce the one branch,
      // then forward head + pack. The pack itself is never buffered.
      return readBodyHead(req, MAX_PUSH_HEAD_BYTES, head => {
        const commands = parseReceivePackCommands(head);
        return commands !== null;
      }, (head, restStream) => {
        const commands = parseReceivePackCommands(head);
        if (!commands || !commands.length) return refuse(res, 400, 'unreadable push command block');
        const bad = commands.find(c => c.ref !== `refs/heads/${branch}`);
        if (bad) return refuse(res, 403, `push is restricted to refs/heads/${branch}; refusing ${bad.ref}`);
        // Forward the inspected head — it may already hold bytes past the
        // flush-pkt, which are the start of the pack and belong to the
        // body — then the still-streaming remainder. The forwarded
        // content-length is the request's own, so head + rest is exact.
        forward(upstream, req, res, { method: req.method, headers, head, rest: restStream });
      }, res);
    }
    if (req.method === 'GET') return forward(upstream, req, res, { method: req.method, headers });
    refuse(res, 405, 'method not allowed');
  }

  // ---- GitHub REST ------------------------------------------------------

  function ghHeaders(req, token, body) {
    const headers = pickHeaders(req, ['accept', 'content-type', 'user-agent']);
    headers.accept = headers.accept || 'application/vnd.github+json';
    headers.authorization = `Bearer ${token}`;
    if (body) headers['content-length'] = String(body.length);
    return headers;
  }

  function proxyGitHub(req, res, subpath) {
    const scope = currentTaskScope();
    if (!scope) return refuse(res, 409, 'no task in hand: the GitHub routes serve the current task only');
    const parts = subpath.split('/').filter(Boolean);
    // Expected: repos/<owner>/<name>/...
    if (parts[0] !== 'repos' || parts.length < 3 || !isSafeRepoName(`${parts[1]}/${parts[2]}`)) {
      return refuse(res, 403, 'only /github/repos/<owner>/<name>/... is proxied');
    }
    const repo = `${parts[1]}/${parts[2]}`;
    if (!allowedGitRepos(scope).has(repo)) return refuse(res, 403, `GitHub access is scoped to the task's repository (${scope.spec.repo}), not ${repo}`);
    const rest = parts.slice(3); // e.g. ['pulls'] or ['pulls', '12']
    const token = hooks.getTaskToken();
    if (!token) return refuse(res, 503, 'no task GitHub token: refusing to forward unauthenticated');
    const url = new URL(req.url, 'http://localhost');

    if (req.method === 'GET' || req.method === 'HEAD') {
      const upstream = new URL(`${config.githubApiUpstream || 'https://api.github.com'}/${subpath}${url.search}`);
      return forward(upstream, req, res, { method: req.method, headers: ghHeaders(req, token) });
    }
    if (req.method !== 'POST' && req.method !== 'PATCH') {
      return refuse(res, 403, `GitHub ${req.method} is not on the task's write allowlist`);
    }
    // Writes: fork the task's repository, open a pull request from the
    // task's branch, or update a pull request this task opened. Nothing
    // else — no merges, no labels, no issues, no GraphQL.
    readBody(req, MAX_JSON_BODY_BYTES, (body) => {
      let payload = {};
      try { payload = body ? JSON.parse(body.toString('utf8')) : {}; } catch (e) {
        return refuse(res, 400, 'write bodies must be JSON');
      }
      const branch = scope.spec.branch;
      if (req.method === 'POST' && rest.length === 1 && rest[0] === 'forks') {
        // Fork creation: the fork-model contributor's prerequisite for
        // pushing the task's branch. Takes no body.
        if (Object.keys(payload).length) return refuse(res, 403, 'fork takes no body');
      } else if (req.method === 'POST' && rest.length === 1 && rest[0] === 'pulls') {
        if (!branch) return refuse(res, 403, 'pull requests are not allowed for this task');
        const head = String(payload.head || '');
        const login = hooks.getContributorLogin();
        if (head !== branch && head !== `${login}:${branch}`) {
          return refuse(res, 403, `pull request head is restricted to the task's branch ${branch}; refusing ${head}`);
        }
        if (typeof payload.base !== 'string' || !payload.base) {
          return refuse(res, 400, 'pull request body needs a base branch');
        }
      } else if (req.method === 'PATCH' && rest.length === 2 && rest[0] === 'pulls' && /^\d+$/.test(rest[1])) {
        const number = Number(rest[1]);
        if (!scope.openedPRs.has(number)) {
          return refuse(res, 403, 'only a pull request this task opened may be updated');
        }
      } else {
        return refuse(res, 403, `GitHub ${req.method} /${rest.join('/')} is not on the task's write allowlist`);
      }
      const upstream = new URL(`${config.githubApiUpstream || 'https://api.github.com'}/${subpath}${url.search}`);
      forward(upstream, req, res, { method: req.method, headers: ghHeaders(req, token, body), body }, (status, responseHeaders, respBody) => {
        // Remember PRs this task opened so the PATCH rule above allows
        // exactly them. Only for a successful POST .../pulls.
        if (req.method === 'POST' && rest[0] === 'pulls' && status >= 200 && status < 300) {
          try {
            const pr = JSON.parse(respBody.toString('utf8'));
            if (pr && Number.isFinite(pr.number)) scope.openedPRs.add(pr.number);
          } catch (e) { /* not JSON: nothing to record */ }
        }
      });
    }, res);
  }

  // ---- model ------------------------------------------------------------

  function proxyModel(req, res, subpath) {
    if (!MODEL_ALLOWED_PATHS.has(subpath)) {
      return refuse(res, 403, `model route ${subpath} is not on the allowlist`);
    }
    if (req.method !== 'POST' && !(req.method === 'GET' && subpath === '/v1/models')) {
      return refuse(res, 403, `model ${req.method} ${subpath} is not on the allowlist`);
    }
    if (!config.modelUpstream || !config.modelKey) {
      return refuse(res, 503, 'no model credential: refusing to forward unauthenticated');
    }
    const url = new URL(req.url, 'http://localhost');
    const upstream = new URL(config.modelUpstream + subpath + url.search);
    const headers = pickHeaders(req, ['content-type', 'accept', 'user-agent', 'anthropic-version', 'content-length']);
    // Replace whatever the client sent — placeholder key included — with
    // the real credential, mirroring the header style the client used so
    // both the Anthropic (x-api-key) and OpenAI (Bearer) shapes work.
    const authHeader = String(req.headers.authorization || '');
    const apiKeyHeader = req.headers['x-api-key'];
    if (/^Bearer /.test(authHeader)) headers.authorization = `Bearer ${config.modelKey}`;
    if (apiKeyHeader !== undefined) headers['x-api-key'] = config.modelKey;
    if (headers.authorization === undefined && headers['x-api-key'] === undefined) {
      headers.authorization = `Bearer ${config.modelKey}`;
    }
    forward(upstream, req, res, { method: req.method, headers });
  }

  // ---- task API ----------------------------------------------------------

  function handoffFor(entry, ctx) {
    // build() is the relay's thunk: it resolves the prompt against the
    // executor's workspace and returns {bin, args, input, env, cwd}. The
    // per-task HOME and TMPDIR are the executor's to prepare — the relay
    // never needs to know them.
    const built = entry.build(ctx);
    entry.executorCtx = ctx;
    return {
      task_id: entry.spec.taskId,
      task_gen: entry.spec.taskGen,
      repo: entry.spec.repo,
      number: entry.spec.number,
      branch: entry.spec.branch,
      bin: built.bin,
      args: built.args,
      input: built.input,
      env: built.env,
      cwd: built.cwd,
      timeout_ms: entry.spec.timeoutMs,
      startup_deadline_ms: entry.spec.startupDeadlineMs,
      max_output_bytes: entry.spec.maxOutputBytes,
    };
  }

  function handleTaskNext(req, res, url) {
    const workspace = String(url.searchParams.get('workspace') || '');
    if (!workspace.startsWith('/') || workspace.includes('..')) {
      return refuse(res, 400, 'task/next needs an absolute workspace path');
    }
    // The executor's own view of the broker URL: the CLI's model base URL
    // and the prompt's curl instructions must use an address the TASK side
    // can reach, which is not necessarily the relay's loopback view of its
    // own listener.
    const broker = String(url.searchParams.get('broker') || '');
    if (!/^https?:\/\/[^/]+/.test(broker)) {
      return refuse(res, 400, 'task/next needs the executor\'s broker base URL (http://host:port)');
    }
    const ctx = { workspace, broker: broker.replace(/\/+$/, '') };
    if (state.active && !state.active.result && !state.active.revoked) {
      // The executor already holds a task it has not reported on: hand it
      // back, so a restarted executor re-runs the task in hand rather
      // than waiting out the relay's timeout backstop.
      return sendJSON(res, 200, handoffFor(state.active, ctx));
    }
    // Skip entries revoked while queued (their onClose already ran).
    let queued = state.queue.shift();
    while (queued && (queued.revoked || queued.result)) queued = state.queue.shift();
    if (!queued) return res.writeHead(204).end();
    queued.startedAt = Date.now();
    state.active = queued;
    return sendJSON(res, 200, handoffFor(queued, ctx));
  }

  function handleResult(req, res, taskId) {
    const entry = state.active;
    if (!entry || entry.spec.taskId !== taskId) return refuse(res, 404, 'unknown task');
    if (entry.revoked) return refuse(res, 409, 'task was revoked; the result is discarded');
    if (entry.result) return refuse(res, 409, 'task already settled');
    readBody(req, MAX_JSON_BODY_BYTES, (body) => {
      let payload = {};
      try { payload = body ? JSON.parse(body.toString('utf8')) : {}; } catch (e) {
        return refuse(res, 400, 'result body must be JSON');
      }
      const output = typeof payload.output === 'string' ? payload.output : '';
      entry.result = {
        code: Number.isFinite(payload.code) ? payload.code : null,
        signal: typeof payload.signal === 'string' ? payload.signal : null,
        spawn_error: typeof payload.spawn_error === 'string' ? payload.spawn_error : null,
        timed_out: payload.timed_out === true,
        startup_timed_out: payload.startup_timed_out === true,
        output,
      };
      sendJSON(res, 200, { ok: true });
      if (entry.onClose) entry.onClose(entry.result);
    }, res);
  }

  function handleProgress(req, res, taskId) {
    const entry = state.active;
    if (!entry || entry.spec.taskId !== taskId) return refuse(res, 404, 'unknown task');
    if (entry.revoked) return refuse(res, 409, 'task was revoked: stop the CLI and discard the run');
    sendJSON(res, 200, { ok: true });
  }

  // ---- server ------------------------------------------------------------

  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    let path;
    try { path = decodeURIComponent(url.pathname); } catch (e) {
      return refuse(res, 400, 'unreadable path');
    }
    // Absolute-URI request targets and CONNECT never name a route here.
    if (req.method === 'CONNECT' || /^https?:\/\//i.test(req.url)) {
      return refuse(res, 403, 'this broker is a reverse proxy; CONNECT is refused');
    }
    if (req.headers.upgrade) return refuse(res, 403, 'connection upgrades are refused');
    if (path.includes('/../') || path.includes('/./') || /%(2e|2f|25)/i.test(url.pathname)) {
      return refuse(res, 403, 'encoded traversal is refused');
    }
    if (!authed(req)) {
      res.writeHead(401, { 'Content-Type': 'text/plain; charset=utf-8', 'WWW-Authenticate': 'Bearer' });
      return res.end('task broker: missing or invalid bearer');
    }
    if (path === '/task/next' && req.method === 'GET') return handleTaskNext(req, res, url);
    const m = /^\/task\/([^/]+)\/(progress|result)$/.exec(path);
    if (m) {
      if (m[2] === 'progress' && req.method === 'POST') return handleProgress(req, res, m[1]);
      if (m[2] === 'result' && req.method === 'POST') return handleResult(req, res, m[1]);
      return refuse(res, 405, 'method not allowed');
    }
    if (path === '/identity' && req.method === 'GET') {
      const identity = hooks.getIdentity();
      if (!identity) return refuse(res, 503, 'no identity available');
      return sendJSON(res, 200, identity);
    }
    if (path === '/knowledge' && req.method === 'GET') {
      const knowledge = hooks.getKnowledge();
      if (!knowledge) return refuse(res, 404, 'no knowledge export available');
      res.writeHead(200, { 'Content-Type': 'text/markdown; charset=utf-8' });
      return res.end(knowledge);
    }
    if (path.startsWith('/git/')) {
      const parts = path.slice('/git/'.length).split('/');
      if (parts.length < 2) return refuse(res, 403, 'git routes need /git/<owner>/<repo>/...');
      return proxyGit(req, res, `${parts[0]}/${parts[1]}`, parts.slice(2).join('/'));
    }
    if (path.startsWith('/github/')) return proxyGitHub(req, res, path.slice('/github/'.length));
    if (path.startsWith('/model/')) return proxyModel(req, res, path.slice('/model/'.length));
    refuse(res, 404, 'no such route');
  });

  state.server = server;

  return {
    server,
    // register queues a task hand-off. build(ctx) runs when the executor
    // asks for the task (the prompt and argv need the executor's paths).
    // onClose(result) runs once, when the executor reports the run's end
    // or the relay's kill backstop fires.
    register(spec, build, onClose) {
      const entry = { spec, build, onClose, openedPRs: new Set(), startedAt: 0, result: null, revoked: false, executorCtx: null };
      state.queue.push(entry);
      return {
        // kill: the relay's timeout/revoke backstop. The executor's next
        // progress post is answered 409 and it stops the CLI itself; the
        // run's end is reported through onClose exactly once either way.
        kill() {
          if (entry.result || entry.revoked) return;
          entry.revoked = true;
          const result = { code: null, signal: 'SIGKILL', spawn_error: null, timed_out: true, startup_timed_out: false, output: '' };
          entry.result = result;
          if (entry.onClose) entry.onClose(result);
        },
        settled: () => Boolean(entry.result),
      };
    },
    address: () => state.address,
    // ready() resolves once start() has; tests and the relay's wiring wait
    // on it instead of polling address().
    ready: () => state.startPromise || Promise.reject(new Error('the task broker was not started')),
    start(listenAddr) {
      state.startPromise = new Promise((resolve, reject) => {
        const { host, port } = splitListenAddr(listenAddr || config.addr);
        server.once('error', reject);
        server.listen(port, host || '127.0.0.1', () => {
          state.address = `http://127.0.0.1:${server.address().port}`;
          hooks.log(`task broker: listening on ${host}:${server.address().port} (executor hand-off: poll)`);
          resolve(state.address);
        });
      });
      return state.startPromise;
    },
    close() {
      return new Promise(resolve => { server.close(() => resolve()); });
    },
    _state: state,
  };
}

module.exports = {
  TASK_MODEL_KEY_PLACEHOLDER,
  EXECUTOR_FORBIDDEN_ENV,
  EXECUTOR_FORBIDDEN_HOME_FILES,
  TASK_SPLIT_BACKENDS,
  MODEL_ALLOWED_PATHS,
  parseTaskSplitConfig,
  assignedTaskBranch,
  isSafeRepoName,
  parseReceivePackCommands,
  secretScrubber,
  createTaskBroker,
};
