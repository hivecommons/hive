#!/usr/bin/env node
// contributor-task-executor.js — the TASK side of a split relay
// (hivecommons/hive#26330).
//
// Runs in the task pod (or, for a local split, a separate process from the
// relay): polls the relay's task broker for work, runs the coding CLI for
// each task with an environment and HOME that hold NONE of the three
// credentials (registration token, GitHub token, model key), and reports
// the run's exit status and captured output back.
//
// The executor is a poller by design — see the broker's header comment for
// why the hand-off is not a per-task Job. It holds exactly one capability
// beyond ordinary process access: the task API bearer
// (HIVE_TASK_BROKER_TOKEN), which names "the task pod of this relay" and
// nothing else.
//
// Fail closed, like the reviewer broker (#26326): if a credential of the
// threat model is already present in this container's environment or HOME
// (a Secret wired in by mistake, a shared image entrypoint that staged
// one), the executor refuses to start and names the variable or file —
// never the value.
//
// Environment:
//   HIVE_TASK_BROKER_URL   — the relay's task broker base URL (required)
//   HIVE_TASK_BROKER_TOKEN — the task API bearer (required)
//   HIVE_TASK_WORKSPACE    — per-task workspaces are created under this
//                            root (default $HOME/hive-task-workspace)
//   HIVE_TASK_POLL_MS      — poll interval when idle (default 5000)
//
// The CLI itself is started with the environment the relay built for the
// task (placeholder model key, broker model base URL, no token) plus the
// per-task HOME/TMPDIR this executor prepares: git is rewritten to the
// broker via $HOME/.gitconfig, and the knowledge export is placed where
// the backend reads context files.

'use strict';

const http = require('http');
const https = require('https');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawn } = require('child_process');

const {
  EXECUTOR_FORBIDDEN_ENV,
  EXECUTOR_FORBIDDEN_HOME_FILES,
  TASK_MODEL_KEY_PLACEHOLDER,
} = require('./lib/contributor-task-split.js');

const BROKER_URL = (process.env.HIVE_TASK_BROKER_URL || '').replace(/\/+$/, '');
const BROKER_TOKEN = process.env.HIVE_TASK_BROKER_TOKEN || '';
const WORKSPACE_ROOT = path.resolve(process.env.HIVE_TASK_WORKSPACE || path.join(os.homedir(), 'hive-task-workspace'));
const POLL_MS = Math.max(250, Number(process.env.HIVE_TASK_POLL_MS || 5000) || 5000);
const PROGRESS_MS = 15000;

// Which context file each backend reads from its working directory. The
// relay's entrypoint links agent.md under these names; the executor writes
// the broker-served export to the same place in the per-task HOME.
const KNOWLEDGE_FILE_BY_BACKEND = {
  claude: 'CLAUDE.md',
  litellm: 'CLAUDE.md',
  codex: 'AGENTS.md',
  opencode: 'AGENTS.md',
};

function log(msg) { console.log(`task-executor: ${msg}`); }
function warn(msg) { console.error(`task-executor: ${msg}`); }

// refuseIfCredentialPresent is the fail-closed gate. A task pod built the
// way the split intends references no Secret, so every one of these is a
// wiring mistake worth stopping for, not degrading.
function refuseIfCredentialPresent() {
  const problems = [];
  for (const name of EXECUTOR_FORBIDDEN_ENV) {
    if (process.env[name]) problems.push(`environment variable ${name} is set`);
  }
  const home = os.homedir();
  for (const rel of EXECUTOR_FORBIDDEN_HOME_FILES) {
    if (fs.existsSync(path.join(home, rel))) problems.push(`${path.join(home, rel)} exists`);
  }
  if (problems.length) {
    warn('REFUSING TO START: this task executor must hold no credential, but:');
    for (const p of problems) warn(`  - ${p}`);
    warn('The task pod must not mount the relay\'s Secret or run the relay entrypoint\'s credential staging.');
    process.exit(78);
  }
}

// brokerRequest does the HTTP round trip against the relay's broker,
// adding the bearer. Returns {status, headers, body} or throws.
function brokerRequest(method, urlPath, body, contentType) {
  return new Promise((resolve, reject) => {
    const target = new URL(urlPath, BROKER_URL);
    const headers = { authorization: `Bearer ${BROKER_TOKEN}` };
    if (body) {
      headers['content-type'] = contentType || 'application/json';
      headers['content-length'] = Buffer.byteLength(body);
    }
    const transport = target.protocol === 'https:' ? https : http;
    const req = transport.request(target, { method, headers }, res => {
      const chunks = [];
      res.on('data', c => chunks.push(c));
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks) }));
    });
    req.on('error', reject);
    req.setTimeout(60_000, () => req.destroy(new Error('broker request timed out')));
    if (body) req.end(body); else req.end();
  });
}

// brokerFetchRaw streams a broker GET to a file (the knowledge export).
function brokerFetchToFile(urlPath, dest) {
  return new Promise((resolve, reject) => {
    const target = new URL(urlPath, BROKER_URL);
    const transport = target.protocol === 'https:' ? https : http;
    const req = transport.request(target, { method: 'GET', headers: { authorization: `Bearer ${BROKER_TOKEN}` } }, res => {
      if (res.statusCode !== 200) {
        res.resume();
        return reject(new Error(`broker answered ${res.statusCode}`));
      }
      const out = fs.createWriteStream(dest, { mode: 0o600 });
      res.pipe(out);
      out.on('error', reject);
      out.on('finish', () => resolve(dest));
    });
    req.on('error', reject);
    req.end();
  });
}

// The knowledge export's context filename per backend: the relay's
// entrypoint links agent.md under these names; the executor writes the
// broker-served export to the same place in the task directory.

// prepareTaskHome writes the per-task HOME: the git rewrite to the broker
// (fetch and push both), no credential helper (there is none to call), the
// identity from the broker, and the knowledge export for the backend.
async function prepareTaskHome(task, home, cwd) {
  fs.mkdirSync(home, { recursive: true });
  fs.mkdirSync(cwd, { recursive: true });
  const broker = new URL('/', BROKER_URL);
  // Basic credentials embedded in the insteadOf URL: git sends them to the
  // broker host only. The value is the task API bearer — a capability that
  // names this task pod, not one of the three credentials of the threat
  // model (registration token, GitHub token, model key).
  const insteadOf = `http://hive-task:${encodeURIComponent(BROKER_TOKEN)}@${broker.host}/git/`;
  const gitconfig = [
    `[url "${insteadOf}"]`,
    '\tinsteadOf = https://github.com/',
    // Never invent an identity from the hostname; the broker-served one
    // below is the real account, like the relay entrypoint's global config.
    '[user]',
    '\tuseConfigOnly = true',
    '[commit]',
    '\tgpgsign = false',
    '',
  ].join('\n');
  fs.writeFileSync(path.join(home, '.gitconfig'), gitconfig, { mode: 0o600 });
  try {
    const res = await brokerRequest('GET', '/identity');
    if (res.status === 200) {
      const identity = JSON.parse(res.body.toString('utf8'));
      if (identity.name && identity.email) {
        fs.appendFileSync(path.join(home, '.gitconfig'),
          `[user]\n\tname = ${identity.name}\n\temail = ${identity.email}\n`);
      }
    } else {
      warn(`/identity answered ${res.status}; commits will fail until the relay can serve an identity`);
    }
  } catch (e) {
    warn(`could not fetch the git identity: ${e.message}`);
  }
  // The knowledge export, served read-only by the broker so the task side
  // never needs the registration token to fetch it.
  const knowledgeName = KNOWLEDGE_FILE_BY_BACKEND[task.env && task.env.HIVE_TASK_BACKEND] ||
    KNOWLEDGE_FILE_BY_BACKEND[process.env.HIVE_TASK_BACKEND] || 'AGENTS.md';
  try {
    await brokerFetchToFile('/knowledge', path.join(cwd, knowledgeName));
    log(`installed the knowledge export as ${knowledgeName} in the task directory`);
  } catch (e) {
    warn(`no knowledge export available (${e.message}); continuing without it`);
  }
}

// captureBoundedOutput accumulates a child's stdout+stderr up to maxBytes,
// keeping the LAST maxBytes (the tail is what the relay scans for verdicts
// and pull request URLs).
function captureBoundedOutput(child, maxBytes) {
  const chunks = [];
  let size = 0;
  let sawOutput = false;
  const onChunk = chunk => {
    sawOutput = true;
    chunks.push(chunk);
    size += chunk.length;
    while (size > maxBytes && chunks.length > 1) {
      size -= chunks[0].length;
      chunks.shift();
    }
  };
  if (child.stdout) child.stdout.on('data', onChunk);
  if (child.stderr) child.stderr.on('data', onChunk);
  return {
    sawOutput: () => sawOutput,
    text: () => (size > maxBytes
      ? `[executor: captured output truncated to the last ${maxBytes} bytes]\n${Buffer.concat(chunks).toString('utf8')}`
      : Buffer.concat(chunks).toString('utf8')),
  };
}

// runTask executes one handed-off task and reports its result.
async function runTask(task) {
  // The relay names the task's workspace (its cwd, where the agent clones);
  // it must live under this executor's advertised workspace root. The
  // per-task HOME and TMPDIR are prepared beside it, so the CLI's files
  // cannot hold a credential staged anywhere else.
  if (typeof task.cwd !== 'string' || !task.cwd.startsWith(WORKSPACE_ROOT + path.sep)) {
    await report(task, { code: null, signal: null, spawn_error: `task payload cwd is outside this executor's workspace: ${task.cwd}`, output: '' });
    return;
  }
  const taskDir = task.cwd;
  const home = path.join(taskDir, 'home');
  const tmpdir = path.join(taskDir, 'tmp');
  const cwd = taskDir;
  log(`task ${task.task_id} (${task.repo}#${task.number}) — branch ${task.branch}`);
  await prepareTaskHome(task, home, cwd);

  const env = { ...task.env, HOME: home, TMPDIR: tmpdir };
  fs.mkdirSync(tmpdir, { recursive: true });
  // The relay built the env; the executor only owns its filesystem
  // identity. Defense in depth: if a credential slipped into the payload
  // anyway, refuse to spawn rather than pass it down. The placeholder
  // model key is the one allowed value for the model-key names: it names
  // nothing and the broker swaps it for the real key.
  const leaked = EXECUTOR_FORBIDDEN_ENV.filter(name => env[name] && env[name] !== TASK_MODEL_KEY_PLACEHOLDER);
  if (leaked.length) {
    await report(task, { code: null, signal: null, spawn_error: `task payload carried credential variables: ${leaked.join(', ')}`, output: '' });
    return;
  }

  let child;
  try {
    child = spawn(task.bin, task.args, { stdio: ['pipe', 'pipe', 'pipe'], cwd, env });
  } catch (e) {
    await report(task, { code: null, signal: null, spawn_error: `spawn failed: ${e.message}`, output: '' });
    return;
  }
  log(`running ${task.bin} (one-shot) in ${cwd}`);
  const output = captureBoundedOutput(child, task.max_output_bytes || 1024 * 1024);

  // The deadlines the relay would enforce locally: no output by the
  // startup deadline, or the task timeout, and the child is killed.
  let timedOut = false;
  let startupTimedOut = false;
  const startupTimer = setTimeout(() => {
    if (!output.sawOutput()) {
      startupTimedOut = true;
      timedOut = true;
      try { child.kill('SIGKILL'); } catch (_) { /* already gone */ }
    }
  }, task.startup_deadline_ms || 120_000);
  const timeoutTimer = setTimeout(() => {
    timedOut = true;
    try { child.kill('SIGKILL'); } catch (_) { /* already gone */ }
  }, task.timeout_ms || 2 * 60 * 60 * 1000);
  if (startupTimer.unref) startupTimer.unref();
  if (timeoutTimer.unref) timeoutTimer.unref();

  // Keepalive to the broker; a 409 means the relay revoked the task.
  let revoked = false;
  const progressTimer = setInterval(async () => {
    try {
      const res = await brokerRequest('POST', `/task/${encodeURIComponent(task.task_id)}/progress`, JSON.stringify({}));
      if (res.status === 409) {
        revoked = true;
        log(`task ${task.task_id} was revoked by the relay; stopping the CLI`);
        try { child.kill('SIGKILL'); } catch (_) { /* already gone */ }
      }
    } catch (e) { /* a broker blip is not a task verdict */ }
  }, PROGRESS_MS);
  if (progressTimer.unref) progressTimer.unref();

  if (child.stdin) {
    child.stdin.on('error', () => { /* closed stdin is not a failure */ });
    child.stdin.end(typeof task.input === 'string' ? task.input : '');
  }

  await new Promise(resolve => {
    child.on('error', err => resolve({ spawn_error: err.message }));
    child.on('close', (code, signal) => resolve({ code, signal }));
  }).then(async exit => {
    clearTimeout(startupTimer);
    clearTimeout(timeoutTimer);
    clearInterval(progressTimer);
    if (revoked) {
      log(`task ${task.task_id} result discarded (revoked)`);
      return;
    }
    await report(task, {
      code: exit.code !== undefined ? exit.code : null,
      signal: exit.signal || null,
      spawn_error: exit.spawn_error || null,
      timed_out: timedOut,
      startup_timed_out: startupTimedOut,
      output: output.text(),
    });
  });
}

async function report(task, result) {
  try {
    const res = await brokerRequest('POST', `/task/${encodeURIComponent(task.task_id)}/result`, JSON.stringify(result));
    if (res.status === 409) log(`task ${task.task_id} result discarded (revoked)`);
    else if (res.status !== 200) warn(`reporting task ${task.task_id} answered ${res.status}`);
    else log(`task ${task.task_id} reported: ${result.spawn_error ? 'spawn error' : `exit ${result.code}${result.signal ? ` on ${result.signal}` : ''}`}`);
  } catch (e) {
    warn(`could not report task ${task.task_id}: ${e.message}`);
  }
}

// pollOnce asks for work. Returns the handed-off task or null. The poll
// advertises the workspace root AND this executor's own view of the broker
// URL, so the environment the relay builds for the CLI names an address the
// task side can actually reach (not the relay's loopback view of itself).
async function pollOnce() {
  const query = `?workspace=${encodeURIComponent(WORKSPACE_ROOT)}&broker=${encodeURIComponent(BROKER_URL)}`;
  let res;
  try {
    res = await brokerRequest('GET', `/task/next${query}`);
  } catch (e) {
    warn(`broker unreachable (${e.message}); retrying`);
    return null;
  }
  if (res.status === 204) return null;
  if (res.status !== 200) {
    warn(`/task/next answered ${res.status}: ${res.body.toString('utf8').slice(0, 200)}`);
    return null;
  }
  return JSON.parse(res.body.toString('utf8'));
}

async function main() {
  refuseIfCredentialPresent();
  if (!BROKER_URL || !BROKER_TOKEN) {
    warn('HIVE_TASK_BROKER_URL and HIVE_TASK_BROKER_TOKEN are both required.');
    process.exit(2);
  }
  fs.mkdirSync(WORKSPACE_ROOT, { recursive: true });
  log(`polling ${BROKER_URL} for tasks (workspace ${WORKSPACE_ROOT})`);
  // One task at a time, forever. A rejected poll cycle is a wait, not an
  // exit: the executor is a long-running pod, like the relay it serves.
  for (;;) {
    let task = null;
    try { task = await pollOnce(); } catch (e) { warn(`poll failed: ${e.message}`); }
    if (task) {
      try { await runTask(task); } catch (e) {
        warn(`task ${task.task_id} crashed the executor loop: ${e.message}`);
        await report(task, { code: null, signal: null, spawn_error: `executor error: ${e.message}`, output: '' });
      }
    } else {
      await new Promise(r => setTimeout(r, POLL_MS));
    }
  }
}

if (require.main === module) {
  main().catch(e => { warn(`fatal: ${e.stack || e.message}`); process.exit(1); });
}

module.exports = { refuseIfCredentialPresent, prepareTaskHome, captureBoundedOutput, pollOnce, runTask };
