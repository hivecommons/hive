// Execute the deployed inline watchdog with a fake GitHub API and clock.
const { readFileSync } = require('node:fs');
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { join } = require('node:path');

const workflow = readFileSync(join(__dirname, '../workflows/ci-runner-canary.yml'), 'utf8');
const script = workflow.split('          script: |\n')[1]
  .split('\n  report:')[0].replace(/^            /gm, '');
const reportScript = workflow.split('          script: |\n')[2].replace(/^            /gm, '');
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const now = Date.parse('2026-10-27T13:31:30Z');
const ago = minutes => new Date(now - minutes * 60_000).toISOString();

async function failuresFor(jobs) {
  const failures = [];
  const github = {
    rest: { actions: { listWorkflowRunsForRepo: 'runs', listJobsForWorkflowRun: 'jobs' } },
    paginate: async (endpoint, args) => endpoint === 'runs'
      ? [{ id: 1, created_at: ago(23), html_url: 'https://example.test/run/1' }]
      : args.run_id === 1 ? jobs : [{ name: 'canary (1)', status: 'completed' }],
  };
  await new AsyncFunction('github', 'context', 'core', 'process', 'Date', script)(
    github, { repo: { owner: 'test', repo: 'test' }, runId: 2 },
    { info() {}, warning() {}, setOutput() {}, setFailed: message => failures.push(message) },
    { env: { CANARY_PICKUP_MINUTES: '10', QUEUE_STALL_MINUTES: '15', QUEUE_ZOMBIE_HOURS: '6' } },
    class extends Date { static now() { return now; } },
  );
  return failures;
}

test('old run with a newly eligible downstream job is healthy', async () => {
  assert.deepEqual(await failuresFor([{ status: 'queued', created_at: ago(2) }]), []);
});

test('a job queued beyond the threshold still raises the alarm', async () => {
  assert.equal((await failuresFor([{ status: 'queued', created_at: ago(16) }])).length, 1);
});

// #26525: LKE canaries passed while OKE jobs waited, and nothing said so.
test('the alarm names the runner pool that is backed up', async () => {
  const [message] = await failuresFor([
    { status: 'queued', created_at: ago(16), labels: ['hive-runners-oke'] },
    { status: 'queued', created_at: ago(18), labels: ['hive-runners-oke'] },
    { status: 'queued', created_at: ago(2), labels: ['hive-runners-lke'] },
  ]);
  assert.match(message, /waiting on `hive-runners-oke` \(2 job\(s\), oldest 18m\)$/);
});

test('labels that are not plain names never reach the message', async () => {
  const [message] = await failuresFor([
    { status: 'queued', created_at: ago(16), labels: ['`@someone` [x](https://evil.test)'] },
  ]);
  assert.match(message, /waiting on `unknown` \(1 job\(s\), oldest 16m\)$/);
});

async function issueBodyFor(watchdogFailures) {
  let body;
  const github = {
    rest: {
      actions: { listJobsForWorkflowRun: 'jobs' },
      issues: { listForRepo: async () => ({ data: [] }), create: async issue => { body = issue.body; } },
    },
    paginate: async () => [{ name: 'watchdog', conclusion: 'failure', steps: [] }],
  };
  await new AsyncFunction('github', 'context', 'process', reportScript)(
    github, { repo: { owner: 'test', repo: 'test' }, runId: 2, serverUrl: 'https://example.test' },
    { env: { CANARY_RESULT: 'success', WATCHDOG_RESULT: 'failure', WATCHDOG_FAILURES: watchdogFailures } },
  );
  return body;
}

test('the tracking issue carries the watchdog reason', async () => {
  assert.match(await issueBodyFor(JSON.stringify(['waiting on `hive-runners-oke`'])),
    /\n- watchdog reason: waiting on `hive-runners-oke`\n/);
});

// #28868: an LKE outage needs the mirror of the OKE advice — the runbook
// lever that keeps new runs flowing on the healthy pool.
test('the tracking issue says how to route runs to OKE while LKE is repaired', async () => {
  const body = await issueBodyFor(JSON.stringify(['4/4 canary job(s) on `hive-runners-lke` not picked up by a runner within 10 minutes']));
  assert.match(body, /To send new runs to OKE meanwhile, raise `HIVE_RUNNER_OKE_SHARE` to 100/);
  assert.match(body, /set-share\.sh 100/);
});

test('a watchdog that died without output still opens the issue', async () => {
  assert.match(await issueBodyFor(''), /\*\*watchdog\*\*/);
});

test('completed and running jobs do not raise the alarm', async () => {
  assert.deepEqual(await failuresFor([
    { status: 'completed', created_at: ago(23) },
    { status: 'in_progress', created_at: ago(20) },
  ]), []);
});

// Runs the watchdog on a clock that sleep() moves, with canary jobs whose
// state depends on the minutes passed, and returns its outputs.
async function watchdogOutputs(canariesAt) {
  let clock = now;
  const outputs = {};
  const github = {
    rest: { actions: { listWorkflowRunsForRepo: 'runs', listJobsForWorkflowRun: 'jobs' } },
    paginate: async endpoint => endpoint === 'runs' ? [] : canariesAt((clock - now) / 60_000),
  };
  await new AsyncFunction('github', 'context', 'core', 'process', 'Date', 'setTimeout', script)(
    github, { repo: { owner: 'test', repo: 'test' }, runId: 2 },
    { info() {}, warning() {}, setOutput: (name, value) => { outputs[name] = value; }, setFailed() {} },
    { env: { CANARY_PICKUP_MINUTES: '10', CANARY_FINISH_MINUTES: '10', QUEUE_STALL_MINUTES: '15', QUEUE_ZOMBIE_HOURS: '6' } },
    class extends Date { static now() { return clock; } },
    (resolve, ms) => { clock += ms; resolve(); },
  );
  return outputs;
}

// 2026-12-25: both pools died and every canary job stayed queued.
test('canary jobs no runner picks up are reported as a failed canary', async () => {
  const outputs = await watchdogOutputs(() => [1, 2, 3, 4].map(n => ({ name: `canary (${n})`, status: 'queued' })));
  assert.equal(outputs.canary_result, 'failure');
  assert.match(outputs.failures, /4\/4 canary job\(s\) on `unknown` not picked up by a runner within 10 minutes/);
});

// #28868: the canary pickup failure is the one failure mode that always
// names a pool (the canaries' own labels), so the tracking issue's "start
// with the pool in the watchdog reason" must land on it.
test('a canary pickup failure names the pool it waited for', async () => {
  const outputs = await watchdogOutputs(() => [1, 2, 3, 4].map(n =>
    ({ name: `canary (${n})`, status: 'queued', labels: ['hive-runners-lke'] })));
  assert.match(outputs.failures, /4\/4 canary job\(s\) on `hive-runners-lke` not picked up by a runner within 10 minutes/);
});

test('the canary result is read after the jobs finish', async () => {
  const canariesFinishing = conclusion => minutes => [minutes < 3
    ? { name: 'canary (1)', status: 'in_progress', conclusion: null }
    : { name: 'canary (1)', status: 'completed', conclusion }];
  assert.equal((await watchdogOutputs(canariesFinishing('success'))).canary_result, 'success');
  assert.equal((await watchdogOutputs(canariesFinishing('failure'))).canary_result, 'failure');
});
