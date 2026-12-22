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
  RATE_LIMIT_MARKER_ARTIFACT, SWEEP_EVENTS, SWEEP_WINDOW_MINUTES, SWEEP_MIN_REMAINING, SWEEP_MAX_RERUNS,
  SWEEP_MAX_ARTIFACT_PAGES, markedRuns, sweepCandidates, sweep,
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

// --- The rate-limit sweep ---------------------------------------------------

const NOW = Date.parse('2026-12-22T15:10:00Z');
const minutesAgo = m => new Date(NOW - m * 60 * 1000).toISOString();
const marker = (runID, uploadedMinutesAgo, over = {}) => ({
  id: runID * 100, name: RATE_LIMIT_MARKER_ARTIFACT, expired: false,
  created_at: minutesAgo(uploadedMinutesAgo), workflow_run: { id: runID, head_sha: HEAD }, ...over,
});
// A policy run that failed as rate limited: its marker is uploaded after the
// latest attempt started.
const limitedRun = (id, startedMinutesAgo, over = {}) =>
  policyRun(id, 'failure', { run_started_at: minutesAgo(startedMinutesAgo), ...over });
const rateLimitError = () => Object.assign(new Error('API rate limit exceeded for installation.'),
  { status: 403, response: { headers: { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': '1' } } });

function sweepFixture({
  artifacts = [], runs = [], remaining = 900, limit = 1000, eventName = 'schedule', failRerunOf, failOn,
} = {}) {
  const state = { reruns: [], calls: [], artifactPages: [], runArgs: null };
  const fail = name => { if (failOn?.[name]) throw failOn[name]; };
  const github = {
    rest: {
      rateLimit: { get: async () => {
        state.calls.push('rate_limit');
        fail('rate_limit');
        return { data: { resources: { core: { remaining, limit, reset: NOW / 1000 + 600 } } } };
      } },
      actions: {
        listWorkflowRuns: 'runs',
        listArtifactsForRepo: async args => {
          state.calls.push('artifacts');
          fail('artifacts');
          assert.equal(args.name, RATE_LIMIT_MARKER_ARTIFACT);
          assert.equal(args.per_page, 100);
          state.artifactPages.push(args.page);
          return { data: { artifacts: structuredClone(artifacts.slice((args.page - 1) * 100, args.page * 100)) } };
        },
        reRunWorkflowFailedJobs: async args => {
          if (args.run_id === failRerunOf) throw rateLimitError();
          state.reruns.push(args.run_id);
          return { data: {} };
        },
      },
    },
    paginate: async (method, args) => {
      state.calls.push(method);
      fail(method);
      assert.equal(method, 'runs');
      state.runArgs = args;
      return structuredClone(runs);
    },
  };
  return { github, context: { repo, eventName, payload: {} }, now: () => NOW, env: {}, state };
}

test('the sweep re-runs a policy run that failed as rate limited, newest first', async () => {
  const f = sweepFixture({
    artifacts: [marker(7, 50), marker(9, 20)],
    runs: [limitedRun(7, 55), limitedRun(9, 25)],
  });
  const message = await sweep(f);
  assert.deepEqual(f.state.reruns, [9, 7]);
  assert.equal(message, `Swept rate-limited ${POLICY_CHECK_NAME} runs: re-ran run 9, run 7`);
  // The free budget read, one artifact listing, one run listing: nothing per run.
  assert.deepEqual(f.state.calls, ['rate_limit', 'artifacts', 'runs']);
  assert.equal(f.state.runArgs.workflow_id, POLICY_WORKFLOW_FILE);
  assert.equal(f.state.runArgs.status, 'failure');
  assert.equal(f.state.runArgs.created, `>=${minutesAgo(SWEEP_WINDOW_MINUTES)}`);
  for (const eventName of SWEEP_EVENTS) {
    const again = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)], eventName });
    await sweep(again);
    assert.deepEqual(again.state.reruns, [7]);
  }
});

test('the sweep re-runs nothing while the budget is under its floor, and reads nothing else', async () => {
  for (const remaining of [0, SWEEP_MIN_REMAINING - 1]) {
    const f = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)], remaining });
    const message = await sweep(f);
    assert.match(message, new RegExp(`^Nothing swept: ${remaining} API requests left of 1000, under the floor of ${SWEEP_MIN_REMAINING}; ` +
      'the budget resets at 2026-12-22T15:20:00.000Z'));
    assert.deepEqual(f.state.reruns, []);
    assert.deepEqual(f.state.calls, ['rate_limit']);
  }
  // Exactly at the floor it runs.
  const atFloor = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)], remaining: SWEEP_MIN_REMAINING });
  await sweep(atFloor);
  assert.deepEqual(atFloor.state.reruns, [7]);
  // An unreadable budget is not "plenty".
  const unknown = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)] });
  unknown.github.rest.rateLimit.get = async () => ({ data: {} });
  assert.match(await sweep(unknown), /^Nothing swept: unknown API requests left of unknown/);
  assert.deepEqual(unknown.state.reruns, []);
});

test('the sweep only re-runs a marked, still-failed PR-event policy run with attempts left', async () => {
  const stay = async (over, reason) => {
    const f = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)], ...over });
    const message = await sweep(f);
    assert.deepEqual(f.state.reruns, [], reason);
    assert.match(message, /^Nothing swept/, reason);
    return f;
  };
  // A failed run with no marker failed on a verdict of its own.
  await stay({ artifacts: [marker(8, 50)] }, 'unmarked run');
  // A marker from an earlier attempt: the latest attempt failed for another reason.
  await stay({ runs: [limitedRun(7, 40, { run_attempt: 2 })] }, 'marker older than the latest attempt');
  await stay({ runs: [limitedRun(7, 55, { run_started_at: undefined })] }, 'attempt start unknown');
  // The re-run budget is shared with the status-event path and is bounded.
  for (const attempt of [MAX_POLICY_RUN_ATTEMPTS, MAX_POLICY_RUN_ATTEMPTS + 1, undefined, '1']) {
    await stay({ runs: [limitedRun(7, 55, { run_attempt: attempt })] }, `attempt ${attempt}`);
  }
  // Already green, re-running, another workflow file, a merge-group run.
  await stay({ runs: [limitedRun(7, 55, { conclusion: 'success' })] }, 'succeeded');
  await stay({ runs: [limitedRun(7, 55, { status: 'in_progress', conclusion: null })] }, 'in progress');
  await stay({ runs: [limitedRun(7, 55, { path: '.github/workflows/feedback.yml' })] }, 'another workflow');
  await stay({ runs: [limitedRun(7, 55, { event: 'merge_group' })] }, 'merge group');
  // Expired, misnamed, malformed and out-of-window markers mark nothing, and
  // with no marker in the window the run listing is never read.
  for (const artifact of [
    marker(7, 50, { expired: true }),
    marker(7, 50, { name: 'native-queue-rate-limited-other' }),
    marker(7, 50, { workflow_run: null }),
    marker(7, 50, { workflow_run: { id: '7' } }),
    marker(7, 50, { created_at: 'yesterday' }),
    marker(7, SWEEP_WINDOW_MINUTES + 1),
  ]) {
    const f = await stay({ artifacts: [artifact], runs: [limitedRun(7, SWEEP_WINDOW_MINUTES + 5)] }, JSON.stringify(artifact));
    assert.deepEqual(f.state.calls, ['rate_limit', 'artifacts']);
  }
  // The last attempt with budget is still re-run, on its own newer marker.
  const last = sweepFixture({
    artifacts: [marker(7, 50), marker(7, 10)],
    runs: [limitedRun(7, 12, { run_attempt: MAX_POLICY_RUN_ATTEMPTS - 1 })],
  });
  await sweep(last);
  assert.deepEqual(last.state.reruns, [7]);
  assert.deepEqual([...markedRuns([marker(7, 10), marker(7, 50)], NOW)], [[7, NOW - 10 * 60 * 1000]]);
  assert.deepEqual(sweepCandidates(new Map(), [limitedRun(7, 55)]), []);
});

test('the sweep is capped per pass and says how many wait', async () => {
  const ids = Array.from({ length: SWEEP_MAX_RERUNS + 3 }, (_, i) => i + 1);
  const f = sweepFixture({ artifacts: ids.map(id => marker(id, 50)), runs: ids.map(id => limitedRun(id, 55)) });
  const message = await sweep(f);
  assert.equal(f.state.reruns.length, SWEEP_MAX_RERUNS);
  assert.deepEqual(f.state.reruns, ids.slice(3).reverse());
  assert.match(message, /; 3 more wait for the next sweep$/);
});

test('the sweep reads a bounded number of marker pages', async () => {
  const many = Array.from({ length: 100 * (SWEEP_MAX_ARTIFACT_PAGES + 1) }, (_, i) => marker(i + 1, 50));
  const f = sweepFixture({ artifacts: many, runs: [limitedRun(1, 55)] });
  await sweep(f);
  assert.deepEqual(f.state.artifactPages, Array.from({ length: SWEEP_MAX_ARTIFACT_PAGES }, (_, i) => i + 1));
  // A short page ends the listing.
  const few = sweepFixture({ artifacts: [marker(1, 50)], runs: [limitedRun(1, 55)] });
  await sweep(few);
  assert.deepEqual(few.state.artifactPages, [1]);
});

test('a rate limit met by the sweep ends the pass quietly; any other failure is not swallowed', async () => {
  // Refused on the second re-run: the first stands and the pass reports it.
  const partial = sweepFixture({
    artifacts: [marker(7, 50), marker(9, 20)], runs: [limitedRun(7, 55), limitedRun(9, 25)], failRerunOf: 7,
  });
  const message = await sweep(partial);
  assert.deepEqual(partial.state.reruns, [9]);
  assert.match(message, /^Sweep stopped by a GitHub API rate limit \(API rate limit exceeded for installation\.\): re-ran run 9; the next sweep continues$/);
  for (const call of ['rate_limit', 'artifacts', 'runs']) {
    const limited = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)], failOn: { [call]: rateLimitError() } });
    assert.match(await sweep(limited), /^Sweep stopped by a GitHub API rate limit .*: nothing re-run; the next sweep continues$/);
    assert.deepEqual(limited.state.reruns, []);
    const broken = sweepFixture({
      artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)],
      failOn: { [call]: Object.assign(new Error('boom'), { status: 502 }) },
    });
    await assert.rejects(sweep(broken), /boom/);
  }
});

test('the sweep honours the switch and refuses other events', async () => {
  const off = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)] });
  const message = await sweep({ ...off, env: { [SWITCH_ENV]: SWITCH_OFF } });
  assert.equal(message, `Would re-run (${SWITCH_ENV}=${SWITCH_OFF}, nothing re-run): run 7`);
  assert.deepEqual(off.state.reruns, []);
  for (const eventName of ['status', 'pull_request', 'push']) {
    const other = sweepFixture({ artifacts: [marker(7, 50)], runs: [limitedRun(7, 55)], eventName });
    assert.equal(await sweep(other), `Nothing swept: unsupported event ${eventName}`);
    assert.deepEqual(other.state.calls, []);
  }
});
