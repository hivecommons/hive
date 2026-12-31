#!/usr/bin/env node
// clanker-relay-task.js - the TASK-POD half of the brokered contributor relay
// (hivecommons/hive#26330).
//
// Started by bin/clanker-relay-task.sh, which has already sourced
// bin/lib/clanker-broker.sh: this process is the SANDBOXED half of the split.
// It holds no hive, GitHub or model credential — the wrapper's guard refuses
// to start if it finds one — and reaches everything through the credential
// broker (bin/clanker-broker.js, role "relay"):
//
//   POST <broker>/relay/task/claim     give me the next task
//   POST <broker>/relay/task/result    the CLI exited; here is its report
//   GET  <broker>/relay/task/status    is the task I am running still wanted?
//
// What a task pod can ask for is exactly that. The claim answer carries the
// prompt, the CLI command the RELAY built (this pod executes it, it does not
// choose it), the deadlines to enforce and the hive knowledge text. No token
// of any kind is in it: git fetch and push, GitHub reads and the model
// endpoint all go through the broker, which holds the credentials.
//
// The deadlines are enforced HERE, because only this process can kill the
// CLI. The relay keeps its own backstop and a watchdog past this one, so a
// pod that dies mid-task does not hold the assignment forever.
//
// Design and threat model: src/docs/clanker-isolation.md.
'use strict';

const { spawn, spawnSync, execFile } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
// The checkout-retirement rule (hivecommons/hive#29083 step 3), shared with
// the relay (bin/contributor-relay.js): in this split the task pods own every
// checkout — the relay container spawns no CLI and never clones — so the
// retirement must run HERE, or the long-lived task pods keep one checkout per
// repository they ever served forever and the node's disk fills (#29118
// review).
const { createCheckoutRetirement } = require('./lib/checkout-retirement.js');

const BROKER_URL = (process.env.HIVE_CLANKER_BROKER_URL || '').replace(/\/+$/, '');
const WORKSPACE_DIR = process.env.HIVE_WORKSPACE_DIR || path.join(process.env.HOME || process.cwd(), 'workspace');
const STATUS_FILE = process.env.HIVE_HEADLESS_STATUS_FILE || '/tmp/clanker-relay-task-status.json';
const POLL_MS = positiveInt('HIVE_CLANKER_TASK_POLL_MS', 5000);
const CANCEL_POLL_MS = positiveInt('HIVE_CLANKER_TASK_CANCEL_POLL_MS', 10000);
const MAX_OUTPUT_BYTES = positiveInt('HIVE_RELAY_MAX_OUTPUT_BYTES', 16 * 1024 * 1024);
// The relay reads a result body under its output cap + 1MiB (REMOTE_RESULT_OVERHEAD_BYTES in
// bin/contributor-relay.js); stay inside it.
const RESULT_OVERHEAD_BYTES = 512 * 1024;
const RESULT_RETRIES = 5;
const RESULT_RETRY_MS = 2000;
const CLONE_TIMEOUT_MS = 10 * 60 * 1000;
const TOOLCHAIN_TIMEOUT_MS = 10 * 60 * 1000;
// Mirrors REMOTE_KNOWLEDGE_MAX_BYTES in bin/contributor-relay.js (sender side); keep them equal.
const MAX_KNOWLEDGE_BYTES = 2 * 1024 * 1024;
// The workspace layout every task prompt names: $HIVE_WORKSPACE_DIR/<owner>/<name>.
const REPO_SHAPE = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const WORKER_ID = `task-pod-${os.hostname()}-${process.pid}`;
// Off by default, like the relay's: HIVE_RELAY_RETIRE_CHECKOUTS=1 opts in
// (the generated brokered manifests set it on the TASK pod, where the
// checkouts are). See bin/lib/checkout-retirement.js for the rule.
const RETIRE_CHECKOUTS_ON_EXIT = String(process.env.HIVE_RELAY_RETIRE_CHECKOUTS || '').trim() === '1';

function positiveInt(name, fallback) {
  const raw = process.env[name];
  if (!raw) return fallback;
  const parsed = Number.parseInt(raw, 10);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : fallback;
}

function log(line) {
  console.log(`${new Date().toISOString()} [clanker-relay-task] ${line}`);
}

function writeStatus(state, extra) {
  // Same coarse shape the headless relay writes, so a probe reads either.
  const payload = Object.assign({ mode: 'clanker-relay-task', state, updated_at: new Date().toISOString() }, extra || {});
  try { fs.writeFileSync(STATUS_FILE, JSON.stringify(payload, null, 2)); } catch (_) { /* advisory */ }
}

function request(method, urlPath, body) {
  return new Promise((resolve, reject) => {
    const data = body === undefined ? null : Buffer.from(JSON.stringify(body));
    const headers = {};
    if (data) {
      headers['content-type'] = 'application/json';
      headers['content-length'] = data.length;
    }
    const req = http.request(`${BROKER_URL}${urlPath}`, { method, headers }, (res) => {
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => {
        const text = Buffer.concat(chunks).toString('utf8');
        let parsed = null;
        try { parsed = text ? JSON.parse(text) : null; } catch { parsed = null; }
        resolve({ status: res.statusCode, body: parsed, text });
      });
    });
    req.setTimeout(30000, () => req.destroy(new Error('the broker did not answer')));
    req.on('error', reject);
    req.end(data || undefined);
  });
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// boundedCapture keeps the LAST max bytes, mirroring the relay's
// createBoundedOutputCapture: a chatty CLI cannot grow the buffer without
// bound, and the tail is what the verdict and PR detection read.
function boundedCapture(maxBytes) {
  const chunks = [];
  let size = 0;
  let truncated = false;
  return {
    append(chunk) {
      chunks.push(chunk);
      size += chunk.length;
      while (size > maxBytes && chunks.length > 1) {
        size -= chunks[0].length;
        chunks.shift();
        truncated = true;
      }
      if (size > maxBytes) {
        chunks[0] = chunks[0].subarray(chunks[0].length - maxBytes);
        size = maxBytes;
        truncated = true;
      }
    },
    text() { return Buffer.concat(chunks).toString('utf8'); },
    truncated() { return truncated; },
  };
}

function repoCheckoutDir(repo) {
  if (typeof repo !== 'string' || !REPO_SHAPE.test(repo)) return '';
  if (repo.split('/').some((seg) => seg === '.' || seg === '..')) return '';
  return path.join(WORKSPACE_DIR, repo);
}

// bundleWorkRepo is the repository this task's WORK happens in — the one the
// task prompt's checkout, base-branch and push instructions name: the fix
// repository the hub declared with #28829's issue-body routing (work_repo,
// the relay's taskWorkRepo of the task at hand), the issue's own repository
// otherwise. A work_repo that is missing (a relay older than the field) or
// malformed falls back to the issue's repository rather than being trusted:
// the relay sends only one it resolved against its managed set. Statuses,
// results and the claim log keep naming bundle.repo — the issue's repository,
// which is what the hub's ledger keys on — while everything that follows the
// CHECKOUT (the pre-task clone, the leftovers stash, the retirement's keep
// set) keys here, exactly as the relay keys its own on taskWorkRepo.
function bundleWorkRepo(bundle) {
  const work = String(bundle && bundle.work_repo || '').trim();
  if (work && REPO_SHAPE.test(work) && !work.split('/').some((seg) => seg === '.' || seg === '..')) return work;
  return String(bundle && bundle.repo || '');
}

// ensureCheckout clones the task's repository when this pod has no checkout
// of it yet. git fetches go through the broker's fetch-only route (the
// insteadOf rewrite the wrapper installed); no credential is consulted,
// because there is none to find.
function ensureCheckout(repo) {
  const dir = repoCheckoutDir(repo);
  if (!dir) return '';
  if (fs.existsSync(path.join(dir, '.git'))) return dir;
  fs.mkdirSync(WORKSPACE_DIR, { recursive: true });
  log(`cloning https://github.com/${repo} (through the broker) into ${dir}`);
  const res = spawnSync('git', ['clone', `https://github.com/${repo}`, dir], {
    encoding: 'utf8', timeout: CLONE_TIMEOUT_MS,
    env: { ...process.env, GIT_TERMINAL_PROMPT: 0 },
  });
  if (res.error || res.status !== 0) {
    log(`clone failed (${res.error ? res.error.message : `exit ${res.status}`}); the task prompt's own clone step is the fallback`);
    return '';
  }
  return dir;
}

// The toolchain script's contract is exit 0 always (#7925): the failure it
// wants seen — pip cannot reach an index from this pod, whose egress is the
// broker and DNS only — is on stdout, in these stable outcome lines. Matched
// so the loss travels with the task's result instead of dying in this pod's
// log (#26382 review).
const TOOLCHAIN_LOST_RE = /proceeds without the declared tools|— none installed|python3 is not on PATH/;
// Test hook: the manifests pin the image's script; the suite substitutes a
// stub that prints a chosen outcome. Read at call time so a required module
// can be steered per test.
function toolchainScript() {
  return process.env.HIVE_CLANKER_TOOLCHAIN_SCRIPT || path.join(__dirname, 'repo-toolchain.sh');
}

// installRepoToolchain runs the repository's declared toolchain
// (bin/repo-toolchain.sh, <checkout>/.hive/tools) before the CLI starts, the
// same pre-task step the relay runs on its local path (#7925). It returns
// whether the declared tools were installed: false is reported with the
// task's result (toolchain_lost), so a repository whose checks need them does
// not lose them silently — this pod has no route to a package index.
function installRepoToolchain(dir) {
  if (!dir || !fs.existsSync(path.join(dir, '.hive', 'tools'))) return true;
  const script = toolchainScript();
  if (!fs.existsSync(script)) {
    log(`toolchain script ${script} is missing from the image; continuing without the declared tools`);
    return false;
  }
  log(`installing ${dir}'s declared toolchain before the task`);
  const res = spawnSync('bash', [script, dir], { encoding: 'utf8', timeout: TOOLCHAIN_TIMEOUT_MS });
  const text = String(res.stdout || '');
  for (const line of text.split('\n')) if (line.trim()) log(`  toolchain: ${line.trimEnd()}`);
  if (res.error || res.status !== 0) {
    log('toolchain install did not complete; continuing without the declared tools');
    return false;
  }
  return !TOOLCHAIN_LOST_RE.test(text);
}

// writeKnowledge puts the hive knowledge export where this pod's CLI reads
// it. The relay keeps it fresh and sends it with each claim, because the
// download needs a registration token this pod must never hold. The wrapper
// symlinked the backend's context names at $HOME/agent.md before this
// process started, so overwriting the file is enough.
function writeKnowledge(text) {
  if (typeof text !== 'string' || !text) return;
  const clipped = text.length > MAX_KNOWLEDGE_BYTES ? text.slice(0, MAX_KNOWLEDGE_BYTES) : text;
  const home = process.env.HOME || process.cwd();
  try { fs.writeFileSync(path.join(home, 'agent.md'), clipped); } catch (e) {
    log(`could not write the knowledge export: ${e.message}`);
  }
}

// stashLeftovers sets aside whatever the task left uncommitted, so the next
// task on this repository starts from a clean tree — the relay's
// preserveTaskLeftovers (#7790), moved to the pod that owns the checkout.
// STASH, never reset or clean: the leftovers are somebody's work. Best-effort
// like every sibling: spawnSync does not throw, so the exit is checked the
// way ensureCheckout and installRepoToolchain check theirs, and a stash that
// could not run says so instead of reporting success.
function stashLeftovers(repo, taskId) {
  const dir = repoCheckoutDir(repo);
  if (!dir) return;
  const status = spawnSync('git', ['-C', dir, 'status', '--porcelain', '--untracked-files=all'], { encoding: 'utf8', timeout: 15000 });
  if (status.error || status.status !== 0) {
    log(`could not read ${dir}'s status to stash leftovers (${status.error ? status.error.message : `exit ${status.status}`}); the tree stays as the task left it`);
    return;
  }
  if (!String(status.stdout || '').trim()) return;
  const stash = spawnSync('git', ['-C', dir, 'stash', 'push', '--include-untracked', '-m', `hive leftover ${taskId}`], { encoding: 'utf8', timeout: 60000 });
  if (stash.error || stash.status !== 0) {
    log(`could not stash ${taskId}'s uncommitted changes (${stash.error ? stash.error.message : `exit ${stash.status}`}); they stay in the tree for the next task to see`);
    return;
  }
  log(`stashed uncommitted changes left by ${taskId}`);
}

// The checkout of the run in flight, claimed SYNCHRONOUSLY at task start (the
// claim handler runs runOne's preparation without yielding), so the
// retirement's keep-set rebuild — same thread, same synchronous step as its
// removal — can never pull a tree out from under a task this pod just
// claimed while an earlier sweep's git reads were still in flight.
let runCheckoutDir = '';

// runCheckoutGitRead runs one read of the retirement's rule. Async like the
// relay's gitAsync: a sweep over a workspace of hundreds of checkouts must
// not stop this pod claiming its next task behind it. The pod holds no
// credential, so its whole environment is the agent's environment already;
// the fetch-only insteadOf rewrite the wrapper installed is what routes the
// call at the broker.
function runCheckoutGitRead(dir, args) {
  return new Promise((resolve, reject) => {
    execFile('git', ['-C', dir, ...args], {
      encoding: 'utf8', timeout: 15000,
      env: { ...process.env, GIT_TERMINAL_PROMPT: 0 },
    }, (err, stdout) => (err ? reject(err) : resolve(String(stdout || ''))));
  });
}

const checkoutRetirement = createCheckoutRetirement({
  root: WORKSPACE_DIR,
  runGit: runCheckoutGitRead,
  chmod: dir => new Promise((resolve, reject) => {
    execFile('chmod', ['-R', 'u+rwX', '--', dir], { encoding: 'utf8', timeout: 120000 }, err => (err ? reject(err) : resolve()));
  }),
  log,
  error: log,
});

// retirePushedCheckouts is this pod's half of #29083 step 3: after a task's
// leftovers are stashed — the one moment its trees are quiescent and the pod
// is between tasks — remove the checkouts that provably hold nothing that is
// not pushed. The leaving task's own checkout is kept (the next task on that
// repo is told to reuse it), and so is whatever this pod claimed while the
// sweep runs. Both key on the WORK repository (bundleWorkRepo): a #28829
// fix-repo task's checkout is the fix repository's, not the issue's. Not
// awaited, like the relay's: the claim loop keeps serving while the sweep's
// git reads run.
function retirePushedCheckouts(repo, taskId) {
  if (!RETIRE_CHECKOUTS_ON_EXIT) return;
  const leaving = repoCheckoutDir(repo);
  checkoutRetirement.sweep(`task ${taskId} exited`, () => {
    const keep = new Set();
    if (leaving) keep.add(leaving);
    if (runCheckoutDir) keep.add(runCheckoutDir);
    return keep;
  });
}

function validBundle(bundle) {
  return !!bundle && typeof bundle === 'object' &&
    typeof bundle.task_id === 'string' && bundle.task_id &&
    bundle.command && typeof bundle.command === 'object' &&
    typeof bundle.command.bin === 'string' && bundle.command.bin &&
    Array.isArray(bundle.command.args) && bundle.command.args.every((a) => typeof a === 'string') &&
    Number.isFinite(bundle.timeout_ms) && bundle.timeout_ms > 0;
}

// The run in flight, so a shutdown signal can stop the CLI and deliver its
// report rather than orphan a turn the relay would then fail on its watchdog.
let currentRun = null;
// Set by a shutdown signal: the main loop stops claiming, the run in flight
// is stopped and reported, then the process exits.
let stopping = false;

// runOne executes one claimed task end to end and reports it. Never throws:
// every failure is reported to the relay as the CLI's own would be, and the
// loop continues.
async function runOne(bundle) {
  const taskId = bundle.task_id;
  writeStatus('working', { task_id: taskId, task_gen: bundle.task_gen, repo: bundle.repo, number: bundle.number, result: 'working' });
  log(`task ${taskId} claimed (${bundle.repo || 'no repo'}#${bundle.number || '-'}); preparing`);
  // #29118 review: the run's checkout is the WORK repository's — a #28829
  // fix-repo task's prompt works the fix repository, not the issue's — so
  // the clone, the stash and the retirement's keep set all key on
  // bundleWorkRepo, exactly as the relay keys its own on taskWorkRepo.
  const workRepo = bundleWorkRepo(bundle);
  const checkout = validBundle(bundle) && workRepo ? ensureCheckout(workRepo) : '';
  // Claimed before anything yields (see runCheckoutDir): a sweep still
  // running from the previous task must spare this run's checkout. That is
  // repoCheckoutDir(workRepo), NOT ensureCheckout's return: a clone that
  // failed leaves this runner with no checkout, but the task prompt's own
  // fallback clone then builds the SAME directory while the run is live, and
  // the sweep must spare that too (#29118 review). Over-keeping a directory
  // that exists on no disk is harmless: the sweep enumerates the workspace,
  // not the keep set.
  runCheckoutDir = repoCheckoutDir(workRepo);
  // A toolchain this pod cannot install (no route to a package index) is
  // lost, not hidden: the flag travels with the result and the relay logs it.
  let toolchainLost = false;
  if (checkout) toolchainLost = !installRepoToolchain(checkout);
  writeKnowledge(bundle.knowledge);

  // The relay's cap travels with the claim; the env is only the fallback.
  const outputCap = Number.isFinite(bundle.max_output_bytes) && bundle.max_output_bytes > 0
    ? bundle.max_output_bytes : MAX_OUTPUT_BYTES;
  const output = boundedCapture(outputCap);
  let child = null;
  let timedOut = false;
  let startupTimedOut = false;
  let spawnError = null;
  let cancelTimer = null;
  let timeoutTimer = null;
  let startupTimer = null;

  const killChild = (signal) => {
    if (!child) return;
    // The CLI runs as its own process group (the detached spawn below): a
    // deadline or a revoke must take down everything it spawned, not just the
    // leader — a grandchild holding the stdio pipes would outlive the kill
    // and hold the report hostage until it exited on its own.
    if (child.pid) {
      try { process.kill(-child.pid, signal); return; } catch (_) { /* the group is already gone */ }
    }
    try { child.kill(signal); } catch (_) { /* already gone */ }
  };

  const report = async (code, signal) => {
    if (cancelTimer) clearInterval(cancelTimer);
    if (timeoutTimer) clearTimeout(timeoutTimer);
    if (startupTimer) clearTimeout(startupTimer);
    const buildBody = (text) => ({
      task_id: taskId,
      task_gen: bundle.task_gen,
      code: code === undefined ? null : code,
      signal: signal || null,
      timed_out: timedOut || startupTimedOut,
      // Which clock killed it: the relay books a silent startup differently
      // from a task that ran to its deadline.
      startup_timed_out: startupTimedOut,
      spawn_error: spawnError ? spawnError.message : null,
      output: text,
      // Only set when the declared tools were lost, so the wire stays quiet
      // for the repos that declared nothing.
      ...(toolchainLost ? { toolchain_lost: true } : {}),
    });
    // JSON escaping expands the text (newline, quote, backslash x2, ESC x6),
    // and the relay reads the result under its own cap plus 1MiB: fit the
    // ESCAPED body under that, dropping the oldest output first. A function,
    // not a one-shot loop, because a 413 below means the relay's limit
    // shrunk after the claim and the body must be fitted again, smaller.
    const fitResultBody = (budget) => {
      let outText = output.truncated()
        ? `[clanker-relay-task: captured output truncated to the last ${outputCap} bytes]\n${output.text()}`
        : output.text();
      let fitted = buildBody(outText);
      let wireSize = Buffer.byteLength(JSON.stringify(fitted));
      while (wireSize > budget && outText.length > 0) {
        const keep = Math.max(0, Math.floor(outText.length * (budget / wireSize) * 0.9));
        outText = `[clanker-relay-task: output trimmed to fit the relay's result limit]\n${outText.slice(outText.length - keep)}`;
        fitted = buildBody(outText);
        wireSize = Buffer.byteLength(JSON.stringify(fitted));
        if (keep === 0) break;
      }
      return fitted;
    };
    let wireBudget = outputCap + RESULT_OVERHEAD_BYTES;
    let body = fitResultBody(wireBudget);
    // The result must land: without it the relay's watchdog fails the task
    // after the grace window, so a transient broker hiccup is retried, and
    // only a real outage gives the task back the slow way.
    for (let attempt = 1; attempt <= RESULT_RETRIES; attempt += 1) {
      try {
        const res = await request('POST', '/relay/task/result', body);
        if (res.status === 200 || res.status === 409) {
          if (res.status === 409) log(`result for ${taskId} refused (no such claimed task); the relay already ended it`);
          return;
        }
        if (res.status === 413) {
          // The relay's read limit is smaller than the one the claim carried
          // (it restarts with a smaller cap, say). It names the limit to fit
          // under; without it, halve the budget. Never re-POST the identical
          // oversize body — that only burns the retries and ends the task
          // the slow way on the watchdog.
          const named = res.body && Number.isFinite(res.body.limit_bytes) ? res.body.limit_bytes : null;
          const nextBudget = named && named > 0 ? named : Math.floor(wireBudget / 2);
          if (nextBudget < wireBudget) {
            wireBudget = nextBudget;
            body = fitResultBody(wireBudget);
            log(`result for ${taskId} was oversize; refitted the body under ${wireBudget} bytes`);
            continue;
          }
        }
        log(`result for ${taskId} answered ${res.status}; retrying`);
      } catch (e) {
        log(`result for ${taskId} could not be delivered (attempt ${attempt}/${RESULT_RETRIES}): ${e.message}`);
      }
      await sleep(RESULT_RETRY_MS * attempt);
    }
    log(`giving up delivering the result for ${taskId}; the relay's watchdog will end the task`);
  };

  if (!validBundle(bundle)) {
    log('claim answer was not a usable task bundle; reporting a spawn failure');
    spawnError = new Error('the task bundle was malformed');
    await report(null, null);
    writeStatus('failed', { task_id: taskId, result: 'failed', reason: 'malformed task bundle' });
    return;
  }

  child = spawn(bundle.command.bin, bundle.command.args, {
    stdio: ['pipe', 'pipe', 'pipe'],
    cwd: WORKSPACE_DIR,
    env: { ...process.env, ...(bundle.env || {}) },
    // Own process group, so killChild's group kill reaches the CLI's own
    // children as well (see there).
    detached: true,
  });
  currentRun = {
    bundle,
    stop: () => {
      killChild('SIGTERM');
      setTimeout(() => killChild('SIGKILL'), 5000).unref();
    },
  };
  log(`running ${bundle.command.bin} (one-shot) for task ${taskId}`);
  const onOutput = (chunk) => {
    if (startupTimer) { clearTimeout(startupTimer); startupTimer = null; }
    output.append(chunk);
  };
  if (child.stdout) child.stdout.on('data', onOutput);
  if (child.stderr) child.stderr.on('data', onOutput);
  child.on('error', (err) => { spawnError = err; });

  // The deadlines the relay would enforce locally are enforced here: only
  // this process can kill the child. The relay keeps a backstop past these.
  timeoutTimer = setTimeout(() => {
    timedOut = true;
    killChild('SIGKILL');
  }, bundle.timeout_ms);
  if (bundle.startup_deadline_ms) {
    startupTimer = setTimeout(() => {
      startupTimedOut = true;
      killChild('SIGKILL');
    }, bundle.startup_deadline_ms);
  }
  // While the CLI runs, watch for the relay cancelling the task (a revoke, a
  // shutdown): this pod's only channel is the broker, and the only safe
  // reading of "the task is gone" is "stop the CLI". The poll names this
  // run's gen too, so the relay can tell it from a successor that reuses the
  // task_id (a revoke-and-retry inside this poll window) and answers
  // "cancelled" for the run that no longer is (hivecommons/hive#26382
  // review); the result POST carries the same pair.
  cancelTimer = setInterval(() => {
    request('GET', `/relay/task/status?task_id=${encodeURIComponent(taskId)}&task_gen=${encodeURIComponent(String(bundle.task_gen))}`)
      .then((res) => {
        if (res.body && res.body.cancelled === true) {
          log(`task ${taskId} was cancelled by the relay; stopping the CLI`);
          killChild('SIGTERM');
          setTimeout(() => killChild('SIGKILL'), 5000).unref();
        }
      })
      .catch(() => { /* the next round asks again */ });
  }, CANCEL_POLL_MS);
  cancelTimer.unref();

  // A one-shot child has no interactive input coming; close stdin once the
  // prompt the relay wrote has been delivered.
  if (child.stdin) {
    child.stdin.on('error', () => { /* a closed pipe is the CLI's exit to report */ });
    child.stdin.end(bundle.stdin || undefined);
  }

  const code = await new Promise((resolve) => {
    child.on('close', (c, signal) => resolve({ code: c, signal }));
  });
  currentRun = null;
  const failed = !!spawnError || timedOut || startupTimedOut || code.code !== 0 || code.signal;
  log(`task ${taskId} CLI exited (${spawnError ? spawnError.message : timedOut || startupTimedOut ? 'killed at its deadline' : `code ${code.code}${code.signal ? ` signal ${code.signal}` : ''}`})`);
  await report(code.code, code.signal);
  stashLeftovers(workRepo, taskId);
  retirePushedCheckouts(workRepo, taskId);
  writeStatus(failed ? 'failed' : 'done', {
    task_id: taskId, task_gen: bundle.task_gen,
    result: failed ? 'failed' : 'completed',
    reason: failed ? `CLI exit ${code.code}${code.signal ? ` signal ${code.signal}` : ''}` : undefined,
  });
}

async function main() {
  if (!BROKER_URL) {
    console.error('clanker-relay-task: HIVE_CLANKER_BROKER_URL is required (set by bin/clanker-relay-task.sh / the brokered relay manifests)');
    process.exit(2);
  }
  log(`task runner up: broker ${BROKER_URL}, workspace ${WORKSPACE_DIR}, worker ${WORKER_ID}`);
  // The wrapper mkdirs the workspace before starting this process; a pod that
  // lost it (a remounted emptyDir, a restarted pod) must not fail every task
  // with a spawn error the report would only name as a bare exit code.
  fs.mkdirSync(WORKSPACE_DIR, { recursive: true });
  writeStatus('waiting');
  let idleBackoffMs = POLL_MS;
  for (;;) {
    if (stopping) break;
    let res;
    try {
      res = await request('POST', '/relay/task/claim', { worker: WORKER_ID });
    } catch (e) {
      log(`claim failed: ${e.message}`);
      await sleep(idleBackoffMs);
      idleBackoffMs = Math.min(idleBackoffMs * 2, 60000);
      continue;
    }
    idleBackoffMs = POLL_MS;
    if (res.status === 204) {
      writeStatus('waiting');
      await sleep(POLL_MS);
      continue;
    }
    if (res.status !== 200) {
      log(`claim answered ${res.status}; retrying`);
      await sleep(POLL_MS);
      continue;
    }
    // A 200 is a claim: the relay has already marked the run claimed, so an
    // unusable bundle must be reported as a spawn failure (runOne does that)
    // rather than polled past, which would leave the task to the relay's
    // watchdog.
    const claimed = res.body && typeof res.body === 'object' ? res.body : {};
    try {
      await runOne(claimed);
    } catch (e) {
      // runOne reports its own failures; this is a bug guard, not a path.
      log(`task ${claimed.task_id} run raised: ${e.message}`);
      writeStatus('failed', { task_id: claimed.task_id, result: 'failed', reason: e.message });
    }
  }
  log('stopped; exiting');
  process.exit(0);
}

if (require.main === module) {
  const stop = (signal) => {
    log(`${signal}: stopping`);
    writeStatus('waiting');
    stopping = true;
    // A CLI mid-task is stopped and its exit is reported by the run's own
    // retry loop if the pod's grace period allows it; the relay's watchdog
    // ends the task the slow way otherwise. The pod is going away either way.
    if (currentRun) currentRun.stop();
    setTimeout(() => process.exit(0), 30000).unref();
  };
  process.on('SIGTERM', () => stop('SIGTERM'));
  process.on('SIGINT', () => stop('SIGINT'));
  main();
}

module.exports = {
  boundedCapture, repoCheckoutDir, validBundle, runOne, request, installRepoToolchain, stashLeftovers, WORKER_ID,
  // Test hook: the keep-set half of the retirement (what a sweep in flight
  // must spare), pinned where the clone-failure path leaves it (#29118
  // review). Not used by the runner itself.
  getRunCheckoutDir: () => runCheckoutDir,
};
