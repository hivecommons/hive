'use strict';

// Tests for the task-pod half of the brokered contributor relay
// (hivecommons/hive#26330): bin/clanker-relay-task.js and its wrapper
// bin/clanker-relay-task.sh.
//
// The suite answers four questions:
//   1. does the runner claim a task, run the CLI the relay built, enforce the
//      deadlines only it can enforce, and report the exit back?
//   2. does a cancelled task stop its CLI (the relay's revoke reaching a pod
//      it cannot signal)?
//   3. does the WRAPPER refuse to start when the pod holds a credential, and
//      point every client at the broker when it does not?
//   4. does a process started by the wrapper hold any credential in its
//      environment or its files? (The property the whole split exists for.)
//
// Every credential here is an obvious fake.

const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { test, after } = require('node:test');

const BIN = path.join(__dirname, '..');
const RUNNER = path.join(BIN, 'clanker-relay-task.js');
const WRAPPER = path.join(BIN, 'clanker-relay-task.sh');
const SHELL_TIMEOUT_MS = 60000;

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
      resolve(`http://127.0.0.1:${server.address().port}`);
    });
  });
}

// fakeBroker stands in for the credential broker's /relay routes. `state`
// holds the bundle the next claim returns (or null for "nothing right now")
// and records every result posted. `state.resultReplies` is an optional queue
// of {status, body} answers drained before the result route's default 200,
// for scripting a refused delivery (e.g. the relay's 413).
async function fakeBroker() {
  const state = { bundle: null, claims: [], results: [], resultReplies: [], statusQueries: [], status: { cancelled: false } };
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => {
      const body = Buffer.concat(chunks).toString('utf8');
      if (req.method === 'POST' && req.url === '/relay/task/claim') {
        state.claims.push(body);
        if (state.bundle) {
          // A task is handed out once, as the relay's own task API hands it:
          // a pod that asks again gets nothing until the next task is set.
          const out = JSON.stringify(state.bundle);
          state.bundle = null;
          res.writeHead(200, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(out) });
          res.end(out);
        } else {
          res.writeHead(204);
          res.end();
        }
        return;
      }
      if (req.method === 'POST' && req.url === '/relay/task/result') {
        state.results.push(JSON.parse(body));
        const reply = state.resultReplies.length > 0
          ? state.resultReplies.shift()
          : { status: 200, body: { ok: true } };
        const out = JSON.stringify(reply.body);
        res.writeHead(reply.status, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(out) });
        res.end(out);
        return;
      }
      if (req.method === 'GET' && req.url.startsWith('/relay/task/status')) {
        state.statusQueries.push(req.url);
        const out = JSON.stringify({ cancelled: state.status.cancelled });
        res.writeHead(200, { 'content-type': 'application/json', 'content-length': out.length });
        res.end(out);
        return;
      }
      res.writeHead(404);
      res.end();
    });
  });
  const url = await listen(server);
  return { url, state };
}

// startRunner spawns the runner (or its wrapper) with a clean, credential-free
// environment, as a task pod's ConfigMap would give it.
function startRunner(cmd, args, env) {
  const child = spawn(cmd, args, { env, stdio: ['ignore', 'pipe', 'pipe'] });
  let out = '';
  child.stdout.on('data', (c) => { out += c.toString('utf8'); });
  child.stderr.on('data', (c) => { out += c.toString('utf8'); });
  const done = new Promise((resolve) => child.on('exit', (status) => resolve({ status, output: out })));
  return { child, done, output: () => out };
}

function runnerEnv(brokerUrl, dir, extra = {}) {
  return {
    PATH: process.env.PATH,
    HOME: path.join(dir, 'home'),
    HIVE_CLANKER_BROKER_URL: brokerUrl,
    HIVE_WORKSPACE_DIR: path.join(dir, 'workspace'),
    HIVE_HEADLESS_STATUS_FILE: path.join(dir, 'task-status.json'),
    HIVE_CLANKER_TASK_POLL_MS: '100',
    HIVE_CLANKER_TASK_CANCEL_POLL_MS: '100',
    HIVE_RELAY_MAX_OUTPUT_BYTES: String(1024 * 1024),
    AGENT_BACKEND: 'claude',
    ...extra,
  };
}

async function waitFor(predicate, what, timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const value = predicate();
    if (value) return value;
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`);
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
}

const mkBundle = (over = {}) => Object.assign({
  type: 'task',
  task_id: 'task-1',
  task_gen: 7,
  kind: 'issue',
  repo: '',
  number: 5,
  title: 'a task',
  prompt: 'do the thing',
  command: { bin: '/bin/sh', args: ['-c', 'echo task-ran; echo HIVE_VERDICT: complete — it ran'] },
  stdin: '',
  timeout_ms: 30000,
  startup_deadline_ms: null,
  max_output_bytes: 1024 * 1024,
  env: {},
  knowledge: '',
}, over);

function tmpDir(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix));
}

test('the runner claims a task, runs the relay\'s command and reports the exit', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-run-');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    broker.state.bundle = mkBundle();
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.task_id, 'task-1');
    assert.equal(result.task_gen, 7);
    assert.equal(result.code, 0);
    assert.equal(result.timed_out, false);
    assert.ok(result.output.includes('task-ran'), `the CLI output was not reported: ${result.output}`);
    assert.ok(result.output.includes('HIVE_VERDICT: complete'), 'the verdict line was not reported');
    assert.ok(JSON.parse(broker.state.claims[0]).worker.startsWith('task-pod-'), 'the claim named no worker');
    // A second claim after the report: the loop keeps serving.
    broker.state.bundle = mkBundle({ task_id: 'task-2' });
    await waitFor(() => broker.state.results[1], 'the second result POST');
    assert.equal(broker.state.results[1].task_id, 'task-2');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('the runner honours the bundle output cap and fits the ESCAPED body under the relay\'s read limit', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-cap-');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    const cap = 200 * 1024;
    // ESC escapes to \u001b (6 bytes): a full capture would be ~1.2MB on the wire.
    broker.state.bundle = mkBundle({
      max_output_bytes: cap,
      command: { bin: 'node', args: ['-e', "process.stdout.write('\\x1b'.repeat(400*1024))"] },
    });
    const result = await waitFor(() => broker.state.results[0], 'the capped result');
    assert.equal(result.code, 0);
    assert.ok(Buffer.byteLength(JSON.stringify(result)) <= cap + 512 * 1024 + 4096, 'the result body exceeds the relay read limit');
    assert.ok(result.output.includes('\x1b'), 'some output must survive the trim');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a 413 from the relay re-fits the result body and resends it smaller', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-413-');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    // The relay's read limit shrank after the claim (a restart with a smaller
    // output cap): the first result POST is refused as oversize and names the
    // limit to fit under. The runner must shrink the body and resend it, not
    // re-POST the identical bytes until its retries run out and the task dies
    // the slow way on the relay's watchdog (hivecommons/hive#26382 review).
    const limit = 64 * 1024;
    broker.state.resultReplies.push({ status: 413, body: { error: 'result body too large', limit_bytes: limit } });
    broker.state.bundle = mkBundle({
      max_output_bytes: 1024 * 1024,
      // Big enough that the pre-fitted body (budget: cap + 512KiB) is well
      // over the shrunken limit the relay names.
      command: { bin: 'node', args: ['-e', "process.stdout.write('x'.repeat(300 * 1024))"] },
    });
    await waitFor(() => broker.state.results.length >= 2, 'the refitted result resend');
    const [first, second] = broker.state.results;
    assert.ok(Buffer.byteLength(JSON.stringify(first)) > limit,
      `the first body (${Buffer.byteLength(JSON.stringify(first))} bytes) must exceed the named limit to exercise the path`);
    assert.ok(Buffer.byteLength(JSON.stringify(second)) <= limit,
      `the resent body (${Buffer.byteLength(JSON.stringify(second))} bytes) must fit the named limit`);
    assert.ok(String(second.output).includes("trimmed to fit the relay's result limit"),
      'the resend must carry refitted, trimmed output');
    // The refitted body was ACCEPTED: no further result POST follows (the
    // runner does not burn its retries re-POSTing an oversize body). The
    // settle also proves the run completed rather than stalling in report().
    await new Promise(r => setTimeout(r, 500));
    assert.equal(broker.state.results.length, 2,
      `exactly two result POSTs were expected (oversize + refit), got ${broker.state.results.length}`);
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('the runner enforces the CLI deadline the relay handed it, and reports the timeout', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-timeout-');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    broker.state.bundle = mkBundle({ command: { bin: '/bin/sh', args: ['-c', 'echo starting; sleep 60'] }, timeout_ms: 400 });
    const result = await waitFor(() => broker.state.results[0], 'the timeout result');
    assert.equal(result.timed_out, true);
    assert.notEqual(result.code, 0);
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a cancelled task stops its CLI: the runner kills the child when the relay ends the task', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-cancel-');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    broker.state.bundle = mkBundle({ command: { bin: '/bin/sh', args: ['-c', 'echo starting; sleep 60'] }, timeout_ms: 60000 });
    await waitFor(() => broker.state.claims.length > 0, 'the claim');
    broker.state.status.cancelled = true;
    const result = await waitFor(() => broker.state.results[0], 'the cancelled result', 15000);
    assert.equal(result.timed_out, false);
    assert.ok(result.signal === 'SIGTERM' || result.signal === 'SIGKILL', `unexpected signal ${result.signal}`);
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('the cancel poll names the task\'s gen, so a re-dispatched task_id cannot keep an old pod running', async () => {
  // The relay compares the gen on the status route (hivecommons/hive#26382
  // review): a hub that revokes a task and re-dispatches the SAME task_id
  // with a new gen inside this pod's poll window must be able to tell the
  // old pod from the new one. The poll therefore carries the same id+gen
  // pair the result POST always has.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-cancel-gen-');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    broker.state.bundle = mkBundle({ command: { bin: '/bin/sh', args: ['-c', 'echo starting; sleep 60'] }, timeout_ms: 60000 });
    await waitFor(() => broker.state.claims.length > 0, 'the claim');
    const polled = await waitFor(() => broker.state.statusQueries.find(q => q.includes('task_gen=')) || null,
      'a status poll carrying the task gen', 15000);
    assert.ok(polled.includes('task_id=task-1'), `the poll must name the task id, got ${polled}`);
    assert.ok(polled.includes('task_gen=7'), `the poll must name the claimed gen (7), got ${polled}`);
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('the wrapper refuses to start a task pod that holds a credential (fail closed)', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-poison-');
  fs.mkdirSync(path.join(dir, 'home'), { recursive: true });
  const env = runnerEnv(broker.url, dir, { GH_TOKEN: 'FAKE-GH-TOKEN-must-not-be-here' });
  const res = spawnSync('bash', [WRAPPER], { env, encoding: 'utf8', timeout: SHELL_TIMEOUT_MS });
  fs.rmSync(dir, { recursive: true, force: true });
  assert.notEqual(res.status, 0, 'the wrapper started a task pod holding a GitHub token');
  assert.ok(res.stderr.includes('GH_TOKEN'), `the refusal must name the variable: ${res.stderr}`);
  assert.equal(broker.state.claims.length, 0, 'a refused pod must not claim work');
});

// THE boundary test: the property the whole split exists for. A process
// started by the wrapper (the runner, and the CLI it starts per task) must
// hold none of the three credentials — in its environment or its files — and
// every client must point at the broker.
test('a process started by the wrapper holds no credential, and reaches everything through the broker', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-boundary-');
  fs.mkdirSync(path.join(dir, 'home'), { recursive: true });
  // The bundle's command is the probe: it dumps the child's whole environment
  // and the files in its HOME, exactly what model-written code could read.
  const probe = [
    'env',
    'ls -la "$HOME"',
    'for f in .git-credentials .git-credential-hive .netrc .claude/.credentials.json .config/hive/gh-auth.env .config/gh/hosts.yml; do',
    '  [ -e "$HOME/$f" ] && echo "FOUND $f"',
    'done',
    // The probe's own exit status must be 0: a missing file is the finding,
    // not a failure.
    'exit 0',
  ].join('\n');
  broker.state.bundle = mkBundle({
    command: { bin: '/bin/sh', args: ['-c', probe] },
    knowledge: '# Agent Knowledge\nnot a credential\n',
  });
  const runner = startRunner('bash', [WRAPPER], runnerEnv(broker.url, dir));
  try {
    const result = await waitFor(() => broker.state.results[0], 'the probe result');
    assert.equal(result.code, 0, `the probe failed: ${result.output}`);
    const env = result.output;
    // None of the three credentials, by name or by value.
    for (const name of ['GH_TOKEN=', 'GITHUB_TOKEN=', 'HIVE_REGISTRATION_TOKEN=', 'HIVE_LITELLM_API_KEY=', 'HIVE_BROKER_HIVE_TOKEN=', 'HIVE_BROKER_GITHUB_TOKEN=', 'HIVE_BROKER_MODEL_KEY=']) {
      assert.ok(!env.includes(name), `the task pod's environment holds ${name}`);
    }
    assert.ok(!env.includes('FAKE-'), 'a credential value reached the task pod');
    assert.ok(!env.includes('FOUND '), `a credential file exists in the task pod's HOME: ${env}`);
    // Every client points at the broker; there is no direct path to try.
    assert.ok(env.includes(`ANTHROPIC_BASE_URL=${broker.url}/model`), 'the model endpoint is not the broker');
    assert.ok(env.includes(`HIVE_CLANKER_GITHUB_API=${broker.url}/github`), 'the GitHub API route is not the broker');
    assert.ok(!env.includes('HIVE_URL='), 'a task pod must not carry a hive URL (the relay-role broker serves no hive routes)');
    assert.ok(env.includes('CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1'), 'telemetry is not disabled');
    // The model key placeholder is not a secret: the broker replaces it.
    assert.ok(env.includes('ANTHROPIC_AUTH_TOKEN=brokered-no-credential'), 'the model placeholder is wrong');
    // The knowledge export the relay sent is where the CLI reads it, and is
    // not a credential.
    assert.ok(fs.readFileSync(path.join(dir, 'home', 'agent.md'), 'utf8').includes('not a credential'), 'the knowledge text was not written');
    assert.ok(fs.existsSync(path.join(dir, 'home', 'CLAUDE.md')), 'the backend knowledge link was not made');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('boundedCapture keeps the tail, and the bundle validation refuses malformed claims', () => {
  const { boundedCapture, validBundle, repoCheckoutDir } = require('../clanker-relay-task.js');
  const cap = boundedCapture(16);
  cap.append(Buffer.from('0123456789'));
  cap.append(Buffer.from('abcdef'));
  assert.equal(cap.text(), '0123456789abcdef');
  assert.equal(cap.truncated(), false);
  const small = boundedCapture(4);
  small.append(Buffer.from('0123456789'));
  assert.equal(small.text(), '6789');
  assert.equal(small.truncated(), true);

  assert.equal(validBundle(mkBundle()), true);
  assert.equal(validBundle(null), false);
  assert.equal(validBundle({}), false);
  assert.equal(validBundle(mkBundle({ command: { bin: 'x', args: 'not-an-array' } })), false);
  assert.equal(validBundle(mkBundle({ timeout_ms: 0 })), false);

  const checkout = repoCheckoutDir('acme/widget');
  assert.ok(checkout.endsWith(path.join('acme', 'widget')), `unexpected checkout path ${checkout}`);
  assert.equal(repoCheckoutDir('../climb'), '');
  assert.equal(repoCheckoutDir('nodir'), '');
  assert.equal(repoCheckoutDir('a/b/c'), '');
});

// The task pod's egress is the broker and cluster DNS only, and the broker
// serves no package route: a repository's declared toolchain (.hive/tools)
// cannot be installed there. The loss must travel with the task's result
// (toolchain_lost) instead of dying in the pod's log (hivecommons/hive#26382
// review).
test('a toolchain the pod cannot install is reported with the result', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-toolchain-');
  // The script's contract is exit 0 always; its failure is on stdout, in the
  // outcome lines the runner matches.
  const script = path.join(dir, 'repo-toolchain-fake.sh');
  fs.writeFileSync(script, '#!/bin/bash\necho "repo-toolchain: pip install failed (exit 1) — the task proceeds without the declared tools"\n');
  const repo = path.join(dir, 'workspace', 'org', 'repo');
  // A .git the clone step accepts as an existing checkout, so the run never
  // reaches the network.
  fs.mkdirSync(path.join(repo, '.git'), { recursive: true });
  fs.mkdirSync(path.join(repo, '.hive'), { recursive: true });
  fs.writeFileSync(path.join(repo, '.hive', 'tools'), 'pip ruff==0.6.9\n');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir, { HIVE_CLANKER_TOOLCHAIN_SCRIPT: script }));
  try {
    broker.state.bundle = mkBundle({ repo: 'org/repo' });
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.toolchain_lost, true, 'the lost toolchain must be reported with the result');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a toolchain that installs reports no loss', async () => {
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-toolchain-ok-');
  const script = path.join(dir, 'repo-toolchain-ok.sh');
  fs.writeFileSync(script, '#!/bin/bash\necho "repo-toolchain: installed 1 pip requirement(s)"\n');
  const repo = path.join(dir, 'workspace', 'org', 'repo');
  fs.mkdirSync(path.join(repo, '.git'), { recursive: true });
  fs.mkdirSync(path.join(repo, '.hive'), { recursive: true });
  fs.writeFileSync(path.join(repo, '.hive', 'tools'), 'pip ruff==0.6.9\n');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir, { HIVE_CLANKER_TOOLCHAIN_SCRIPT: script }));
  try {
    broker.state.bundle = mkBundle({ repo: 'org/repo' });
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.toolchain_lost, undefined, 'an installed toolchain must not be reported as lost');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

const haveGit = spawnSync('git', ['--version']).status === 0;

test('a task\'s uncommitted leftovers are stashed for the next task on that checkout', { skip: !haveGit && 'needs git' }, async () => {
  // The relay's preserveTaskLeftovers (#7790), moved to the pod that owns
  // the checkout: what a task left uncommitted is set aside, never reset or
  // cleaned, so the next task on the repository starts from a clean tree.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-stash-');
  const repo = path.join(dir, 'workspace', 'org', 'repo');
  fs.mkdirSync(repo, { recursive: true });
  const gitEnv = { ...process.env, GIT_AUTHOR_NAME: 'test', GIT_AUTHOR_EMAIL: 'test@example.org', GIT_COMMITTER_NAME: 'test', GIT_COMMITTER_EMAIL: 'test@example.org' };
  const git = (args) => spawnSync('git', ['-C', repo, ...args], { encoding: 'utf8', env: gitEnv });
  assert.equal(git(['init', '-q']).status, 0, 'git init failed');
  fs.writeFileSync(path.join(repo, 'tracked.txt'), 'one\n');
  assert.equal(git(['add', '.']).status, 0, 'git add failed');
  assert.equal(git(['commit', '-qm', 'initial']).status, 0, 'git commit failed');
  fs.writeFileSync(path.join(repo, 'leftover.txt'), 'somebody\'s work\n');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    broker.state.bundle = mkBundle({ repo: 'org/repo' });
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.code, 0, 'the task itself must complete');
    // The stash runs after the result POST is answered, so it is waited for,
    // not assumed: the broker records the result before the runner hears the
    // 200 that ends the report.
    const stashList = await waitFor(() => {
      const out = git(['stash', 'list']).stdout || '';
      return /hive leftover task-1/.test(out) ? out : null;
    }, 'the leftover stash');
    assert.ok(/hive leftover task-1/.test(stashList), `the leftover must be stashed, got: ${stashList.trim()}`);
    assert.ok(!fs.existsSync(path.join(repo, 'leftover.txt')), 'the working tree must be clean for the next task');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a checkout that is not a git repository neither breaks the run nor reports success for the stash', { skip: !haveGit && 'needs git' }, async () => {
  // A pod that lost its workspace (a remounted emptyDir) may present a
  // checkout directory whose .git is not a repository: the stash must say it
  // could not run, and the task's result must still be delivered.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-stash-broken-');
  const repo = path.join(dir, 'workspace', 'org', 'repo');
  fs.mkdirSync(path.join(repo, '.git'), { recursive: true });
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    broker.state.bundle = mkBundle({ repo: 'org/repo' });
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.code, 0, 'the task itself must complete');
    // The log line is emitted after the result POST is answered (the stash
    // runs past the report), so it is waited for, not assumed.
    await waitFor(() => (/could not read .*status to stash leftovers/.test(runner.output()) ? true : null),
      'the failed-stash log line');
    assert.ok(/could not read .*status to stash leftovers/.test(runner.output()),
      'the failed leftover stash must be named in the log, not reported as success');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

// makeGitCheckout puts a real git repository at <dir>/workspace/<repo>: a
// clone of a local bare "remote" outside the workspace, one committed file,
// pushed unless `push: false` asks otherwise. Pushed, it is exactly the
// checkout the retirement's rule may remove (clean tree, no stash, every
// commit on a remote-tracking ref); unpushed, it is the rule's plainest
// refusal — a commit no remote has is somebody's work.
function makeGitCheckout(dir, repo, { push = true } = {}) {
  const gitEnv = {
    ...process.env,
    GIT_AUTHOR_NAME: 'test', GIT_AUTHOR_EMAIL: 'test@example.org',
    GIT_COMMITTER_NAME: 'test', GIT_COMMITTER_EMAIL: 'test@example.org',
  };
  const origin = path.join(dir, 'remotes', repo.replace('/', '__'));
  fs.mkdirSync(origin, { recursive: true });
  assert.equal(spawnSync('git', ['init', '-q', '--bare', origin], { encoding: 'utf8', env: gitEnv }).status, 0,
    'git init --bare failed');
  const checkout = path.join(dir, 'workspace', repo);
  assert.equal(spawnSync('git', ['clone', '-q', origin, checkout], { encoding: 'utf8', env: gitEnv }).status, 0,
    'git clone failed');
  fs.writeFileSync(path.join(checkout, 'file.txt'), `${repo}\n`);
  const git = (args) => spawnSync('git', ['-C', checkout, ...args], { encoding: 'utf8', env: gitEnv });
  assert.equal(git(['add', '.']).status, 0, 'git add failed');
  assert.equal(git(['commit', '-qm', 'initial']).status, 0, 'git commit failed');
  if (push) assert.equal(git(['push', '-q', 'origin', 'HEAD']).status, 0, 'git push failed');
  return checkout;
}

test('a task exit retires a fully-pushed checkout that is not the task\'s', { skip: !haveGit && 'needs git' }, async () => {
  // The task pods are a long-lived Deployment that keeps one checkout per
  // repository it ever served, and in this split they own EVERY checkout
  // (the relay container never clones), so the #29083 retirement runs here:
  // after a task's leftovers are stashed, a checkout that provably holds
  // nothing unpushed goes, and the task's own stays — the next task on that
  // repo is told to reuse it. Both checkouts are fully pushed, so the one
  // that stays is pinned as the keep set's doing, not the rule's.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-retire-');
  const own = makeGitCheckout(dir, 'org/repo');
  const other = makeGitCheckout(dir, 'other/repo');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir, { HIVE_RELAY_RETIRE_CHECKOUTS: '1' }));
  try {
    broker.state.bundle = mkBundle({ repo: 'org/repo' });
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.code, 0, 'the task itself must complete');
    // The retirement runs after the result POST is answered, so it is waited
    // for, not assumed. Its report is waited for separately: the line reaches
    // this process through the runner's output pipe, which can deliver it a
    // tick after the poll already saw the tree gone, so asserting on the
    // capture the moment the directory disappears can read an output that
    // does not carry the line yet (same wait as the stash report below).
    await waitFor(() => (fs.existsSync(other) ? null : true), 'the retired checkout');
    await waitFor(() => (/Removed the other\/repo checkout/.test(runner.output()) ? true : null),
      'the retirement\'s report of what it removed');
    assert.ok(!fs.existsSync(other), 'the fully-pushed checkout of another repo must be retired');
    assert.ok(fs.existsSync(own), 'the task\'s own checkout must stay');
    assert.ok(/Removed the other\/repo checkout/.test(runner.output()),
      'the retirement must say what it removed');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('nothing is retired without HIVE_RELAY_RETIRE_CHECKOUTS', { skip: !haveGit && 'needs git' }, async () => {
  // The setting is off by default — a workspace it did not opt in to keep
  // every checkout, like the relay's own default.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-retire-off-');
  const own = makeGitCheckout(dir, 'org/repo');
  const other = makeGitCheckout(dir, 'other/repo');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir));
  try {
    broker.state.bundle = mkBundle({ repo: 'org/repo' });
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.code, 0, 'the task itself must complete');
    // Give the exit path a moment past the report, then hold the line.
    await new Promise((resolve) => setTimeout(resolve, 500));
    assert.ok(fs.existsSync(other), 'without the setting the checkout must stay');
    assert.ok(fs.existsSync(own), 'the task\'s checkout must stay');
    assert.ok(!/Removed the .* checkout/.test(runner.output()), 'no retirement may run without the setting');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a checkout whose commit no remote has is kept', { skip: !haveGit && 'needs git' }, async () => {
  // The rule's plainest refusal, on real git rather than the relay suite's
  // stubs: an unpushed commit is work somebody did, and the checkout holding
  // it stays. The fully-pushed sentinel beside it proves the sweep RAN and
  // refused — not that it never started.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-retire-unpushed-');
  const own = makeGitCheckout(dir, 'org/repo');
  const unpushed = makeGitCheckout(dir, 'other/repo', { push: false });
  const sentinel = makeGitCheckout(dir, 'third/repo');
  const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir, { HIVE_RELAY_RETIRE_CHECKOUTS: '1' }));
  try {
    broker.state.bundle = mkBundle({ repo: 'org/repo' });
    const result = await waitFor(() => broker.state.results[0], 'the result POST');
    assert.equal(result.code, 0, 'the task itself must complete');
    await waitFor(() => (fs.existsSync(sentinel) ? null : true), 'the sentinel checkout');
    assert.ok(!fs.existsSync(sentinel), 'the fully-pushed sentinel must be retired, proving the sweep ran');
    assert.ok(fs.existsSync(unpushed), 'the checkout with an unpushed commit must stay');
    assert.ok(fs.existsSync(own), 'the task\'s own checkout must stay');
  } finally {
    runner.child.kill('SIGTERM');
    await runner.done;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a checkout whose hidden work the index or a gitlink conceals is kept', { skip: !haveGit && 'needs git' }, async () => {
  // #29118 review: two refusals the plain reads cannot see, reproduced on
  // real git rather than the relay suite's stubs. A tracked file marked
  // skip-worktree (assume-unchanged is the same shape) and then edited is
  // invisible to both status reads and to the leftovers stash; a nested
  // repository added with a plain `git add` keeps its own <dir>/.git — no
  // .git/modules, and rev-list does not recurse into gitlinks — so its
  // unpushed commits ride along with a tree every other check calls clean.
  // Both checkouts must stay; the fully-pushed sentinel proves the sweep
  // RAN and refused both, not that it never started.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-retire-hidden-');
  const own = makeGitCheckout(dir, 'org/repo');
  const skipped = makeGitCheckout(dir, 'other/repo');
  const embedded = makeGitCheckout(dir, 'embedded/repo');
  const sentinel = makeGitCheckout(dir, 'third/repo');
  const gitEnv = {
    ...process.env,
    GIT_AUTHOR_NAME: 'test', GIT_AUTHOR_EMAIL: 'test@example.org',
    GIT_COMMITTER_NAME: 'test', GIT_COMMITTER_EMAIL: 'test@example.org',
  };
  const gitIn = (repo, args) => spawnSync('git', ['-C', path.join(dir, 'workspace', repo), ...args], { encoding: 'utf8', env: gitEnv });
  try {
    // The index-hidden edit: skip-worktree makes it invisible to the status
    // reads and to `git stash`, so only the ls-files -v mark betrays it.
    fs.writeFileSync(path.join(skipped, 'file.txt'), 'an edit no remote has\n');
    assert.equal(gitIn('other/repo', ['update-index', '--skip-worktree', 'file.txt']).status, 0,
      'git update-index --skip-worktree failed');
    assert.equal(gitIn('other/repo', ['status', '--porcelain', '--untracked-files=all']).stdout.trim(), '',
      'precondition: the skip-worktree edit must be invisible to the status read');
    // The embedded repository: a nested clone git-added as a gitlink and
    // pushed as part of the tree, its own commits on no remote anywhere.
    const nested = path.join(embedded, 'vendored');
    assert.equal(spawnSync('git', ['init', '-q', nested], { encoding: 'utf8', env: gitEnv }).status, 0,
      'git init of the nested repository failed');
    fs.writeFileSync(path.join(nested, 'inside.txt'), 'inner work no remote has\n');
    assert.equal(spawnSync('git', ['-C', nested, 'add', '.'], { encoding: 'utf8', env: gitEnv }).status, 0,
      'git add inside the nested repository failed');
    assert.equal(spawnSync('git', ['-C', nested, 'commit', '-qm', 'inner'], { encoding: 'utf8', env: gitEnv }).status, 0,
      'git commit inside the nested repository failed');
    assert.equal(gitIn('embedded/repo', ['add', 'vendored']).status, 0,
      'git add of the embedded repository failed');
    assert.equal(gitIn('embedded/repo', ['commit', '-qm', 'vendored']).status, 0,
      'git commit of the gitlink failed');
    assert.equal(gitIn('embedded/repo', ['push', '-q', 'origin', 'HEAD']).status, 0,
      'git push of the gitlink failed');
    assert.ok(gitIn('embedded/repo', ['ls-files', '-s']).stdout.includes('160000 '),
      'precondition: the nested repository must be a gitlink in the index');
    const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir, { HIVE_RELAY_RETIRE_CHECKOUTS: '1' }));
    try {
      broker.state.bundle = mkBundle({ repo: 'org/repo' });
      const result = await waitFor(() => broker.state.results[0], 'the result POST');
      assert.equal(result.code, 0, 'the task itself must complete');
      await waitFor(() => (fs.existsSync(sentinel) ? null : true), 'the sentinel checkout');
      assert.ok(!fs.existsSync(sentinel), 'the fully-pushed sentinel must be retired, proving the sweep ran');
      assert.ok(fs.existsSync(skipped), 'the checkout with a skip-worktree edit must stay: the index hid unpushed work from every other check');
      assert.ok(fs.existsSync(embedded), 'the checkout with an embedded repository must stay: the gitlink hid a repository of its own');
      assert.ok(fs.existsSync(own), 'the task\'s own checkout must stay');
    } finally {
      runner.child.kill('SIGTERM');
      await runner.done;
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a checkout whose ignored file a suppressing config conceals is kept', { skip: !haveGit && 'needs git' }, async () => {
  // #29118 review, reproduced on real git: `git status --porcelain
  // --ignored` honors `status.showUntrackedFiles`, so a checkout whose own
  // .git/config sets it to `no` (or an operator's ~/.gitconfig, which travels
  // with the agent's HOME) lists nothing while holding an ignored file —
  // local-only state no remote has, the exact class the rule says must keep
  // the checkout. The ignored read forces `--untracked-files=all` on its own
  // command line, which outranks both config files, so the file is seen and
  // the checkout stays; the fully-pushed sentinel proves the sweep RAN and
  // refused, not that it never started.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-retire-config-');
  const own = makeGitCheckout(dir, 'org/repo');
  const suppressed = makeGitCheckout(dir, 'other/repo');
  const sentinel = makeGitCheckout(dir, 'third/repo');
  const gitEnv = {
    ...process.env,
    GIT_AUTHOR_NAME: 'test', GIT_AUTHOR_EMAIL: 'test@example.org',
    GIT_COMMITTER_NAME: 'test', GIT_COMMITTER_EMAIL: 'test@example.org',
  };
  const gitIn = (repo, args) => spawnSync('git', ['-C', path.join(dir, 'workspace', repo), ...args], { encoding: 'utf8', env: gitEnv });
  try {
    // An ignored, never-committed local file, with the .gitignore that ignores
    // it committed and pushed, so every other check passes.
    fs.writeFileSync(path.join(suppressed, '.gitignore'), 'local.env\n');
    fs.writeFileSync(path.join(suppressed, 'local.env'), 'a secret no remote has\n');
    assert.equal(gitIn('other/repo', ['add', '.gitignore']).status, 0, 'git add of the .gitignore failed');
    assert.equal(gitIn('other/repo', ['commit', '-qm', 'ignore local.env']).status, 0, 'git commit of the .gitignore failed');
    assert.equal(gitIn('other/repo', ['push', '-q', 'origin', 'HEAD']).status, 0, 'git push of the .gitignore failed');
    assert.equal(gitIn('other/repo', ['config', 'status.showUntrackedFiles', 'no']).status, 0,
      'git config status.showUntrackedFiles=no failed');
    // The fail-open this test pins: without the forced flag the ignored read
    // prints nothing, and with it the ignored file is listed.
    assert.equal(gitIn('other/repo', ['status', '--porcelain', '--ignored']).stdout.trim(), '',
      'precondition: the suppressing config must silence the plain ignored read');
    assert.ok(gitIn('other/repo', ['status', '--porcelain', '--ignored', '--untracked-files=all']).stdout.includes('!! local.env'),
      'precondition: the forced flag must restore the ignored file\'s visibility');
    const runner = startRunner('node', [RUNNER], runnerEnv(broker.url, dir, { HIVE_RELAY_RETIRE_CHECKOUTS: '1' }));
    try {
      broker.state.bundle = mkBundle({ repo: 'org/repo' });
      const result = await waitFor(() => broker.state.results[0], 'the result POST');
      assert.equal(result.code, 0, 'the task itself must complete');
      await waitFor(() => (fs.existsSync(sentinel) ? null : true), 'the sentinel checkout');
      assert.ok(!fs.existsSync(sentinel), 'the fully-pushed sentinel must be retired, proving the sweep ran');
      assert.ok(fs.existsSync(suppressed),
        'the checkout whose ignored file a suppressing config conceals must stay: its local.env is on no remote');
      assert.ok(fs.existsSync(own), 'the task\'s own checkout must stay');
    } finally {
      runner.child.kill('SIGTERM');
      await runner.done;
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a run whose own clone failed still claims its checkout against a sweep in flight', { skip: !haveGit && 'needs git' }, async () => {
  // #29118 review: when ensureCheckout's clone fails (a broker fetch hiccup,
  // CLONE_TIMEOUT_MS on a first-touch repo) the run proceeds on the task
  // prompt's own clone fallback — the agent builds the SAME
  // $HIVE_WORKSPACE_DIR/<owner>/<repo> directory itself — so a sweep still
  // in flight from the previous task's exit must spare that directory for
  // the whole run. The keep set is therefore claimed from the REPO, not from
  // ensureCheckout's '' return. What this pins in-process is the keep-set
  // source the sweep consults (getRunCheckoutDir), after proving the clone
  // genuinely failed; the sweep's own sparing of the directory is the
  // keep set's trivial consequence (checkout-retirement skips keep-set
  // members before any git read).
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-claim-');
  const ws = path.join(dir, 'workspace');
  // A non-empty, non-repository directory at the run's checkout path: git
  // clone refuses it at once ("destination path already exists and is not an
  // empty directory"), offline, so ensureCheckout fails fast and the run
  // takes the fallback path.
  fs.mkdirSync(path.join(ws, 'org', 'repo'), { recursive: true });
  fs.writeFileSync(path.join(ws, 'org', 'repo', 'placeholder'), 'not a checkout\n');
  // The module reads its env at load, and an earlier test has already
  // required it in-process with this suite's own env, so the cache entry is
  // swapped for one loaded with the wiring under test — a task pod with the
  // retirement opted in, exactly as the generated ConfigMap sets it — and
  // put back afterwards (every later require sees the instance it always
  // saw).
  const runnerPath = require.resolve('../clanker-relay-task.js');
  const priorEntry = require.cache[runnerPath];
  const saved = { ...process.env };
  const log = console.log;
  const lines = [];
  console.log = (line) => { lines.push(String(line)); };
  try {
    delete require.cache[runnerPath];
    process.env.HIVE_CLANKER_BROKER_URL = broker.url;
    process.env.HIVE_WORKSPACE_DIR = ws;
    process.env.HIVE_HEADLESS_STATUS_FILE = path.join(dir, 'task-status.json');
    process.env.HIVE_RELAY_RETIRE_CHECKOUTS = '1';
    const runner = require(runnerPath);
    await runner.runOne(mkBundle({ repo: 'org/repo' }));
    assert.equal(broker.state.results[0].code, 0, 'the fallback-path task itself must complete');
    assert.ok(lines.some((l) => l.includes('clone failed')),
      'the run must genuinely take the clone-failure fallback path; got ' + JSON.stringify(lines));
    assert.equal(runner.getRunCheckoutDir(), path.join(ws, 'org', 'repo'),
      'a sweep in flight must spare the checkout the run\'s fallback clone builds, not only the one ensureCheckout cloned');
  } finally {
    console.log = log;
    if (priorEntry) require.cache[runnerPath] = priorEntry; else delete require.cache[runnerPath];
    for (const key of ['HIVE_CLANKER_BROKER_URL', 'HIVE_WORKSPACE_DIR', 'HIVE_HEADLESS_STATUS_FILE', 'HIVE_RELAY_RETIRE_CHECKOUTS']) {
      if (key in saved) process.env[key] = saved[key]; else delete process.env[key];
    }
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('a fix-repo task\'s run and exit key the keep set on the FIX repository\'s checkout', { skip: !haveGit && 'needs git' }, async () => {
  // #29118 review: a #28829 fix-repo task's prompt names the FIX repository
  // for every work instruction, while the bundle's repo — the issue's — is
  // what the hub's ledger keys on. The pod's keep set must therefore key on
  // the work repository the bundle carries (work_repo): keyed on the issue's
  // repository, no keep-set member names the live fix run's checkout, and a
  // sweep still in flight from the previous task's exit — un-awaited, minutes
  // long on the workspaces this feature targets — finds that checkout clean
  // and fully pushed (right after the fix pushed its branch) and deletes it
  // mid-run. Both checkouts here are fully pushed, so the one that stays is
  // pinned as the keep set's doing, not the rule's, and the issue's unused
  // checkout going is the sweep having run at all.
  const broker = await fakeBroker();
  const dir = tmpDir('clanker-task-fixrepo-');
  const ws = path.join(dir, 'workspace');
  const fix = makeGitCheckout(dir, 'org/fix');
  const issue = makeGitCheckout(dir, 'org/issue');
  // The module reads its env at load, so the cache entry is swapped for one
  // loaded with the wiring under test — a task pod with the retirement opted
  // in, exactly as the generated ConfigMap sets it — and put back afterwards
  // (every later require sees the instance it always saw).
  const runnerPath = require.resolve('../clanker-relay-task.js');
  const priorEntry = require.cache[runnerPath];
  const saved = { ...process.env };
  const log = console.log;
  const lines = [];
  console.log = (line) => { lines.push(String(line)); };
  try {
    delete require.cache[runnerPath];
    process.env.HIVE_CLANKER_BROKER_URL = broker.url;
    process.env.HIVE_WORKSPACE_DIR = ws;
    process.env.HIVE_HEADLESS_STATUS_FILE = path.join(dir, 'task-status.json');
    process.env.HIVE_RELAY_RETIRE_CHECKOUTS = '1';
    const runner = require(runnerPath);
    await runner.runOne(mkBundle({ repo: 'org/issue', work_repo: 'org/fix' }));
    assert.equal(broker.state.results[0].code, 0, 'the fix-repo task itself must complete');
    assert.equal(runner.getRunCheckoutDir(), path.join(ws, 'org', 'fix'),
      'the synchronous claim must name the FIX repository\'s checkout — the one an in-flight sweep\'s keep-set rebuild consults, not the issue\'s');
    // The retirement runs after the result POST is answered, un-awaited, so
    // it is waited for, not assumed.
    await waitFor(() => (fs.existsSync(issue) ? null : true), 'the issue repository\'s unused checkout');
    assert.ok(!fs.existsSync(issue),
      'the issue repository\'s unused, fully-pushed checkout must be retired — proof the sweep ran');
    assert.ok(fs.existsSync(fix),
      'the fix repository\'s fully-pushed checkout — the one the task worked — must stay: only the keep set spares it');
    assert.ok(/Removed the org\/issue checkout/.test(lines.join('\n')),
      'the retirement must say what it removed');
  } finally {
    console.log = log;
    if (priorEntry) require.cache[runnerPath] = priorEntry; else delete require.cache[runnerPath];
    for (const key of ['HIVE_CLANKER_BROKER_URL', 'HIVE_WORKSPACE_DIR', 'HIVE_HEADLESS_STATUS_FILE', 'HIVE_RELAY_RETIRE_CHECKOUTS']) {
      if (key in saved) process.env[key] = saved[key]; else delete process.env[key];
    }
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('installRepoToolchain reads the script\'s outcome lines, not its exit code', () => {
  const { installRepoToolchain } = require('../clanker-relay-task.js');
  const dir = tmpDir('clanker-toolchain-unit-');
  try {
    fs.mkdirSync(path.join(dir, '.hive'), { recursive: true });
    fs.writeFileSync(path.join(dir, '.hive', 'tools'), 'pip ruff==0.6.9\n');
    const write = (name, line) => {
      const script = path.join(dir, name);
      fs.writeFileSync(script, `#!/bin/bash\necho "${line}"\n`);
      return script;
    };
    // The script's contract is exit 0 always (#7925); every failure it wants
    // seen is an outcome line on stdout.
    const lost = [
      'repo-toolchain: pip install failed (exit 1) — the task proceeds without the declared tools',
      'repo-toolchain: pip install timed out after 120s — the task proceeds without the declared tools (no network in the container?)',
      'repo-toolchain: .hive/tools declares 33 pip requirements, more than the 32 this installs — none installed',
      'repo-toolchain: python3 is not on PATH; cannot install 1 pip requirement(s)',
    ];
    for (const line of lost) {
      process.env.HIVE_CLANKER_TOOLCHAIN_SCRIPT = write('stub.sh', line);
      assert.equal(installRepoToolchain(dir), false, `this outcome line must read as lost: ${line}`);
    }
    process.env.HIVE_CLANKER_TOOLCHAIN_SCRIPT = write('ok.sh', 'repo-toolchain: installed 1 pip requirement(s)');
    assert.equal(installRepoToolchain(dir), true, 'a completed install must not read as lost');
    // No manifest, no loss — and a missing script is a loss the image must hear about.
    delete process.env.HIVE_CLANKER_TOOLCHAIN_SCRIPT;
    assert.equal(installRepoToolchain(path.join(dir, 'no-manifest')), true, 'nothing declared means nothing lost');
    process.env.HIVE_CLANKER_TOOLCHAIN_SCRIPT = path.join(dir, 'not-there.sh');
    assert.equal(installRepoToolchain(dir), false, 'a missing toolchain script must read as lost');
  } finally {
    delete process.env.HIVE_CLANKER_TOOLCHAIN_SCRIPT;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

// The two halves of the split run in different pods and cannot share a module
// at run time, so the limits they must agree on are compared as written.
test('the size limits mirrored across the split agree', () => {
  const limit = (file, name) => {
    const m = new RegExp(`^const ${name} = ([0-9 *]+);`, 'm').exec(fs.readFileSync(path.join(BIN, file), 'utf8'));
    assert.ok(m, `${name} is not a plain product of integers in bin/${file}`);
    return m[1].split('*').reduce((product, factor) => product * Number(factor), 1);
  };
  assert.equal(limit('clanker-relay-task.js', 'MAX_KNOWLEDGE_BYTES'),
    limit('contributor-relay.js', 'REMOTE_KNOWLEDGE_MAX_BYTES'));
  assert.equal(limit('contributor-relay.js', 'REMOTE_DRAIN_MAX_BYTES'),
    limit('clanker-broker.js', 'MAX_RELAY_BODY_BYTES'));
  assert.ok(limit('clanker-relay-task.js', 'RESULT_OVERHEAD_BYTES') <
    limit('contributor-relay.js', 'REMOTE_RESULT_OVERHEAD_BYTES'));
});
