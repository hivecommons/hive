'use strict';

// Tests for bin/lib/contributor-task-split.js and
// bin/contributor-task-executor.js (hivecommons/hive#26330).
//
// The broker's allowlists are tested against FAKE upstreams (the git and
// GitHub upstream bases are injectable for exactly this), never the real
// hosts. The executor is run as a real child process against the real
// broker, with a fake coding CLI that dumps its own environment — that is
// the issue's acceptance test: "prove with a test that the CLI's
// environment and files hold none of the three credentials".

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('fs');
const net = require('net');
const os = require('os');
const path = require('path');
const http = require('http');
const { spawn } = require('child_process');

const {
  TASK_MODEL_KEY_PLACEHOLDER,
  parseTaskSplitConfig,
  assignedTaskBranch,
  parseReceivePackCommands,
  secretScrubber,
  createTaskBroker,
} = require('./contributor-task-split.js');

const EXECUTOR_PATH = path.join(__dirname, '..', 'contributor-task-executor.js');

// The three credentials of the threat model, as the test relay holds them.
const REGISTRATION_TOKEN = 'reg-token-0123456789abcdef';
const TASK_GH_TOKEN = 'gh-task-token-0123456789abcdef';
const MODEL_KEY = 'model-key-0123456789abcdef';
const API_TOKEN = 'api-token-0123456789abcdef';

function pktLine(line) {
  const payload = Buffer.from(line, 'utf8');
  // The pkt-line length prefix counts itself: 4 header bytes + payload.
  const total = payload.length + 4;
  return Buffer.concat([Buffer.from(total.toString(16).padStart(4, '0'), 'ascii'), payload]);
}

function receivePackBody(commands, capabilities = 'report-status') {
  const parts = commands.map((c, i) => pktLine(i === 0 ? `${c.old} ${c.new} ${c.ref}\0${capabilities}` : `${c.old} ${c.new} ${c.ref}`));
  parts.push(Buffer.from('0000'));
  parts.push(Buffer.from('PACK...')); // the pack data, never parsed
  return Buffer.concat(parts);
}

// fakeUpstream starts a recording HTTP server: every request's method,
// path, headers and body are appended to `seen`, and each request is
// answered from the next entry of `replies` (a live queue the test can
// push into at any time; the default answer is 200 {}).
function fakeUpstart(replies = []) {
  const seen = [];
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on('data', c => chunks.push(c));
    req.on('end', () => {
      seen.push({ method: req.method, url: req.url, headers: req.headers, body: Buffer.concat(chunks) });
      const reply = replies.shift() || { status: 200, body: '{}' };
      res.writeHead(reply.status, { 'Content-Type': 'application/json' });
      res.end(reply.body);
    });
  });
  return {
    seen,
    replies,
    start: () => new Promise(resolve => server.listen(0, '127.0.0.1', () => resolve(`http://127.0.0.1:${server.address().port}`))),
    close: () => new Promise(resolve => server.close(() => resolve())),
  };
}

// testBroker builds a started broker against fake upstreams.
async function testBroker() {
  const gitUpstream = await fakeUpstart();
  const githubApiUpstream = await fakeUpstart();
  const modelUpstream = await fakeUpstart();
  const gitBase = await gitUpstream.start();
  const apiBase = await githubApiUpstream.start();
  const modelBase = await modelUpstream.start();
  const broker = createTaskBroker({
    token: API_TOKEN,
    addr: '127.0.0.1:0',
    modelUpstream: modelBase,
    modelKey: MODEL_KEY,
    gitUpstream: gitBase,
    githubApiUpstream: apiBase,
  }, {
    getTaskToken: () => TASK_GH_TOKEN,
    getContributorLogin: () => 'clubanderson',
    getRegistrationToken: () => REGISTRATION_TOKEN,
    getIdentity: () => ({ name: 'clubanderson', email: '123+clubanderson@users.noreply.github.com' }),
    getKnowledge: () => '# knowledge export\n',
    log: () => {},
  });
  const address = await broker.start();
  return {
    broker, address,
    gitUpstream, githubApiUpstream, modelUpstream,
    close: async () => {
      await broker.close();
      await gitUpstream.close();
      await githubApiUpstream.close();
      await modelUpstream.close();
    },
  };
}

function brokerFetch(address, method, urlPath, body, token = API_TOKEN) {
  return new Promise((resolve, reject) => {
    const req = http.request(new URL(urlPath, address), {
      method,
      headers: {
        ...(token ? { authorization: `Bearer ${token}` } : {}),
        ...(body ? { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) } : {}),
      },
    }, res => {
      const chunks = [];
      res.on('data', c => chunks.push(c));
      // A cut response (the secret scrubber destroying the stream) can end
      // with 'aborted' instead of 'end'; resolve with what arrived.
      res.on('aborted', () => resolve({ status: res.statusCode || 0, body: Buffer.concat(chunks).toString('utf8') }));
      res.on('end', () => resolve({ status: res.statusCode, body: Buffer.concat(chunks).toString('utf8') }));
    });
    req.on('error', err => resolve({ status: 0, body: `transport: ${err.message}` }));
    if (body) req.end(body); else req.end();
  });
}

// registerTask is the shape the relay hands over: a spec, a build thunk and
// an onClose. Returns the recorded results.
function registerTask(t, taskId = 'task-one', repo = 'acme/widget') {
  const results = [];
  const handle = t.broker.register({
    taskId, taskGen: 1, repo, number: 5,
    branch: assignedTaskBranch(taskId),
    timeoutMs: 60000, startupDeadlineMs: 5000, maxOutputBytes: 1024 * 1024,
  }, ctx => ({
    bin: process.execPath,
    args: ['-e', 'process.exit(0)'],
    input: '',
    env: { PATH: process.env.PATH, HIVE_TASK_BROKER_TOKEN: API_TOKEN },
    cwd: `${ctx.workspace}/task-${taskId}`,
  }), result => results.push(result));
  return { results, handle };
}

// postGitBody posts a raw git-receive-pack body (the ref command block
// plus pack data) with the executor bearer.
function postGitBody(address, repo, body) {
  return new Promise((resolve, reject) => {
    const req = http.request(new URL(`/git/${repo}/git-receive-pack`, address), {
      method: 'POST',
      headers: {
        authorization: `Bearer ${API_TOKEN}`,
        'content-type': 'application/x-git-receive-pack-request',
        'content-length': body.length,
      },
    }, res => {
      const chunks = [];
      res.on('data', c => chunks.push(c));
      res.on('end', () => resolve({ status: res.statusCode, body: Buffer.concat(chunks).toString('utf8') }));
    });
    req.on('error', reject);
    req.end(body);
  });
}

// ---- config ---------------------------------------------------------------

test('parseTaskSplitConfig: off by default, and the opt-in demands its bearer', () => {
  const off = parseTaskSplitConfig({});
  assert.equal(off.enabled, false);
  assert.deepEqual(off.errors, []);

  const missing = parseTaskSplitConfig({ HIVE_RELAY_TASK_SPLIT: '1' });
  assert.equal(missing.enabled, true);
  assert.ok(missing.errors.some(e => e.includes('HIVE_RELAY_TASK_API_TOKEN')), 'names the missing variable');

  const on = parseTaskSplitConfig({ HIVE_RELAY_TASK_SPLIT: '1', HIVE_RELAY_TASK_API_TOKEN: 'x' });
  assert.equal(on.enabled, true);
  assert.deepEqual(on.errors, []);
  assert.equal(on.addr, '127.0.0.1:8379');
});

test('assignedTaskBranch reuses the forgejo branch shape', () => {
  assert.equal(assignedTaskBranch('abc/DEF-123'), 'hive-task/abc-DEF-123');
  assert.equal(assignedTaskBranch(''), '');
});

// ---- push ref parsing -----------------------------------------------------

test('parseReceivePackCommands reads the command block, caps and all', () => {
  const body = receivePackBody([{ old: 'a'.repeat(40), new: 'b'.repeat(40), ref: 'refs/heads/hive-task/task-one' }]);
  assert.deepEqual(parseReceivePackCommands(body),
    [{ old: 'a'.repeat(40), new: 'b'.repeat(40), ref: 'refs/heads/hive-task/task-one' }]);

  const two = receivePackBody([
    { old: '0'.repeat(40), new: '1'.repeat(40), ref: 'refs/heads/one' },
    { old: '2'.repeat(40), new: '3'.repeat(40), ref: 'refs/heads/two' },
  ]);
  assert.equal(parseReceivePackCommands(two).length, 2);

  // sha256 object ids
  const sha256 = receivePackBody([{ old: 'a'.repeat(64), new: 'b'.repeat(64), ref: 'refs/heads/x' }]);
  assert.equal(parseReceivePackCommands(sha256).length, 1);

  // a partial block (no flush yet) reads as null: keep reading
  assert.equal(parseReceivePackCommands(Buffer.from('001e')), null);
  // a signed push is refused outright
  const signed = receivePackBody([{ old: 'a'.repeat(40), new: 'b'.repeat(40), ref: 'refs/heads/x' }], 'push-cert=1');
  assert.equal(parseReceivePackCommands(signed), null);
});

// ---- secret scrubber ------------------------------------------------------

test('secretScrubber cuts a response that carries a credential, across chunk boundaries', async () => {
  const passThrough = secretScrubber([MODEL_KEY]);
  const chunks = [];
  passThrough.on('data', c => chunks.push(c));
  await new Promise(resolve => {
    passThrough.on('error', resolve);
    passThrough.on('end', resolve);
    passThrough.end('ordinary body');
  });
  assert.equal(Buffer.concat(chunks).toString('utf8'), 'ordinary body');

  const cutting = secretScrubber([MODEL_KEY]);
  const half = MODEL_KEY.slice(0, MODEL_KEY.length / 2);
  const rest = MODEL_KEY.slice(MODEL_KEY.length / 2);
  const failed = await new Promise(resolve => {
    cutting.on('error', () => resolve(true));
    cutting.on('end', () => resolve(false));
    cutting.write('prefix ');
    cutting.write(half);
    cutting.write(rest);
    cutting.end();
  });
  assert.equal(failed, true, 'a secret split across chunks must still cut the stream');
});

// ---- broker: auth and hand-off --------------------------------------------

test('the broker refuses unauthenticated requests, unknown routes and CONNECT', async () => {
  const t = await testBroker();
  try {
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379', null, null)).status, 401);
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379', null, 'wrong-token')).status, 401);
    assert.equal((await brokerFetch(t.address, 'GET', '/nope')).status, 404);
    // A workspace that is not absolute, or carries traversal, is refused.
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=relative&broker=http://127.0.0.1:8379')).status, 400);
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/../etc&broker=http://127.0.0.1:8379')).status, 400);
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w')).status, 400,
      'a poll without the executor\'s broker view is refused');

    // CONNECT never names a route: raw socket, exactly what a proxy client
    // would send.
    const connectStatus = await new Promise(resolve => {
      const sock = net.connect(new URL(t.address).port, '127.0.0.1', () => {
        sock.write('CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n');
      });
      let data = '';
      sock.on('data', c => { data += c.toString('utf8'); sock.destroy(); });
      sock.on('close', () => resolve(/^HTTP\/1\.[01] (\d+)/.exec(data) ? Number(/^HTTP\/1\.[01] (\d+)/.exec(data)[1]) : 0));
      sock.on('error', () => resolve(0));
    });
    assert.equal(connectStatus, 403, 'CONNECT must be refused');
  } finally { await t.close(); }
});

test('the poll hand-off: 204 when idle, the task when registered, redelivered until reported', async () => {
  const t = await testBroker();
  try {
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379')).status, 204);

    const { results } = registerTask(t);
    const first = await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379');
    assert.equal(first.status, 200);
    const handoff = JSON.parse(first.body);
    assert.equal(handoff.task_id, 'task-one');
    assert.equal(handoff.branch, 'hive-task/task-one');
    assert.equal(handoff.cwd, '/tmp/w/task-task-one');
    assert.ok(handoff.env && handoff.args, 'the hand-off carries the relay-built env and argv');

    // A second poll before the result redelivers the same task.
    assert.equal(JSON.parse((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379')).body).task_id, 'task-one');

    // Progress keeps the task alive; the result settles it exactly once.
    assert.equal((await brokerFetch(t.address, 'POST', '/task/task-one/progress', '{}')).status, 200);
    assert.equal((await brokerFetch(t.address, 'POST', '/task/task-one/result',
      JSON.stringify({ code: 0, output: 'PR https://github.com/acme/widget/pull/9\n' }))).status, 200);
    assert.equal((await brokerFetch(t.address, 'POST', '/task/task-one/result', JSON.stringify({ code: 0, output: '' }))).status, 409);
    assert.deepEqual(results, [{ code: 0, signal: null, spawn_error: null, timed_out: false, startup_timed_out: false, output: 'PR https://github.com/acme/widget/pull/9\n' }]);

    // Settled: the next poll is idle again, and the proxy routes have no
    // task scope left.
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379')).status, 204);
    assert.equal((await brokerFetch(t.address, 'GET', '/git/acme/widget/info/refs?service=git-upload-pack')).status, 409);
  } finally { await t.close(); }
});

test('the relay kill backstop settles the task without the executor', async () => {
  const t = await testBroker();
  try {
    const { results, handle } = registerTask(t);
    await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379');
    handle.kill();
    assert.equal(results.length, 1);
    assert.equal(results[0].signal, 'SIGKILL');
    assert.equal(results[0].timed_out, true);
    // A late result from a killed run is discarded, not double-settled.
    assert.equal((await brokerFetch(t.address, 'POST', '/task/task-one/result', JSON.stringify({ code: 0, output: '' }))).status, 409);
    // And the killed task is never handed out again.
    assert.equal((await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379')).status, 204);
  } finally { await t.close(); }
});

// ---- broker: git scoping ---------------------------------------------------

test('git routes: repo-scoped, task-token-bearing, fetch forwarded, push restricted to the task branch', async () => {
  const t = await testBroker();
  try {
    registerTask(t, 'task-one', 'acme/widget');
    await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379');

    // Another repository is refused before any upstream contact.
    const otherRepo = await brokerFetch(t.address, 'GET', '/git/other/repo/info/refs?service=git-upload-pack');
    assert.equal(otherRepo.status, 403);
    assert.ok(otherRepo.body.includes('acme/widget'), 'the refusal names the task repository');
    assert.equal(t.gitUpstream.seen.length, 0, 'a refused repo must not reach the upstream');

    // The contributor's fork of the task repo is allowed (fork-model push).
    assert.equal((await brokerFetch(t.address, 'GET', '/git/clubanderson/widget/info/refs?service=git-upload-pack')).status, 200);
    assert.equal(t.gitUpstream.seen.length, 1);
    assert.equal(t.gitUpstream.seen[0].url, '/clubanderson/widget/info/refs?service=git-upload-pack');
    assert.equal(t.gitUpstream.seen[0].headers.authorization,
      'Basic ' + Buffer.from(`x-access-token:${TASK_GH_TOKEN}`).toString('base64'),
      'the git proxy injects the task token the relay holds');

    // Dumb protocol and archives are refused.
    assert.equal((await brokerFetch(t.address, 'GET', '/git/acme/widget/objects/info/packs')).status, 403);

    // A push to the task's branch is forwarded with the pack data intact.
    const good = receivePackBody([{ old: '0'.repeat(40), new: '1'.repeat(40), ref: 'refs/heads/hive-task/task-one' }]);
    const push = await postGitBody(t.address, 'acme/widget', good);
    assert.equal(push.status, 200);
    assert.equal(t.gitUpstream.seen.length, 2);
    assert.ok(t.gitUpstream.seen[1].body.includes('PACK...'), 'the pack data is forwarded');

    // A push to any other ref — the default branch, a tag, a sibling
    // branch — is refused before the upstream sees it.
    const before = t.gitUpstream.seen.length;
    for (const ref of ['refs/heads/main', 'refs/tags/v1', 'refs/heads/hive-task/other-task']) {
      const bad = receivePackBody([{ old: '0'.repeat(40), new: '1'.repeat(40), ref }]);
      const refused = await postGitBody(t.address, 'acme/widget', bad);
      assert.equal(refused.status, 403, `${ref} must be refused`);
      assert.ok(refused.body.includes('hive-task/task-one'), 'the refusal names the allowed branch');
    }
    assert.equal(t.gitUpstream.seen.length, before, 'no refused push reached the upstream');
  } finally { await t.close(); }
});

// ---- broker: GitHub REST allowlist -----------------------------------------

test('GitHub REST: reads for the task repo, PR open restricted to the task branch, PATCH only own PRs', async () => {
  const t = await testBroker();
  try {
    registerTask(t, 'task-one', 'acme/widget');
    await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379');

    // Read: allowed for the task repo (and the fork), forwarded with the
    // task token; another repo is refused.
    assert.equal((await brokerFetch(t.address, 'GET', '/github/repos/acme/widget/pulls?state=open')).status, 200);
    assert.equal(t.githubApiUpstream.seen[0].url, '/repos/acme/widget/pulls?state=open');
    assert.equal(t.githubApiUpstream.seen[0].headers.authorization, `Bearer ${TASK_GH_TOKEN}`);
    assert.equal((await brokerFetch(t.address, 'GET', '/github/repos/other/repo/pulls')).status, 403);
    // No GraphQL, no /user, no deletes.
    assert.equal((await brokerFetch(t.address, 'POST', '/github/graphql', '{}')).status, 403);
    assert.equal((await brokerFetch(t.address, 'GET', '/github/user')).status, 403);
    assert.equal((await brokerFetch(t.address, 'DELETE', '/github/repos/acme/widget/pulls/9')).status, 403);

    // Fork creation: allowed for the task repo, with no body.
    assert.equal((await brokerFetch(t.address, 'POST', '/github/repos/acme/widget/forks', '{}')).status, 403);
    assert.equal((await brokerFetch(t.address, 'POST', '/github/repos/acme/widget/forks', '')).status, 200);

    // PR open: head must be the task branch (bare, or login-qualified for
    // the fork model); base must be named.
    assert.equal((await brokerFetch(t.address, 'POST', '/github/repos/acme/widget/pulls',
      JSON.stringify({ title: 't', head: 'main', base: 'main' }))).status, 403);
    assert.equal((await brokerFetch(t.address, 'POST', '/github/repos/acme/widget/pulls',
      JSON.stringify({ title: 't', head: 'hive-task/task-one' }))).status, 400);
    assert.equal((await brokerFetch(t.address, 'POST', '/github/repos/acme/widget/pulls',
      JSON.stringify({ title: 't', head: 'hive-task/task-one', base: 'main' }))).status, 200);
    assert.equal((await brokerFetch(t.address, 'POST', '/github/repos/acme/widget/pulls',
      JSON.stringify({ title: 't', head: 'clubanderson:hive-task/task-one', base: 'main' }))).status, 200);

    // PATCH: only a PR this task opened. The next fake reply carries the
    // created PR's number.
    t.githubApiUpstream.replies.push({ status: 201, body: '{"number":42,"html_url":"https://github.com/acme/widget/pull/42"}' });
    assert.equal((await brokerFetch(t.address, 'POST', '/github/repos/acme/widget/pulls',
      JSON.stringify({ title: 't', head: 'hive-task/task-one', base: 'main' }))).status, 201);
    assert.equal((await brokerFetch(t.address, 'PATCH', '/github/repos/acme/widget/pulls/42',
      JSON.stringify({ title: 't2' }))).status, 200);
    assert.equal((await brokerFetch(t.address, 'PATCH', '/github/repos/acme/widget/pulls/7',
      JSON.stringify({ title: 't2' }))).status, 403);
  } finally { await t.close(); }
});

// ---- broker: model ----------------------------------------------------------

test('model routes: allowlisted paths only, placeholder replaced by the real key, leaks cut', async () => {
  const t = await testBroker();
  try {
    registerTask(t);
    await brokerFetch(t.address, 'GET', '/task/next?workspace=/tmp/w&broker=http://127.0.0.1:8379');

    assert.equal((await brokerFetch(t.address, 'POST', '/model/v1/organizations', '{}')).status, 403);
    assert.equal((await brokerFetch(t.address, 'GET', '/model/v1/organizations')).status, 403);

    // The real key replaces whatever the client sent — Bearer style.
    assert.equal((await brokerFetch(t.address, 'POST', '/model/v1/messages',
      JSON.stringify({ model: 'x', messages: [] }))).status, 200);
    assert.equal(t.modelUpstream.seen[0].url, '/v1/messages');
    assert.equal(t.modelUpstream.seen[0].headers.authorization, `Bearer ${MODEL_KEY}`);

    // x-api-key style (the Anthropic clients), with the query preserved.
    const xApiKey = await new Promise((resolve, reject) => {
      const req = http.request(new URL('/model/v1/messages?beta=true', t.address), {
        method: 'POST',
        headers: {
          authorization: `Bearer ${API_TOKEN}`,
          'x-api-key': TASK_MODEL_KEY_PLACEHOLDER,
          'content-type': 'application/json',
        },
      }, res => {
        res.resume();
        res.on('end', () => resolve(res.statusCode));
      });
      req.on('error', reject);
      req.end('{}');
    });
    assert.equal(xApiKey, 200);
    assert.equal(t.modelUpstream.seen[1].url, '/v1/messages?beta=true');
    assert.equal(t.modelUpstream.seen[1].headers['x-api-key'], MODEL_KEY, 'the x-api-key style is replaced too');

    // GET /v1/models is allowed.
    assert.equal((await brokerFetch(t.address, 'GET', '/model/v1/models')).status, 200);
  } finally { await t.close(); }

  // A response that echoes the real key is cut before it reaches the task
  // side: dedicated leaking upstream, dedicated broker.
  const leakServer = http.createServer((_req, res) => {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ echo: MODEL_KEY }));
  });
  await new Promise(resolve => leakServer.listen(0, '127.0.0.1', resolve));
  const broker = createTaskBroker({
    token: API_TOKEN, addr: '127.0.0.1:0',
    modelUpstream: `http://127.0.0.1:${leakServer.address().port}`, modelKey: MODEL_KEY,
  }, {
    getTaskToken: () => TASK_GH_TOKEN,
    getContributorLogin: () => 'x',
    getIdentity: () => null,
    getKnowledge: () => '',
    log: () => {},
  });
  const address = await broker.start();
  try {
    const leaked = await brokerFetch(address, 'POST', '/model/v1/messages', '{}');
    assert.ok(!leaked.body.includes(MODEL_KEY), 'the real key must not reach the task side');
    assert.ok(leaked.status === 0 || leaked.status === 502 || leaked.body === '',
      `a cut response, not a delivered one (status ${leaked.status})`);
  } finally {
    await broker.close();
    await new Promise(resolve => leakServer.close(() => resolve()));
  }
});

// ---- executor end to end: the issue's acceptance test ----------------------

// fakeCli dumps its environment to the file named by argv[2] and prints a
// PR URL — exactly the shape a real coding CLI's output leaves for the
// relay's PR scan.
const FAKE_CLI = `
'use strict';
const fs = require('fs');
fs.writeFileSync(process.argv[2], JSON.stringify(process.env));
console.log('opened PR https://github.com/acme/widget/pull/9');
`;

test('the executor runs the CLI with none of the three credentials in its environment or files', async () => {
  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-task-split-'));
  const t = await testBroker();
  let killExecutor = () => {};
  try {
    const cliPath = path.join(scratch, 'fake-cli.js');
    fs.writeFileSync(cliPath, FAKE_CLI);
    const envDump = path.join(scratch, 'cli-env.json');

    const results = [];
    t.broker.register({
      taskId: 'e2e-one', taskGen: 1, repo: 'acme/widget', number: 5,
      branch: assignedTaskBranch('e2e-one'),
      timeoutMs: 30000, startupDeadlineMs: 10000, maxOutputBytes: 65536,
    }, ctx => ({
      bin: process.execPath,
      args: [cliPath, envDump],
      input: '',
      env: {
        PATH: process.env.PATH,
        HIVE_TASK_BROKER_URL: t.address,
        HIVE_TASK_BROKER_TOKEN: API_TOKEN,
        HIVE_TASK_BACKEND: 'litellm',
        ANTHROPIC_BASE_URL: `${t.address}/model`,
        ANTHROPIC_API_KEY: TASK_MODEL_KEY_PLACEHOLDER,
      },
      cwd: `${ctx.workspace}/task-e2e-one`,
    }), result => results.push(result));

    const workspace = path.join(scratch, 'workspace');
    const executor = spawn(process.execPath, [EXECUTOR_PATH], {
      env: {
        PATH: process.env.PATH,
        HOME: path.join(scratch, 'executor-home'),
        HIVE_TASK_BROKER_URL: t.address,
        HIVE_TASK_BROKER_TOKEN: API_TOKEN,
        HIVE_TASK_WORKSPACE: workspace,
        HIVE_TASK_POLL_MS: '200',
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let executorOutput = '';
    executor.stdout.on('data', c => { executorOutput += c; });
    executor.stderr.on('data', c => { executorOutput += c; });
    killExecutor = () => { try { executor.kill('SIGKILL'); } catch (_) { /* already gone */ } };

    // The executor polls, runs, reports; the result reaches onClose.
    const deadline = Date.now() + 20000;
    while (!results.length && Date.now() < deadline) {
      await new Promise(r => setTimeout(r, 100));
    }
    assert.equal(results.length, 1, `the run must settle exactly once; executor said: ${executorOutput}`);
    assert.equal(results[0].code, 0);
    assert.ok(results[0].output.includes('https://github.com/acme/widget/pull/9'),
      'the captured output carries what the relay scans for PR URLs');
    killExecutor();

    // THE assertion the issue asks for: the CLI's environment holds none of
    // the three credentials (and no GitHub token variable at all).
    const cliEnv = JSON.parse(fs.readFileSync(envDump, 'utf8'));
    for (const name of ['GH_TOKEN', 'GITHUB_TOKEN', 'HIVE_REGISTRATION_TOKEN', 'HIVE_LITELLM_API_KEY', 'AGENT_ROUTER_USAGE_KEY']) {
      assert.equal(cliEnv[name], undefined, `the CLI environment must not carry ${name}`);
    }
    assert.equal(cliEnv.ANTHROPIC_API_KEY, TASK_MODEL_KEY_PLACEHOLDER,
      'the model key the CLI sees is the placeholder, never the real one');
    const envBlob = JSON.stringify(cliEnv);
    for (const secret of [REGISTRATION_TOKEN, TASK_GH_TOKEN, MODEL_KEY]) {
      assert.ok(!envBlob.includes(secret), 'a credential of the threat model reached the CLI environment');
    }
    // The hand-off env is what the relay built (model via the broker, with
    // the placeholder key), plus the executor's per-task HOME/TMPDIR.
    assert.equal(cliEnv.HIVE_TASK_BROKER_TOKEN, API_TOKEN, 'the task API capability is the one non-credential it holds');
    assert.ok(cliEnv.HOME.startsWith(workspace), 'HOME is the per-task scratch directory');
    assert.ok(cliEnv.TMPDIR.startsWith(workspace), 'TMPDIR is the per-task scratch directory');

    // ...and the CLI's files: walk the task directory; the only secret-ish
    // string allowed is the task API bearer inside .gitconfig (the git
    // rewrite), never one of the three credentials.
    const taskDir = path.join(workspace, 'task-e2e-one');
    assert.ok(fs.existsSync(taskDir), 'the task directory exists under the advertised workspace');
    const forbidden = [REGISTRATION_TOKEN, TASK_GH_TOKEN, MODEL_KEY];
    const walk = dir => {
      for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
        const p = path.join(dir, entry.name);
        if (entry.isDirectory()) { walk(p); continue; }
        const content = fs.readFileSync(p, 'utf8');
        for (const secret of forbidden) {
          assert.ok(!content.includes(secret), `${p} holds a credential of the threat model`);
        }
      }
    };
    walk(taskDir);
    const gitconfig = fs.readFileSync(path.join(taskDir, 'home', '.gitconfig'), 'utf8');
    assert.ok(gitconfig.includes('insteadOf = https://github.com/'), 'git is rewritten to the broker');
    assert.ok(gitconfig.includes(`hive-task:${API_TOKEN}@`), 'the rewrite carries the task API bearer');
    assert.ok(!gitconfig.includes('credential.helper'), 'no credential helper is configured on the task side');
    // The knowledge export is served to the task side under the backend's
    // context filename.
    assert.ok(fs.existsSync(path.join(taskDir, 'CLAUDE.md')), 'the knowledge export is installed as CLAUDE.md');
  } finally {
    killExecutor();
    await t.close();
    fs.rmSync(scratch, { recursive: true, force: true });
  }
});

test('the executor refuses to start when a credential is already in its environment', async () => {
  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-task-split-'));
  try {
    const executor = spawn(process.execPath, [EXECUTOR_PATH], {
      env: {
        PATH: process.env.PATH,
        HOME: path.join(scratch, 'home'),
        GH_TOKEN: 'leaked-personal-token',
        HIVE_TASK_BROKER_URL: 'http://127.0.0.1:1',
        HIVE_TASK_BROKER_TOKEN: 'x',
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let err = '';
    executor.stderr.on('data', c => { err += c; });
    const code = await new Promise(resolve => executor.on('close', resolve));
    assert.equal(code, 78, 'a credential in the task pod is a refusal to start, not a degraded mode');
    assert.ok(err.includes('GH_TOKEN'), 'the refusal names the variable');
    assert.ok(!err.includes('leaked-personal-token'), 'the refusal never prints the value');
  } finally {
    fs.rmSync(scratch, { recursive: true, force: true });
  }
});
