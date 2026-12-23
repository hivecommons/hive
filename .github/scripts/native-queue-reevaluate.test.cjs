'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const os = require('node:os');
const path = require('node:path');
const {
  HIVE_CREATOR_ENV, HIVE_GATE_CONFIG_ENV, POLICY_CHECK_NAME, EVIDENCE_TIMEOUT_PREFIX, EvidenceTimeout, PendingEvidence,
} = require('./native-queue-policy.cjs');
const {
  MAX_POLICY_RUN_ATTEMPTS, POLICY_WORKFLOW_FILE, POLICY_WORKFLOW_PATH, SWITCH_ENV, SWITCH_OFF,
  switchedOff, decide, reevaluate,
} = require('./native-queue-reevaluate.cjs');

// Hermetic: the creator comes from the variable alone, never from the
// checked-in config of whatever checkout runs the test.
const HIVE_LOGIN = 'hive-gate[bot]';
process.env[HIVE_CREATOR_ENV] = HIVE_LOGIN;
process.env[HIVE_GATE_CONFIG_ENV] = path.join(os.tmpdir(), `native-queue-reevaluate-test-${process.pid}-missing.json`);
delete process.env[SWITCH_ENV];

const sha = n => n.toString(16).padStart(40, '0');
const HEAD = sha(11);
const VERIFY = 'verify PR contents';
const repo = { owner: 'acme', repo: 'widget' };
const status = (id, state, over = {}) => ({
  id, context: VERIFY, state, creator: { login: HIVE_LOGIN, id: 4242 }, ...over,
});
const policyRun = (id, conclusion, over = {}) => ({
  id, head_sha: HEAD, path: POLICY_WORKFLOW_PATH, event: 'pull_request',
  status: 'completed', conclusion, run_attempt: 1, ...over,
});
// The annotation core.setFailed leaves on the policy job for an expired wait.
const timeoutMessage = new EvidenceTimeout(20, new PendingEvidence(`Missing ${VERIFY} on ${HEAD}`)).message;
const annotation = (message, level = 'failure') => ({ annotation_level: level, message });

function fixture({ statuses = [status(1, 'success')], runs = [], annotations = [], jobs, payload = {}, eventName = 'status' } = {}) {
  const state = { statuses, runs, annotations, reruns: [], calls: [] };
  const github = {
    rest: {
      repos: { listCommitStatusesForRef: 'statuses' },
      checks: { listAnnotations: 'annotations' },
      actions: {
        listWorkflowRuns: 'runs', listJobsForWorkflowRun: 'jobs',
        reRunWorkflowFailedJobs: async args => { state.reruns.push(args); return { data: {} }; },
      },
    },
    paginate: async (method, args) => {
      state.calls.push(method);
      if (method === 'statuses') {
        assert.equal(args.ref, HEAD);
        return structuredClone(state.statuses);
      }
      if (method === 'runs') {
        assert.equal(args.workflow_id, POLICY_WORKFLOW_FILE);
        assert.equal(args.head_sha, HEAD);
        return structuredClone(state.runs);
      }
      if (method === 'jobs') {
        assert.equal(args.filter, 'latest');
        return jobs ? structuredClone(jobs) : [{ id: args.run_id * 10, name: POLICY_CHECK_NAME, conclusion: 'failure' }];
      }
      assert.equal(method, 'annotations');
      return structuredClone(state.annotations);
    },
  };
  const context = { repo, eventName, payload: { context: VERIFY, state: 'success', sha: HEAD, ...payload } };
  return { github, context, state };
}

test('a cancelled or timed-out policy run is re-run once the hive status is green on its head', async () => {
  for (const conclusion of ['cancelled', 'timed_out']) {
    const f = fixture({ runs: [policyRun(7, conclusion)] });
    const message = await reevaluate(f);
    assert.deepEqual(f.state.reruns, [{ ...repo, run_id: 7 }]);
    assert.match(message, new RegExp(`^Re-running ${POLICY_CHECK_NAME}: run 7 ended ${conclusion} on ${HEAD}`));
    // No job or annotation read is needed to know a cancelled run has no verdict.
    assert.deepEqual(f.state.calls, ['statuses', 'runs']);
  }
});

test('a failure is re-run only when the policy job failed on an expired evidence wait', async () => {
  assert.ok(timeoutMessage.startsWith(EVIDENCE_TIMEOUT_PREFIX));
  const expired = fixture({ runs: [policyRun(7, 'failure')], annotations: [annotation(timeoutMessage)] });
  assert.match(await reevaluate(expired), /^Re-running native-queue-policy: run 7 failed on an expired evidence wait/);
  assert.deepEqual(expired.state.reruns, [{ ...repo, run_id: 7 }]);

  // A verdict on the PR is not a late provider: nothing is re-run.
  for (const annotations of [
    [],
    [annotation('changelog-fragment-guard: failure on ' + HEAD + ' (per-PR provider verdict)')],
    [annotation('#1 is a draft; not eligible for admission')],
    [annotation(timeoutMessage, 'warning')],
    [{ annotation_level: 'failure' }],
  ]) {
    const verdict = fixture({ runs: [policyRun(7, 'failure')], annotations });
    assert.match(await reevaluate(verdict), /^Nothing to re-evaluate: run 7 concluded failure for a reason of its own/);
    assert.deepEqual(verdict.state.reruns, []);
  }

  // The marker must be on the policy job's own failed check, not another job.
  for (const jobs of [
    [{ id: 70, name: 'another job', conclusion: 'failure' }],
    [{ id: 70, name: POLICY_CHECK_NAME, conclusion: 'success' }],
    [],
  ]) {
    const other = fixture({ runs: [policyRun(7, 'failure')], annotations: [annotation(timeoutMessage)], jobs });
    assert.match(await reevaluate(other), /^Nothing to re-evaluate/);
    assert.deepEqual(other.state.reruns, []);
    assert.ok(!other.state.calls.includes('annotations'));
  }
});

test('only the newest PR-event policy run on the exact head decides', async () => {
  // An older cancelled run under a newer success: the check is green already.
  const green = fixture({ runs: [policyRun(7, 'cancelled'), policyRun(9, 'success')] });
  assert.match(await reevaluate(green), /run 9 already succeeded/);
  assert.deepEqual(green.state.reruns, []);

  // A newer cancelled run over an older success is the one the PR shows.
  const red = fixture({ runs: [policyRun(9, 'cancelled'), policyRun(7, 'success')] });
  await reevaluate(red);
  assert.deepEqual(red.state.reruns, [{ ...repo, run_id: 9 }]);

  // A run that is still going reads the status itself.
  for (const state of ['queued', 'in_progress']) {
    const running = fixture({ runs: [policyRun(7, 'cancelled'), policyRun(9, null, { status: state })] });
    assert.match(await reevaluate(running), new RegExp(`run 9 is ${state}: it reads the status itself`));
    assert.deepEqual(running.state.reruns, []);
  }

  // Runs of another head, another workflow file or a merge group never count.
  const foreign = fixture({ runs: [
    policyRun(9, 'cancelled', { head_sha: sha(12) }),
    policyRun(8, 'cancelled', { path: '.github/workflows/feedback.yml' }),
    policyRun(7, 'cancelled', { event: 'merge_group' }),
  ] });
  assert.match(await reevaluate(foreign), new RegExp(`no ${POLICY_CHECK_NAME} run on ${HEAD}`));
  assert.deepEqual(foreign.state.reruns, []);
});

test('the re-run budget is bounded per run', async () => {
  const last = fixture({ runs: [policyRun(7, 'cancelled', { run_attempt: MAX_POLICY_RUN_ATTEMPTS - 1 })] });
  await reevaluate(last);
  assert.deepEqual(last.state.reruns, [{ ...repo, run_id: 7 }]);
  for (const attempt of [MAX_POLICY_RUN_ATTEMPTS, MAX_POLICY_RUN_ATTEMPTS + 1, undefined, '1']) {
    const spent = fixture({ runs: [policyRun(7, 'cancelled', { run_attempt: attempt })] });
    assert.match(await reevaluate(spent), /the re-run budget of \d+ attempts is spent/);
    assert.deepEqual(spent.state.reruns, []);
  }
});

test('only the configured hive bot turning verify PR contents green re-runs anything', async () => {
  const cancelled = () => [policyRun(7, 'cancelled')];
  // Other contexts and states are ignored from the payload, with no API read.
  for (const payload of [{ context: 'tide' }, { context: 'PR Type' }, { state: 'failure' }, { state: 'pending' }, { sha: 'v6' }, { sha: undefined }]) {
    const f = fixture({ runs: cancelled(), payload });
    assert.match(await reevaluate(f), /^Nothing to re-evaluate/);
    assert.deepEqual(f.state.reruns, []);
    assert.deepEqual(f.state.calls, []);
  }
  // The payload is not trusted: the API must show the bot's own newest status green.
  for (const statuses of [
    [],
    [status(1, 'success', { creator: { login: 'github-actions[bot]', id: 41898282 } })],
    [status(1, 'success'), status(2, 'pending')],
    [status(1, 'success', { context: 'DCO' })],
  ]) {
    const f = fixture({ runs: cancelled(), statuses });
    assert.match(await reevaluate(f), /^Nothing to re-evaluate: no green hive verify PR contents status/);
    assert.deepEqual(f.state.reruns, []);
    assert.ok(!f.state.calls.includes('runs'));
  }
  // Red again by the time it is read: not green evidence, nothing re-run.
  const red = fixture({ runs: cancelled(), statuses: [status(1, 'success'), status(2, 'failure')] });
  assert.match(await reevaluate(red), /^Nothing to re-evaluate: no green hive verify PR contents status .*status: failure/);
  assert.deepEqual(red.state.reruns, []);
  // An API failure is not swallowed as "nothing to do".
  const broken = fixture({ runs: cancelled() });
  broken.github.paginate = async () => { throw Object.assign(new Error('boom'), { status: 502 }); };
  await assert.rejects(reevaluate(broken), /boom/);
  // Any other event is refused.
  const push = fixture({ runs: cancelled(), eventName: 'pull_request' });
  assert.match(await reevaluate(push), /unsupported event pull_request/);
  assert.deepEqual(push.state.reruns, []);
});

test('an unconfigured hive provider re-runs nothing', async () => {
  const saved = process.env[HIVE_CREATOR_ENV];
  delete process.env[HIVE_CREATOR_ENV];
  try {
    const f = fixture({ runs: [policyRun(7, 'cancelled')] });
    assert.match(await reevaluate(f), /hive status provider is not configured/);
    assert.deepEqual(f.state.reruns, []);
    assert.deepEqual(f.state.calls, []);
  } finally {
    process.env[HIVE_CREATOR_ENV] = saved;
  }
});

test('the switch reports the decision without re-running', async () => {
  const f = fixture({ runs: [policyRun(7, 'cancelled')] });
  const message = await reevaluate({ ...f, env: { [SWITCH_ENV]: ' OFF ' } });
  assert.match(message, new RegExp(`^Would re-run \\(${SWITCH_ENV}=${SWITCH_OFF}, nothing re-run\\): run 7 ended cancelled`));
  assert.deepEqual(f.state.reruns, []);
  assert.equal(switchedOff({ [SWITCH_ENV]: 'on' }), false);
  assert.equal(switchedOff({}), false);
  assert.equal(switchedOff(undefined), false);
  // decide never writes, whatever the switch says.
  assert.deepEqual(await decide(f), { rerun: 7, reason: `run 7 ended cancelled on ${HEAD} before the evidence landed` });
  assert.deepEqual(f.state.reruns, []);
});
