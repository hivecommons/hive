'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {
  ACTIONS_APP_ID, DCO_APP_ID, POLICY_CHECKS, BUILD_CHECKS,
  PendingEvidence, membersForGroup, assertEligible, evidenceForHead, closedNoop, evaluate,
  isTransientAPIError, isCosmeticLabelFlip, replayLastVerdict,
  HOLD_LABEL, HELD_VERDICT_PREFIX, holdLabels, isHeldVerdict,
  ProviderUnavailable, ProviderVerdict, PROVIDER_VERDICT_NOTE, SIGNOFF_RULE_HINT, FORWARD_MERGE, FORWARD_MERGE_V7, FORWARD_MERGE_HEAD, PROW,
  DCO_ENUMERATION_SUMMARY_PREFIX,
  DCO_ENUMERATION_SUMMARY_FALLBACK,
  DCO_PROVIDER_UNAVAILABLE_TEXT,
  DCO_PROVIDER_RUNBOOK,
  PR_EVENTS, LEGACY_VERIFIER_EVENTS, HIVE_STATUS_CHECKS, HIVE_CREATOR_ENV, POLICY_CHECK_SOURCE,
  HIVE_GATE_CONFIG_ENV, HIVE_GATE_CONFIG_DEFAULT,
  hiveGateConfigPath, hiveCreatorLoginFromConfig, hiveCreatorLogin, assertHiveStatus, assertEvidence,
  HIVE_UNRECORDED_PREFIX, hiveRecordingFailure, EvidenceTimeout, EVIDENCE_TIMEOUT_PREFIX,
  EVIDENCE_WAIT_MINUTES, EVIDENCE_POLL_SECONDS, waitForEvidence,
  EVIDENCE_POLL_BACKOFF, pollDelayMs, RateLimited, RateLimitExhausted, RATE_LIMIT_PREFIX, RATE_LIMIT_PRIMARY,
  RATE_LIMIT_SECONDARY, RATE_LIMIT_DEFAULT_WAIT_SECONDS, RATE_LIMIT_RESET_PAD_SECONDS, rateLimitOf, isRateLimitError,
  assertActionsProvenance,
} = require('./native-queue-policy.cjs');

// Hermetic: the workflow sets the variable from a repository variable and, on
// fork runs, it is empty. The checked-in config is always present in a
// checkout, so point the config path at a file that never exists unless a
// case supplies its own (withGateConfig); cases that mean "not configured"
// then have no source at all.
const MISSING_CONFIG = path.join(os.tmpdir(), `native-queue-policy-test-${process.pid}-missing.json`);
delete process.env[HIVE_CREATOR_ENV];
process.env[HIVE_GATE_CONFIG_ENV] = MISSING_CONFIG;

const sha = n => n.toString(16).padStart(40, '0');
// App 1861 check run 125732155592 on #16378, head 1989d20aa8d0d92cce761786ac05825aef1d9d3a.
const unavailableSummary = DCO_ENUMERATION_SUMMARY_PREFIX + '\n\n' +
  'GitHub returned 250 commits from the REST API, so the app attempted to retrieve the full list through GraphQL before evaluating the pull request. ' +
  DCO_ENUMERATION_SUMMARY_FALLBACK + '\n\nHTTP status: unknown\nGitHub request ID: unavailable';
const group = {
  base_sha: sha(1), head_sha: sha(4), base_ref: 'refs/heads/v5',
  head_ref: 'refs/heads/gh-readonly-queue/v5/pr-2-example',
};
const entries = [
  { id: 'one', position: 1, baseCommit: { oid: sha(1) }, headCommit: { oid: sha(3) },
    pullRequest: { number: 1, headRefOid: sha(11), baseRefName: 'v5' } },
  { id: 'two', position: 2, baseCommit: { oid: sha(3) }, headCommit: { oid: sha(4) },
    pullRequest: { number: 2, headRefOid: sha(12), baseRefName: 'v5' } },
];
const clone = x => structuredClone(x);
const eligible = n => ({
  number: n, state: 'open', draft: false, head: { sha: sha(10 + n) },
  base: { ref: 'v5' }, labels: [],
});

function checks(head, definitions = { ...POLICY_CHECKS, ...BUILD_CHECKS }) {
  return Object.entries(definitions).map(([name, source], index) => ({
    id: 100 + index, name, head_sha: head, status: 'completed', conclusion: 'success',
    app: { id: source ? ACTIONS_APP_ID : DCO_APP_ID },
    check_suite: { id: 10000 + index },
    details_url: `https://github.com/acme/widget/actions/runs/${1000 + index}/job/1`,
  }));
}

function fixture(eventName = 'merge_group') {
  const state = {
    queue: clone(entries), prs: [eligible(1), eligible(2)], seen: [], reviews: [],
    runs: new Map([1, 2].map(n => [sha(10 + n), checks(sha(10 + n))])),
    ancestry: 'ahead', ref: group.head_sha, queueReads: 0, prReads: 0, reviewReads: 0,
    statuses: [], statusReads: 0,
  };
  const github = {
    rest: {
      checks: { listForRef: 'checks' }, pulls: {
        get: async ({ pull_number: n }) => {
          state.prReads++;
          if (state.prReads === state.holdOnPRRead) state.prs[n - 1].labels = [{ name: 'hold' }];
          return { data: clone(state.prs[n - 1]) };
        },
        listReviews: 'reviews',
      },
      actions: {
        listJobsForWorkflowRun: 'jobs',
        getWorkflowRun: async ({ run_id: id }) => {
          const definition = [...Object.entries(POLICY_CHECKS), ...Object.entries(BUILD_CHECKS)][id - 1000];
          const source = definition[1];
          return { data: {
            id, check_suite_id: id + 9000,
            path: state.badWorkflow || `.github/workflows/${source[0]}`,
            event: definition[0] === 'verify PR contents' && state.verifierEvent ? state.verifierEvent : source[1][0],
            head_sha: state.workflowHead,
          } };
        },
      },
      repos: { listCommitStatusesForRef: 'statuses', compareCommitsWithBasehead: async ({ basehead }) => {
        state.seen.push(basehead);
        return { data: { status: state.ancestry, merge_base_commit: { sha: basehead.split('...')[0] } } };
      } },
      git: { getRef: async () => ({ data: { object: { sha: state.ref } } }) },
    },
    paginate: async (method, args) => {
      if (method === 'jobs') {
        const index = args.run_id - 1000;
        const [name] = [...Object.entries(POLICY_CHECKS), ...Object.entries(BUILD_CHECKS)][index];
        return [{
          id: 100000 + index, run_id: args.run_id, name, head_sha: state.workflowHead,
          check_run_url: `https://api.github.com/repos/acme/widget/check-runs/${100 + index}`,
          status: 'completed', conclusion: 'success',
        }];
      }
      if (method === 'statuses') {
        state.statusReads++;
        return clone(state.statuses);
      }
      if (method === 'checks') {
        state.workflowHead = args.ref;
        return clone(state.runs.get(args.ref));
      }
      state.reviewReads++;
      if (state.reviewReads === state.dismissOnReviewRead) {
        state.reviews = [{ id: 2, user: { login: 'reviewer' }, state: 'DISMISSED', commit_id: sha(11) }];
      }
      return clone(state.reviews);
    },
    graphql: async (_query, args) => {
      state.queueReads++;
      if (state.mutateOnReread && state.queueReads === 2) state.queue[0].pullRequest.headRefOid = sha(99);
      const start = Number(args.cursor || 0);
      const end = state.pageSize ? start + state.pageSize : state.queue.length;
      return { repository: { mergeQueue: { entries: {
        nodes: clone(state.queue.slice(start, end)),
        pageInfo: { hasNextPage: end < state.queue.length, endCursor: String(end) },
      } } } };
    },
  };
  const context = {
    repo: { owner: 'acme', repo: 'widget' }, eventName,
    payload: eventName === 'merge_group' ? { action: 'checks_requested', merge_group: clone(group) } :
      { pull_request: clone(state.prs[0]) },
  };
  return { github, context, state };
}

test('all members, not merely the PR encoded in the group ref', () => {
  assert.deepEqual(membersForGroup(entries, group).map(e => e.pullRequest.number), [1, 2]);
});

test('missing, duplicate, reordered and changed-base membership fail closed', () => {
  for (const mutate of [
    es => es.shift(),
    es => { es[0].pullRequest.number = 2; },
    es => { es[1].baseCommit.oid = sha(99); },
    es => { es[0].pullRequest.baseRefName = 'v6'; },
    es => { es[1].headCommit = null; },
    es => { es[0].pullRequest.headRefOid = ''; },
  ]) {
    const es = clone(entries);
    mutate(es);
    assert.throws(() => membersForGroup(es, group));
  }
});

test('malformed group identity is rejected', () => {
  for (const change of [{ head_sha: '' }, { base_sha: '' }, { head_ref: 'refs/heads/v5' }, { base_ref: 'v5' }]) {
    assert.throws(() => membersForGroup(entries, { ...group, ...change }));
  }
});

test('every one of the eleven protections needs exact-head evidence', () => {
  const definitions = { ...POLICY_CHECKS, ...BUILD_CHECKS };
  assert.equal(Object.keys(definitions).length, 11);
  const runs = checks(sha(11));
  assert.equal(evidenceForHead(runs, sha(11), definitions).length, 11);
  for (const run of runs) {
    assert.throws(() => evidenceForHead(runs.filter(r => r.id !== run.id), sha(11), definitions), PendingEvidence);
    for (const change of [
      { status: 'in_progress' }, { conclusion: 'failure' }, { conclusion: 'neutral' },
      { app: { id: 999 } }, { head_sha: sha(99) },
    ]) {
      assert.throws(() => evidenceForHead(runs.map(r => r.id === run.id ? { ...r, ...change } : r), sha(11), definitions));
    }
  }
});

test('no Actions-generated DCO, stale success, or skipped policy proof', () => {
  const runs = checks(sha(11));
  const dco = runs.find(r => r.name === 'DCO');
  for (const change of [{ app: { id: ACTIONS_APP_ID } }, { conclusion: 'skipped' }, { status: 'queued' }]) {
    assert.throws(() => evidenceForHead([...runs, { ...dco, id: 999, ...change }], sha(11), POLICY_CHECKS));
  }
  const technical = runs.map(r => Object.hasOwn(BUILD_CHECKS, r.name) ? { ...r, conclusion: 'skipped' } : r);
  assert.equal(evidenceForHead(technical, sha(11), BUILD_CHECKS).length, 6);
});

test('provider enumeration UNKNOWN blocks both admission paths without retry or substituted proof', async () => {
  for (const eventName of ['pull_request', 'pull_request_target', 'merge_group']) {
    const f = fixture(eventName);
    const runs = f.state.runs.get(sha(11));
    const dco = runs.find(r => r.name === 'DCO');
    Object.assign(dco, { conclusion: 'failure', output: { summary: unavailableSummary } });
    // Neither an older authoritative success nor a lowercase status-like
    // check can replace the latest failed authoritative run.
    runs.push({ ...dco, id: 1, conclusion: 'success' },
      { ...dco, id: 999, name: 'dco', conclusion: 'success', app: { id: 999 } });
    await assert.rejects(evaluate(f), error => {
      assert.ok(error instanceof ProviderUnavailable);
      assert.ok(!(error instanceof PendingEvidence));
      assert.match(error.message, /verdict UNKNOWN.*App 1861/);
      assert.ok(error.message.startsWith(DCO_PROVIDER_UNAVAILABLE_TEXT));
      assert.ok(error.message.includes(DCO_PROVIDER_RUNBOOK));
      assert.match(error.message, /Admission remains blocked/);
      assert.match(error.message, /No PR source change is requested/);
      return true;
    });
    dco.conclusion = 'success';
    assert.match(await evaluate(f), /policy providers succeeded|validated all/);
  }
});

test('UNKNOWN reporting requires trusted exact-head completed DCO and the specific enumeration diagnostic', () => {
  const dco = checks(sha(11), { DCO: null })[0];
  const unknown = { ...dco, conclusion: 'failure', output: { summary: unavailableSummary } };
  for (const change of [
    { app: { id: ACTIONS_APP_ID } }, { head_sha: sha(99) }, { status: 'in_progress' },
    { output: undefined }, { output: { summary: 'The sign-off is missing.' } },
    { output: { summary: 'DCO verdict is unknown.' } }, { conclusion: 'action_required' },
  ]) {
    assert.throws(() => evidenceForHead([{ ...unknown, ...change }], sha(11), { DCO: null }),
      error => !(error instanceof ProviderUnavailable));
  }
  assert.throws(() => evidenceForHead([{ ...dco, conclusion: 'failure' }], sha(11), { DCO: null }),
    error => !(error instanceof ProviderUnavailable) && error instanceof ProviderVerdict &&
      error.message.startsWith(`DCO: failure on ${sha(11)} `));
});

for (const prEvent of PR_EVENTS) test('a red provider is named as a per-PR verdict, not a shared CI incident (#18280)' + ` [${prEvent}]`, async () => {
  for (const [name, conclusion] of [
    ['DCO', 'action_required'], ['changelog-fragment-guard', 'failure'],
    ['verify PR contents', 'cancelled'], ['Sign-off survives the squash', 'timed_out'],
  ]) {
    const f = fixture(prEvent);
    f.state.runs.get(sha(11)).find(r => r.name === name).conclusion = conclusion;
    await assert.rejects(evaluate(f), error => {
      assert.ok(error instanceof ProviderVerdict, `${name} must be a ProviderVerdict`);
      assert.ok(!(error instanceof PendingEvidence), 'a completed verdict is not worth waiting on');
      assert.equal(error.provider, name);
      assert.equal(error.conclusion, conclusion);
      assert.ok(error.message.startsWith(`${name}: ${conclusion} on ${sha(11)} (`), error.message);
      assert.ok(error.message.includes(PROVIDER_VERDICT_NOTE), error.message);
      return true;
    });
  }
  // A path-scoped skip of a technical job is still not a verdict.
  const runs = checks(sha(11), BUILD_CHECKS).map(r => ({ ...r, conclusion: 'skipped' }));
  assert.doesNotThrow(() => evidenceForHead(runs, sha(11), BUILD_CHECKS));
});

// #17030: v6-topup.yml's PR whose probot DCO rejects a commit already on v5.
function forwardMergeFixture() {
  const f = fixture('pull_request_target');
  Object.assign(f.state.prs[0], {
    head: { sha: sha(11), ref: 'sync/v5-to-v6', repo: { full_name: 'acme/widget' } },
    base: { ref: 'v6' }, user: { ...FORWARD_MERGE.author },
  });
  f.context.payload.pull_request = clone(f.state.prs[0]);
  f.state.runs.get(sha(11)).find(r => r.name === 'DCO').conclusion = 'action_required';
  // sha(201) is the v5 commit probot rejects; sha(11) is the top-up merge of
  // v5 (sha(201)) onto v6 (sha(300)).
  f.state.commits = [
    { sha: sha(201), parents: [{ sha: sha(200) }] },
    { sha: sha(11), parents: [{ sha: sha(300) }, { sha: sha(201) }] },
  ];
  f.state.reachable = new Set([`v5...${sha(201)}`, `v6...${sha(300)}`]);
  f.state.statuses = [
    { id: 1, context: 'dco', state: 'success', creator: { login: PROW.login, id: PROW.id } },
  ];
  f.github.rest.pulls.listCommits = 'commits';
  f.github.rest.repos.listCommitStatusesForRef = 'statuses';
  f.github.rest.repos.compareCommitsWithBasehead = async ({ basehead }) => {
    f.state.seen.push(basehead);
    return { data: { status: f.state.reachable.has(basehead) ? 'behind' : 'diverged' } };
  };
  // The head commit as repos.getCommit serves it, for the structural
  // verification the 250-commit REST cap forces onto the carry.
  f.state.headCommit = { sha: sha(11), parents: [{ sha: sha(300) }, { sha: sha(201) }] };
  f.github.rest.repos.getCommit = async ({ ref }) => {
    const commit = f.state.commits.find(c => c.sha === ref) ?? f.state.headCommit;
    if (!commit || commit.sha !== ref) throw new Error(`getCommit: no such commit ${ref}`);
    return { data: clone(commit) };
  };
  const basePaginate = f.github.paginate;
  f.github.paginate = async (method, args) => {
    if (method === 'commits') return clone(f.state.commits);
    if (method === 'statuses') return clone(f.state.statuses);
    return basePaginate(method, args);
  };
  return f;
}

test('v5-reachable sync/v5-to-v6 forward-merge passes on prow dco without probot DCO', async () => {
  const f = forwardMergeFixture();
  assert.match(await evaluate(f),
    /five existing policy providers succeeded.*DCO path: prow dco for v5-reachable sync\/v5-to-v6 forward-merge/);
  assert.deepEqual(f.state.seen, [`v5...${sha(201)}`, `v6...${sha(300)}`, `v5...${sha(201)}`]);
});

test('one commit unreachable from v5 keeps the forward-merge on probot DCO', async () => {
  const unreachable = forwardMergeFixture();
  unreachable.state.reachable.delete(`v5...${sha(201)}`);
  await assert.rejects(evaluate(unreachable), /DCO: action_required.*probot DCO.*not reachable from v5/);
  const extra = forwardMergeFixture();
  extra.state.commits.splice(1, 0, { sha: sha(202), parents: [{ sha: sha(201) }] });
  await assert.rejects(evaluate(extra), new RegExp(`DCO: action_required.*${sha(202)} is not reachable from v5`));
  for (const parents of [[{ sha: sha(201) }], [{ sha: sha(301) }, { sha: sha(201) }], [{ sha: sha(300) }, { sha: sha(202) }]]) {
    const notMerge = forwardMergeFixture();
    notMerge.state.commits[1].parents = parents;
    await assert.rejects(evaluate(notMerge), /DCO: action_required.*is not a merge of v5 into v6/);
  }
  const truncated = forwardMergeFixture();
  truncated.state.commits = Array.from({ length: 250 }, (_, i) => ({ sha: sha(1000 + i), parents: [] }));
  // At the REST cap the carry is verified structurally: the head's own
  // parents decide, so the same shape passes without a readable list.
  assert.match(await evaluate(truncated), /DCO path: prow dco for v5-reachable sync\/v5-to-v6 forward-merge/);
  const truncatedBadHead = forwardMergeFixture();
  truncatedBadHead.state.commits = Array.from({ length: 250 }, (_, i) => ({ sha: sha(1000 + i), parents: [] }));
  truncatedBadHead.state.headCommit = { sha: sha(11), parents: [{ sha: sha(300) }, { sha: sha(202) }] };
  await assert.rejects(evaluate(truncatedBadHead), /DCO: action_required.*is not a merge of v5 into v6/);
  const truncatedUnreachable = forwardMergeFixture();
  truncatedUnreachable.state.commits = Array.from({ length: 250 }, (_, i) => ({ sha: sha(1000 + i), parents: [] }));
  truncatedUnreachable.state.reachable.delete(`v6...${sha(300)}`);
  await assert.rejects(evaluate(truncatedUnreachable), /DCO: action_required.*is not a merge of v5 into v6/);
  const empty = forwardMergeFixture();
  empty.state.commits = [];
  await assert.rejects(evaluate(empty), /DCO: action_required.*commit list unverifiable/);
  // Probot DCO succeeding still admits through the unchanged path.
  unreachable.state.runs.get(sha(11)).find(r => r.name === 'DCO').conclusion = 'success';
  assert.match(await evaluate(unreachable), /DCO path: probot DCO \(App 1861\); sync\/v5-to-v6 fallback/);
});

// #18931: a squash or rebase queue never contains the PR's own head commit, so
// a forward-merge PR in such a group is refused by name.
test('a forward-merge PR whose head is not in the tested group is refused as a merge-method violation', async () => {
  for (const ref of ['sync/v5-to-v6', 'sync/v5-to-v6-2026-11-18', 'sync/v4-to-v5', 'topup/v5-to-v6-202611171235']) {
    const f = fixture('merge_group');
    f.state.prs[0].head = { ...f.state.prs[0].head, ref };
    f.state.ancestry = 'diverged';
    await assert.rejects(evaluate(f), error => {
      assert.match(error.message, /must land with a merge commit, never a squash or rebase/);
      assert.ok(error.message.includes(ref), error.message);
      return true;
    });
    // Contained head (the merge-commit method): the guard stays out of the way.
    const ok = fixture('merge_group');
    ok.state.prs[0].head = { ...ok.state.prs[0].head, ref };
    await evaluate(ok);
  }
  // Any other branch keeps the generic message: the guard is scoped to forward-merges.
  const other = fixture('merge_group');
  other.state.prs[0].head = { ...other.state.prs[0].head, ref: 'feature/sync-things' };
  other.state.ancestry = 'diverged';
  await assert.rejects(evaluate(other), /current PR head is not contained in the tested group/);
  for (const ref of ['sync/v5-to-v6', 'topup/x', 'sync/v4-to-v5-3']) assert.ok(FORWARD_MERGE_HEAD.test(ref), ref);
  for (const ref of ['feature/topup/x', 'fix/sync/v5-to-v6', 'sync-v5-to-v6', 'topup']) assert.ok(!FORWARD_MERGE_HEAD.test(ref), ref);
});

test('another head branch, base, fork or author keeps requiring probot DCO', async () => {
  for (const change of [
    pr => { pr.head.ref = 'sync/v5-to-v6-extra'; },
    pr => { pr.head.repo.full_name = 'fork/widget'; },
    pr => { pr.user = { login: 'clubanderson', id: 1, type: 'User' }; },
    pr => { pr.user.id = 1; },
    pr => { pr.user.login = 'hivecommons-hive[bot]'; },
  ]) {
    const f = forwardMergeFixture();
    change(f.state.prs[0]);
    await assert.rejects(evaluate(f), error => error.message === `DCO: action_required on ${sha(11)} (${PROVIDER_VERDICT_NOTE}); ${SIGNOFF_RULE_HINT}`);
    assert.equal(f.state.seen.length, 0);
  }
  const v5 = forwardMergeFixture();
  v5.state.prs[0].base.ref = 'v5';
  v5.context.payload.pull_request.base.ref = 'v5';
  await assert.rejects(evaluate(v5), error => error.message === `DCO: action_required on ${sha(11)} (${PROVIDER_VERDICT_NOTE}); ${SIGNOFF_RULE_HINT}`);
});

test('forward-merge path fails without a successful prow-created dco status', async () => {
  const failed = forwardMergeFixture();
  failed.state.statuses.push({ id: 2, context: 'dco', state: 'failure', creator: { login: PROW.login, id: PROW.id } });
  await assert.rejects(evaluate(failed), error => error instanceof ProviderVerdict &&
    /prow dco: failure on .*per-PR provider verdict.*DCO path: prow dco/.test(error.message));
  // Any workflow token can post a `dco` status; it never stands in for prow.
  const forged = forwardMergeFixture();
  forged.state.statuses = [{ id: 3, context: 'dco', state: 'success', creator: { login: 'github-actions[bot]', id: 41898282 } }];
  await assert.rejects(evaluate(forged), error => error instanceof PendingEvidence && /Missing prow dco/.test(error.message));
  const pending = forwardMergeFixture();
  pending.state.statuses[0].state = 'pending';
  await assert.rejects(evaluate(pending), error => error instanceof PendingEvidence);
});

// #28430: v7-sync.yml's PR whose probot DCO rejects v6-carried commits whose
// Signed-off-by email form differs from the squash-authored commit email.
// Prow posts no `dco` status on the v7 line, so the carried commits' v6
// admission plus the still-required squash-attribution gate stand in.
function forwardMergeV7Fixture() {
  const f = fixture('pull_request_target');
  Object.assign(f.state.prs[0], {
    head: { sha: sha(11), ref: 'sync/v6-to-v7', repo: { full_name: 'acme/widget' } },
    base: { ref: 'v7' }, user: { ...FORWARD_MERGE_V7.author },
  });
  f.context.payload.pull_request = clone(f.state.prs[0]);
  f.state.runs.get(sha(11)).find(r => r.name === 'DCO').conclusion = 'action_required';
  // sha(201) is the v6 commit probot rejects; sha(11) is the sync's merge of
  // v6 (sha(201)) onto v7 (sha(300)).
  f.state.commits = [
    { sha: sha(201), parents: [{ sha: sha(200) }] },
    { sha: sha(11), parents: [{ sha: sha(300) }, { sha: sha(201) }] },
  ];
  f.state.reachable = new Set([`v6...${sha(201)}`, `v7...${sha(300)}`]);
  // Real v7 sync heads carry a workflow-token `dco` status (copilot-dco.yml);
  // the v6→v7 path must not read any `dco` status as evidence.
  f.state.statuses = [
    { id: 1, context: 'dco', state: 'success', creator: { login: 'github-actions[bot]', id: 41898282 } },
  ];
  f.github.rest.pulls.listCommits = 'commits';
  f.github.rest.repos.listCommitStatusesForRef = 'statuses';
  f.github.rest.repos.compareCommitsWithBasehead = async ({ basehead }) => {
    f.state.seen.push(basehead);
    return { data: { status: f.state.reachable.has(basehead) ? 'behind' : 'diverged' } };
  };
  // The head commit as repos.getCommit serves it, for the structural
  // verification the 250-commit REST cap forces onto the carry.
  f.state.headCommit = { sha: sha(11), parents: [{ sha: sha(300) }, { sha: sha(201) }] };
  f.github.rest.repos.getCommit = async ({ ref }) => {
    const commit = f.state.commits.find(c => c.sha === ref) ?? f.state.headCommit;
    if (!commit || commit.sha !== ref) throw new Error(`getCommit: no such commit ${ref}`);
    return { data: clone(commit) };
  };
  const basePaginate = f.github.paginate;
  f.github.paginate = async (method, args) => {
    if (method === 'commits') return clone(f.state.commits);
    if (method === 'statuses') {
      f.state.statusReads++;
      return clone(f.state.statuses);
    }
    return basePaginate(method, args);
  };
  return f;
}

test('v6-reachable sync/v6-to-v7 forward-merge drops probot DCO for the squash-attribution gate', async () => {
  const f = forwardMergeV7Fixture();
  assert.match(await evaluate(f),
    /five existing policy providers succeeded.*DCO path: v6-reachable sync\/v6-to-v7 forward-merge gated by Sign-off survives the squash/);
  assert.deepEqual(f.state.seen, [`v6...${sha(201)}`, `v7...${sha(300)}`, `v6...${sha(201)}`]);
  // No `dco` commit status is evidence on this path, so none is read.
  assert.equal(f.state.statusReads, 0);
});

test('the v6→v7 path is gated by the squash-attribution check, not by any dco status', async () => {
  // The still-required 'Sign-off survives the squash' check decides: red on
  // the exact head, the carried shape does not pass.
  const red = forwardMergeV7Fixture();
  red.state.runs.get(sha(11)).find(r => r.name === 'Sign-off survives the squash').conclusion = 'failure';
  await assert.rejects(evaluate(red), error => error instanceof ProviderVerdict &&
    /Sign-off survives the squash: failure on/.test(error.message));
  const missing = forwardMergeV7Fixture();
  const missingRuns = missing.state.runs.get(sha(11));
  missingRuns.splice(missingRuns.findIndex(r => r.name === 'Sign-off survives the squash'), 1);
  await assert.rejects(evaluate(missing), error => error instanceof PendingEvidence);
  assert.equal(missing.state.statusReads, 0);
});

test('one commit unreachable from v6 keeps the v6→v7 forward-merge on probot DCO', async () => {
  const unreachable = forwardMergeV7Fixture();
  unreachable.state.reachable.delete(`v6...${sha(201)}`);
  await assert.rejects(evaluate(unreachable), /DCO: action_required.*probot DCO.*not reachable from v6/);
  const extra = forwardMergeV7Fixture();
  extra.state.commits.splice(1, 0, { sha: sha(202), parents: [{ sha: sha(201) }] });
  await assert.rejects(evaluate(extra), new RegExp(`DCO: action_required.*${sha(202)} is not reachable from v6`));
  for (const parents of [[{ sha: sha(201) }], [{ sha: sha(301) }, { sha: sha(201) }], [{ sha: sha(300) }, { sha: sha(202) }]]) {
    const notMerge = forwardMergeV7Fixture();
    notMerge.state.commits[1].parents = parents;
    await assert.rejects(evaluate(notMerge), /DCO: action_required.*is not a merge of v6 into v7/);
  }
  const truncated = forwardMergeV7Fixture();
  truncated.state.commits = Array.from({ length: 250 }, (_, i) => ({ sha: sha(1000 + i), parents: [] }));
  // At the REST cap the carry is verified structurally: the head's own
  // parents decide, so the same shape passes without a readable list. This
  // is #28430's live shape: a sync pull request open long enough to carry
  // more than 250 commits.
  assert.match(await evaluate(truncated),
    /five existing policy providers succeeded.*DCO path: v6-reachable sync\/v6-to-v7 forward-merge gated by Sign-off survives the squash/);
  assert.equal(truncated.state.statusReads, 0);
  const truncatedBadHead = forwardMergeV7Fixture();
  truncatedBadHead.state.commits = Array.from({ length: 250 }, (_, i) => ({ sha: sha(1000 + i), parents: [] }));
  truncatedBadHead.state.headCommit = { sha: sha(11), parents: [{ sha: sha(300) }, { sha: sha(202) }] };
  await assert.rejects(evaluate(truncatedBadHead), /DCO: action_required.*is not a merge of v6 into v7/);
  const truncatedUnreachable = forwardMergeV7Fixture();
  truncatedUnreachable.state.commits = Array.from({ length: 250 }, (_, i) => ({ sha: sha(1000 + i), parents: [] }));
  truncatedUnreachable.state.reachable.delete(`v7...${sha(300)}`);
  await assert.rejects(evaluate(truncatedUnreachable), /DCO: action_required.*is not a merge of v6 into v7/);
  const empty = forwardMergeV7Fixture();
  empty.state.commits = [];
  await assert.rejects(evaluate(empty), /DCO: action_required.*commit list unverifiable/);
  // A carried history-restoring ours-merge is not on v6, so it falls back too.
  const ours = forwardMergeV7Fixture();
  ours.state.commits.splice(1, 0, { sha: sha(205), parents: [{ sha: sha(300) }, { sha: sha(204) }] });
  await assert.rejects(evaluate(ours), new RegExp(`DCO: action_required.*${sha(205)} is not reachable from v6`));
  // Probot DCO succeeding still admits through the unchanged path.
  unreachable.state.runs.get(sha(11)).find(r => r.name === 'DCO').conclusion = 'success';
  assert.match(await evaluate(unreachable), /DCO path: probot DCO \(App 1861\); sync\/v6-to-v7 fallback/);
});

test('another head branch, base, fork or author keeps the v6→v7 shape on probot DCO', async () => {
  for (const change of [
    pr => { pr.head.ref = 'sync/v6-to-v7-2026-12-30'; },
    pr => { pr.head.repo.full_name = 'fork/widget'; },
    pr => { pr.user = { login: 'clubanderson', id: 1, type: 'User' }; },
    pr => { pr.user.login = 'hivecommons-hive[bot]'; },
  ]) {
    const f = forwardMergeV7Fixture();
    change(f.state.prs[0]);
    await assert.rejects(evaluate(f), error => error.message === `DCO: action_required on ${sha(11)} (${PROVIDER_VERDICT_NOTE}); ${SIGNOFF_RULE_HINT}`);
    assert.equal(f.state.seen.length, 0);
  }
  const v6 = forwardMergeV7Fixture();
  v6.state.prs[0].base.ref = 'v6';
  v6.context.payload.pull_request.base.ref = 'v6';
  await assert.rejects(evaluate(v6), error => error.message === `DCO: action_required on ${sha(11)} (${PROVIDER_VERDICT_NOTE}); ${SIGNOFF_RULE_HINT}`);
});

test('draft, closed, held and moved-head/base PRs cannot pass', () => {
  for (const change of [
    { draft: true }, { state: 'closed' }, { head: { sha: sha(99) } }, { base: { ref: 'v6' } },
    ...['hold', 'needs-human', 'do-not-merge', 'do-not-merge/security', 'release-in-progress'].map(name => ({ labels: [{ name }] })),
  ]) assert.throws(() => assertEligible({ ...eligible(1), ...change }, sha(11), 'v5'));
});

test('ineligibility names the tripped condition, not a generic verdict (#18128)', () => {
  const expect = (change, pattern) =>
    assert.throws(() => assertEligible({ ...eligible(1), ...change }, sha(11), 'v5'), pattern);
  expect({ draft: true }, /#1 is a draft/);
  expect({ state: 'closed' }, /#1 is closed, not open/);
  expect({ head: { sha: sha(99) } }, new RegExp(`#1 head moved to ${sha(99)} \\(event head ${sha(11)}\\)`));
  expect({ base: { ref: 'v6' } }, /#1 base moved to v6 \(event base v5\)/);
  expect({ labels: [{ name: 'size/L' }, { name: 'needs-human' }, { name: 'hold' }] },
    /#1 is held by label needs-human, hold/);
  expect({ labels: [{ name: 'do-not-merge/work-in-progress' }] }, /PR state, not a CI failure/);
  assert.doesNotThrow(() => assertEligible({ ...eligible(1), labels: [{ name: 'stage/070-fixing' }] }, sha(11), 'v5'));
});

test('group evaluation checks each member head, all evidence, and live synthetic ref', async () => {
  const f = fixture();
  assert.match(await evaluate(f), /all 2 member heads/);
  assert.deepEqual(f.state.seen, [`${sha(11)}...${sha(4)}`, `${sha(12)}...${sha(4)}`]);
  assert.equal(f.state.queueReads, 2);
});

test('membership lookup consumes every page up to this group, not pending successors', async () => {
  const f = fixture();
  f.state.pageSize = 1;
  f.state.queue.push({ id: 'later', position: 3, headCommit: null, pullRequest: null });
  assert.match(await evaluate(f), /all 2 member heads/);
  assert.equal(f.state.queueReads, 4);
});

for (const prEvent of PR_EVENTS) test('PR-target admission consumes policy providers without group APIs' + ` [${prEvent}]`, async () => {
  const f = fixture(prEvent);
  assert.match(await evaluate(f), /five existing policy providers/);
  assert.equal(f.state.queueReads, 0);
  assert.equal(f.state.seen.length, 0);
});

for (const prEvent of PR_EVENTS) test('closed PR on pull_request_target passes as a no-op and skips evidence lookup' + ` [${prEvent}]`, async () => {
  const f = fixture(prEvent);
  f.state.prs[0].state = 'closed';
  let lookups = 0;
  const paginate = f.github.paginate;
  f.github.paginate = async (...args) => { lookups++; return paginate(...args); };
  assert.match(await evaluate(f), new RegExp(closedNoop(f.state.prs[0])));
  assert.equal(lookups, 0);
});

for (const prEvent of PR_EVENTS) test('PR closed during evidence wait passes as a no-op' + ` [${prEvent}]`, async () => {
  const f = fixture(prEvent);
  const get = f.github.rest.pulls.get;
  let reads = 0;
  f.github.rest.pulls.get = async args => {
    const res = await get(args);
    if (++reads === 2) res.data.state = 'closed';
    return res;
  };
  assert.match(await evaluate(f), new RegExp(closedNoop(f.state.prs[0])));
});

for (const prEvent of PR_EVENTS) test('a 5xx from the API is retried as pending evidence, never read as a verdict' + ` [${prEvent}]`, async () => {
  const apiError = status => Object.assign(new Error(`GET /check-runs - ${status}`), { status });
  for (const eventName of [prEvent, 'merge_group']) {
    const f = fixture(eventName);
    const paginate = f.github.paginate;
    let calls = 0;
    f.github.paginate = async (method, args) => {
      if (method === 'checks' && ++calls === 1) throw apiError(500);
      return paginate(method, args);
    };
    await assert.rejects(evaluate(f), error =>
      error instanceof PendingEvidence && /GitHub API 500/.test(error.message) && error.cause?.status === 500);
    // The retry is the workflow loop's job: the next evaluate succeeds on its own.
    assert.match(await evaluate(f), /policy providers succeeded|validated all/);
  }
  // Only the server side is transient: a 4xx or a non-HTTP failure stays a hard failure.
  for (const failure of [apiError(404), apiError(403), new Error('socket hang up')]) {
    const f = fixture(prEvent);
    f.github.paginate = async () => { throw failure; };
    await assert.rejects(evaluate(f), error => !(error instanceof PendingEvidence) && error === failure);
  }
  assert.equal(isTransientAPIError({ status: 502 }), true);
  assert.equal(isTransientAPIError({ status: '503' }), true);
  assert.equal(isTransientAPIError({ status: 429 }), false);
  assert.equal(isTransientAPIError({ status: 600 }), false);
  assert.equal(isTransientAPIError(undefined), false);
});

for (const prEvent of PR_EVENTS) test('open PR with moved head still fails closed on pull_request_target' + ` [${prEvent}]`, async () => {
  const f = fixture(prEvent);
  f.state.prs[0].head.sha = sha(99);
  await assert.rejects(evaluate(f), /#1 head moved to/);
});

test('untrusted events and workflow provenance are rejected', async () => {
  for (const eventName of ['push', 'workflow_dispatch', 'issue_comment', 'workflow_run']) {
    await assert.rejects(evaluate(fixture(eventName)), /Unsupported/);
  }
  const g = fixture();
  g.state.badWorkflow = '.github/workflows/untrusted.yml';
  await assert.rejects(evaluate(g), /Unexpected workflow/);
});

// feedback.yml's `gate` job is skipped on a PR closed unmerged. Adopting a PR
// at the same head closes the original after opening the copy, so that skip
// lands newer than docker.yml's `gate` on the copy's head.
const FEEDBACK_RUN = 8000;
function feedbackGateFixture(eventName, { dockerGate = true, feedback = {} } = {}) {
  const f = fixture(eventName);
  const runs = f.state.runs.get(sha(11));
  const docker = runs.find(r => r.name === 'gate');
  runs.push({ ...docker, id: 900, conclusion: 'skipped', check_suite: { id: 17000 },
    details_url: `https://github.com/acme/widget/actions/runs/${FEEDBACK_RUN}/job/1`, ...feedback });
  if (!dockerGate) runs.splice(runs.indexOf(docker), 1);
  f.state.feedbackJobReads = 0;
  f.state.workflowRunReads = 0;
  const getWorkflowRun = f.github.rest.actions.getWorkflowRun;
  f.github.rest.actions.getWorkflowRun = async args => {
    f.state.workflowRunReads++;
    return args.run_id === FEEDBACK_RUN ? { data: {
      id: FEEDBACK_RUN, check_suite_id: 17000, path: '.github/workflows/feedback.yml',
      event: 'pull_request', head_sha: sha(11),
    } } : getWorkflowRun(args);
  };
  const paginate = f.github.paginate;
  f.github.paginate = async (method, args) => {
    if (method !== 'jobs' || args.run_id !== FEEDBACK_RUN) return paginate(method, args);
    f.state.feedbackJobReads++;
    return [{
      id: 180000, run_id: FEEDBACK_RUN, name: 'gate', head_sha: sha(11),
      check_run_url: 'https://api.github.com/repos/acme/widget/check-runs/900',
      status: 'completed', conclusion: 'skipped',
    }];
  };
  return f;
}

const rejectsAsVerdict = (promise, provider, conclusion) => assert.rejects(promise, error => {
  assert.ok(error instanceof ProviderVerdict, error.message);
  assert.equal(error.provider, provider);
  assert.equal(error.conclusion, conclusion);
  return true;
});

test('a newer skipped gate from feedback.yml is passed over for docker.yml gate', async () => {
  for (const eventName of [...PR_EVENTS, 'merge_group']) {
    const f = feedbackGateFixture(eventName);
    assert.match(await evaluate(f), /policy providers succeeded|validated all/, eventName);
    assert.equal(f.state.feedbackJobReads, 0, 'a passed-over run is never bound');
  }
});

test('the newest docker.yml gate still decides: a skipped one is a verdict over an older success', async () => {
  for (const withFeedback of [false, true]) {
    const f = withFeedback ? feedbackGateFixture('pull_request') : fixture('pull_request');
    const runs = f.state.runs.get(sha(11));
    const docker = runs.find(r => r.name === 'gate' && r.id === 100);
    runs.push({ ...docker, id: 50 });
    docker.conclusion = 'skipped';
    await rejectsAsVerdict(evaluate(f), 'gate', 'skipped');
  }
});

test('a newer docker.yml gate on an event gate does not accept is judged as before, never passed over', async () => {
  for (const [conclusion, expect] of [['skipped', 'verdict'], ['success', /Unexpected workflow\/event\/head for gate/]]) {
    const f = fixture('pull_request');
    const runs = f.state.runs.get(sha(11));
    const docker = runs.find(r => r.name === 'gate');
    runs.push({ ...docker, id: 901, conclusion, check_suite: { id: 17001 },
      details_url: 'https://github.com/acme/widget/actions/runs/8001/job/1' });
    const getWorkflowRun = f.github.rest.actions.getWorkflowRun;
    f.github.rest.actions.getWorkflowRun = async args => (args.run_id === 8001 ? { data: {
      id: 8001, check_suite_id: 17001, path: '.github/workflows/docker.yml',
      event: 'workflow_dispatch', head_sha: sha(11),
    } } : getWorkflowRun(args));
    if (expect === 'verdict') await rejectsAsVerdict(evaluate(f), 'gate', 'skipped');
    else await assert.rejects(evaluate(f), expect);
  }
});

test('a newer feedback.yml gate success is not passed over and stays a provenance failure', async () => {
  const f = feedbackGateFixture('pull_request', { feedback: { conclusion: 'success' } });
  await assert.rejects(evaluate(f), /Unexpected workflow\/event\/head for gate on #1/);
});

test('a newer feedback.yml gate that is not skipped still blocks as today', async () => {
  for (const conclusion of ['failure', 'cancelled', 'neutral']) {
    const f = feedbackGateFixture('pull_request', { feedback: { conclusion } });
    await rejectsAsVerdict(evaluate(f), 'gate', conclusion);
  }
});

test('only a feedback.yml gate on the head is a provenance failure, never a skipped verdict', async () => {
  for (const eventName of [...PR_EVENTS, 'merge_group']) {
    const f = feedbackGateFixture(eventName, { dockerGate: false });
    await assert.rejects(evaluate(f), error => {
      assert.ok(!(error instanceof ProviderVerdict), error.message);
      assert.ok(!(error instanceof PendingEvidence), error.message);
      assert.match(error.message, /Unexpected workflow\/event\/head for gate on #1/);
      return true;
    });
  }
});

test('a newer gate that is not provably another suite-bound workflow stops the scan and is judged as before', async () => {
  // Another App: rejected as an untrusted provider, as today.
  await assert.rejects(evaluate(feedbackGateFixture('pull_request', { feedback: { app: { id: 999 } } })),
    /Untrusted provider or wrong head for gate/);
  // A details_url that is not this repository's Actions run, or a check suite
  // the workflow run does not own: the skip is read as the verdict, as today.
  for (const feedback of [
    { details_url: 'not a url' },
    { details_url: `https://example.com/acme/widget/actions/runs/${FEEDBACK_RUN}/job/1` },
    { check_suite: { id: 99999 } },
    { check_suite: null },
  ]) {
    await rejectsAsVerdict(evaluate(feedbackGateFixture('pull_request', { feedback })), 'gate', 'skipped');
  }
});

test('a newer pending feedback.yml gate is pending evidence with no workflow-run read', async () => {
  for (const status of ['queued', 'in_progress']) {
    const f = feedbackGateFixture('pull_request', { feedback: { status, conclusion: null } });
    await assert.rejects(evaluate(f), error => error instanceof PendingEvidence && /gate is pending/.test(error.message));
    assert.equal(f.state.workflowRunReads, 0);
  }
});

for (const prEvent of PR_EVENTS) test('copied expected-run URL/name cannot substitute a foreign check suite or check identity' + ` [${prEvent}]`, async () => {
  for (const change of [
    { id: 999, check_suite: { id: 99999 } },
    { id: 999 }, // Even a claimed matching suite cannot replace actual job membership.
    { check_suite: null },
  ]) {
    const f = fixture(prEvent);
    const gate = f.state.runs.get(sha(11)).find(r => r.name === 'gate');
    Object.assign(gate, change);
    await assert.rejects(evaluate(f), /suite\/job identity mismatch/);
  }
});

for (const prEvent of PR_EVENTS) test('expected workflow suite alone does not accept a wrong job head, name or conclusion' + ` [${prEvent}]`, async () => {
  for (const change of [
    { head_sha: sha(99) }, { name: 'another job' }, { conclusion: 'failure' },
    { run_id: 99999 }, { status: 'in_progress' },
  ]) {
    const f = fixture(prEvent);
    const paginate = f.github.paginate;
    f.github.paginate = async (method, args) => {
      const results = await paginate(method, args);
      return method === 'jobs' ? results.map(job => ({ ...job, ...change })) : results;
    };
    await assert.rejects(evaluate(f), /suite\/job identity mismatch/);
  }
});

for (const prEvent of PR_EVENTS) test('Dependabot PR-target events require an actual successful verifier, never a skipped proof' + ` [${prEvent}]`, async () => {
  for (const conclusion of ['success', 'skipped', 'failure']) {
    const f = fixture(prEvent);
    f.context.actor = 'dependabot[bot]';
    f.context.payload.sender = { login: 'dependabot[bot]', type: 'Bot' };
    f.context.payload.pull_request.user = clone(f.context.payload.sender);
    f.state.prs[0].user = clone(f.context.payload.sender);
    f.state.runs.get(sha(11)).find(r => r.name === 'verify PR contents').conclusion = conclusion;
    if (conclusion === 'success') {
      assert.match(await evaluate(f), /five existing policy providers/);
    } else {
      await assert.rejects(evaluate(f), /verify PR contents/);
    }
  }
});

test('earlier member failure blocks the whole group', async () => {
  const f = fixture();
  f.state.runs.get(sha(11)).find(r => r.name === 'DCO').conclusion = 'failure';
  await assert.rejects(evaluate(f), /DCO: failure/);
});

test('changed membership, missing ancestry and moved ref fail closed', async () => {
  for (const change of [
    { mutateOnReread: true }, { ancestry: 'diverged' }, { ref: sha(99) },
  ]) {
    const f = fixture();
    Object.assign(f.state, change);
    await assert.rejects(evaluate(f));
  }
});

test('changes requested, withdrawn and stale approvals block group validation', async () => {
  for (const review of [
    { state: 'CHANGES_REQUESTED', commit_id: sha(11) },
    { state: 'DISMISSED', commit_id: sha(11) },
    { state: 'APPROVED', commit_id: sha(99) },
  ]) {
    const f = fixture();
    f.state.reviews = [{ id: 1, user: { login: 'reviewer' }, ...review }];
    await assert.rejects(evaluate(f), /approval|changes requested/);
  }
});

for (const prEvent of PR_EVENTS) test('late hold or approval withdrawal is caught by the final re-read' + ` [${prEvent}]`, async () => {
  for (const change of [{ holdOnPRRead: 3 }, { dismissOnReviewRead: 3 }]) {
    const f = fixture();
    Object.assign(f.state, change);
    await assert.rejects(evaluate(f), /held|approval/);
  }
  // On a PR event a late hold is reported as held, not failed: the merge
  // group above is where a hold keeps the PR out.
  const pr = fixture(prEvent);
  pr.state.holdOnPRRead = 2;
  const verdict = await evaluate(pr);
  assert.ok(isHeldVerdict(verdict), verdict);
  assert.match(verdict, /#1 is held by label hold; five existing policy providers succeeded/);
});

for (const prEvent of PR_EVENTS) test('a held PR with green evidence is held, not a CI failure' + ` [${prEvent}]`, async () => {
  for (const name of ['hold', 'do-not-merge/hold', 'DO-NOT-MERGE/HOLD']) {
    const f = fixture(prEvent);
    f.state.prs[0].labels = [{ name: 'size/L' }, { name }];
    const verdict = await evaluate(f);
    assert.ok(verdict.startsWith(`${HELD_VERDICT_PREFIX} PR #1 is held by label ${name}; `), verdict);
    assert.match(verdict, /Not admitted while held/);
  }
});

for (const prEvent of PR_EVENTS) test('a held PR still fails on a red provider' + ` [${prEvent}]`, async () => {
  const f = fixture(prEvent);
  f.state.prs[0].labels = [{ name: 'do-not-merge/hold' }];
  f.state.runs.get(sha(11)).find(r => r.name === 'DCO').conclusion = 'failure';
  await assert.rejects(evaluate(f), error => error instanceof ProviderVerdict && error.provider === 'DCO');
});

for (const prEvent of PR_EVENTS) test('only hold labels are reported as held; other blockers still fail' + ` [${prEvent}]`, async () => {
  for (const name of ['needs-human', 'release-in-progress', 'do-not-merge', 'do-not-merge/work-in-progress']) {
    const f = fixture(prEvent);
    f.state.prs[0].labels = [{ name: 'do-not-merge/hold' }, { name }];
    await assert.rejects(evaluate(f), new RegExp(`held by label ${name.replace('/', '\\/')}`));
  }
  const draft = fixture(prEvent);
  draft.state.prs[0].labels = [{ name: 'hold' }];
  draft.state.prs[0].draft = true;
  await assert.rejects(evaluate(draft), /is a draft/);
});

test('a hold still keeps a PR out of every merge group', async () => {
  for (const name of ['hold', 'do-not-merge/hold']) {
    const f = fixture();
    f.state.prs[0].labels = [{ name }];
    await assert.rejects(evaluate(f), new RegExp(`#1 is held by label ${name.replace('/', '\\/')}`));
  }
  // The strict read is the default: no caller opts in by accident.
  assert.throws(() => assertEligible({ ...eligible(1), labels: [{ name: 'do-not-merge/hold' }] }, sha(11), 'v5'), /held/);
  assert.doesNotThrow(() => assertEligible({ ...eligible(1), labels: [{ name: 'do-not-merge/hold' }] }, sha(11), 'v5', { allowHold: true }));
});

test('holdLabels and isHeldVerdict', () => {
  assert.deepEqual(holdLabels({ labels: [{ name: 'size/L' }, { name: 'hold' }, { name: 'do-not-merge/hold' }, { name: 'on-hold' }] }),
    ['hold', 'do-not-merge/hold']);
  assert.deepEqual(holdLabels({}), []);
  assert.deepEqual(holdLabels(null), []);
  assert.ok(HOLD_LABEL.test('Hold'));
  assert.ok(!HOLD_LABEL.test('do-not-merge/holder'));
  assert.equal(isHeldVerdict(`${HELD_VERDICT_PREFIX} x`), true);
  assert.equal(isHeldVerdict('PR #1: five existing policy providers succeeded'), false);
  assert.equal(isHeldVerdict(null), false);
});

test('API failure is never interpreted as an empty successful member list', async () => {
  const f = fixture();
  f.github.graphql = async () => { throw new Error('403 queue read forbidden'); };
  await assert.rejects(evaluate(f), /403/);
});

test('isCosmeticLabelFlip is true only for unread labels on label events', () => {
  const ctx = (eventName, action, label) => ({ eventName, payload: { action, ...(label && { label: { name: label } }) } });
  for (const eventName of PR_EVENTS) {
    assert.equal(isCosmeticLabelFlip(ctx(eventName, 'labeled', 'size/L')), true);
    assert.equal(isCosmeticLabelFlip(ctx(eventName, 'unlabeled', 'size/L')), true);
    assert.equal(isCosmeticLabelFlip(ctx(eventName, 'labeled', 'hold')), false);
  }
  assert.equal(isCosmeticLabelFlip(ctx('workflow_dispatch', 'labeled', 'size/L')), false);
  assert.equal(isCosmeticLabelFlip(ctx('pull_request_target', 'labeled', 'size/L')), true);
  assert.equal(isCosmeticLabelFlip(ctx('pull_request_target', 'unlabeled', 'size/L')), true);
  assert.equal(isCosmeticLabelFlip(ctx('pull_request_target', 'labeled', 'hold')), false);
  assert.equal(isCosmeticLabelFlip(ctx('pull_request_target', 'labeled', 'do-not-merge/foo')), false);
  assert.equal(isCosmeticLabelFlip(ctx('pull_request_target', 'synchronize', 'size/L')), false);
  assert.equal(isCosmeticLabelFlip(ctx('merge_group', 'checks_requested')), false);
  assert.equal(isCosmeticLabelFlip(ctx('pull_request_target', 'labeled')), false);
});

function replayFixture(priorRuns, labels = [], workflowOverride = {}, prEvent = 'pull_request_target') {
  const f = fixture(prEvent);
  f.state.prs[0].labels = labels;
  const head = sha(11);
  f.state.listed = [];
  const runs = clone(priorRuns).map(r => ({
    name: 'native-queue-policy', head_sha: head, app: { id: ACTIONS_APP_ID },
    check_suite: { id: 5000 + r.id },
    details_url: `https://github.com/acme/widget/actions/runs/${3000 + r.id}/job/1`, ...r,
  }));
  const baseGetWorkflowRun = f.github.rest.actions.getWorkflowRun;
  const basePaginate = f.github.paginate;
  f.github.rest.actions.getWorkflowRun = async ({ run_id: id }) => (id < 3000 ? baseGetWorkflowRun({ run_id: id }) : { data: {
    id, check_suite_id: id + 2000, path: '.github/workflows/native-queue-policy.yml',
    event: prEvent, head_sha: head, ...workflowOverride,
  } });
  f.github.paginate = async (method, args) => {
    // Policy provider evidence comes from the base fixture (all green).
    if (method === 'jobs' && args.run_id < 3000) return basePaginate(method, args);
    if (method === 'checks' && !args.check_name) return basePaginate(method, args);
    if (method === 'jobs') {
      const run = runs.find(r => 3000 + r.id === args.run_id);
      if (!run) return [];
      return [{
        id: 200000 + run.id, run_id: args.run_id, name: run.name, head_sha: head,
        check_run_url: `https://api.github.com/repos/acme/widget/check-runs/${run.id}`,
        status: 'completed', conclusion: run.conclusion,
      }];
    }
    assert.equal(method, 'checks');
    f.state.listed.push(args);
    return clone(runs);
  };
  return f;
}

test('cosmetic flip replays the latest completed success on the same head', async () => {
  const f = replayFixture([
    { id: 5, status: 'completed', conclusion: 'failure' },
    { id: 7, status: 'completed', conclusion: 'success' },
    { id: 9, status: 'in_progress', conclusion: null },
  ]);
  assert.match(await replayLastVerdict(f), /run 7 \(success\)/);
  assert.equal(f.state.listed[0].ref, sha(11));
});

test('cosmetic flip does not replay a success when a policy provider re-ran red on the head', async () => {
  for (const name of Object.keys(POLICY_CHECKS)) {
    const f = replayFixture([{ id: 7, status: 'completed', conclusion: 'success' }]);
    f.state.runs.get(sha(11)).find(r => r.name === name).conclusion = 'failure';
    await assert.rejects(replayLastVerdict(f), new RegExp(`${name}: failure`));
  }
});

test('cosmetic flip falls through to the full wait while a policy provider is re-running or missing', async () => {
  // PendingEvidence is not a verdict: returning null sends the caller to the
  // polling wait instead of failing the check with no retry.
  for (const name of Object.keys(POLICY_CHECKS)) {
    for (const change of [{ status: 'queued', conclusion: null }, { status: 'in_progress', conclusion: null }]) {
      const f = replayFixture([{ id: 7, status: 'completed', conclusion: 'success' }]);
      Object.assign(f.state.runs.get(sha(11)).find(r => r.name === name), change);
      assert.equal(await replayLastVerdict(f), null);
    }
    const f = replayFixture([{ id: 7, status: 'completed', conclusion: 'success' }]);
    const runs = f.state.runs.get(sha(11));
    runs.splice(runs.findIndex(r => r.name === name), 1);
    assert.equal(await replayLastVerdict(f), null);
  }
});

test('cosmetic flip falls through to the full wait when the DCO provider reports UNKNOWN', async () => {
  // The full wait re-raises ProviderUnavailable once and renders the runbook
  // job summary; failing here would skip that operator-facing surface.
  const f = replayFixture([{ id: 7, status: 'completed', conclusion: 'success' }]);
  Object.assign(f.state.runs.get(sha(11)).find(r => r.name === 'DCO'),
    { conclusion: 'failure', output: { summary: unavailableSummary } });
  assert.equal(await replayLastVerdict(f), null);
});

test('cosmetic flip has nothing to replay without a prior success and falls through', async () => {
  // A failed, cancelled (timed-out) or absent prior run must not be pinned
  // onto every later stage-label flip: null sends the caller to the full wait.
  assert.equal(await replayLastVerdict(replayFixture([
    { id: 5, status: 'completed', conclusion: 'success' },
    { id: 7, status: 'completed', conclusion: 'failure' },
  ])), null);
  assert.equal(await replayLastVerdict(replayFixture([
    { id: 5, status: 'completed', conclusion: 'success' },
    { id: 7, status: 'completed', conclusion: 'cancelled' },
  ])), null);
  assert.equal(await replayLastVerdict(replayFixture([
    { id: 9, status: 'in_progress', conclusion: null },
  ])), null);
  assert.equal(await replayLastVerdict(replayFixture([])), null);
  const own = replayFixture([{ id: 8, status: 'completed', conclusion: 'success' }]);
  assert.equal(await replayLastVerdict({ ...own, currentCheckRunId: 8 }), null);
});

test('cosmetic flip still honours a live hold even after a prior success', async () => {
  // Held, not failed: the replayed verdict says so instead of passing plainly.
  const f = replayFixture([{ id: 7, status: 'completed', conclusion: 'success' }], [{ name: 'hold' }]);
  const verdict = await replayLastVerdict(f);
  assert.ok(isHeldVerdict(verdict), verdict);
  assert.match(verdict, /held by label hold; replayed native-queue-policy run 7/);
  // Any other blocking label still fails the replay.
  const blocked = replayFixture([{ id: 7, status: 'completed', conclusion: 'success' }], [{ name: 'hold' }, { name: 'needs-human' }]);
  await assert.rejects(replayLastVerdict(blocked), /held by label needs-human/);
});

// hive#26914 on 2026-12-25: a label event started the run, attempt 1 ended red
// on a cancelled provider, and the re-run read attempt 1 as the verdict to
// replay. GitHub lists only the latest attempt of a run, so that check run has
// no job there and every re-run of the run failed on the identity check.
test('cosmetic flip re-run does not replay an earlier attempt of its own run', async () => {
  for (const conclusion of ['failure', 'success']) {
    const f = replayFixture([{ id: 7, status: 'completed', conclusion }]);
    f.context.runId = 3007;
    const paginate = f.github.paginate;
    f.github.paginate = async (method, args) => {
      const listed = await paginate(method, args);
      if (method !== 'jobs' || args.run_id !== 3007) return listed;
      return listed.map(job => ({
        ...job, id: 200008, status: 'in_progress', conclusion: null,
        check_run_url: 'https://api.github.com/repos/acme/widget/check-runs/8',
      }));
    };
    assert.equal(await replayLastVerdict(f), null, conclusion);
  }
});

test('replay ignores runs with a different name, head_sha or app id', async () => {
  for (const change of [
    { name: 'other-check' }, { head_sha: sha(99) }, { app: { id: DCO_APP_ID } }, { app: undefined },
  ]) {
    assert.equal(
      await replayLastVerdict(replayFixture([{ id: 7, status: 'completed', conclusion: 'success', ...change }])),
      null);
  }
});

test('replay rejects a same-named success run from another workflow', async () => {
  const run = { id: 7, status: 'completed', conclusion: 'success' };
  for (const override of [
    { path: '.github/workflows/forged.yml' },
    { event: 'workflow_dispatch' },
    { event: 'push' },
    { head_sha: sha(99) },
    { check_suite_id: 1 },
  ]) {
    await assert.rejects(replayLastVerdict(replayFixture([run], [], override)), /Unexpected workflow|identity mismatch/);
  }
  await assert.rejects(replayLastVerdict(replayFixture([
    { ...run, details_url: 'https://example.com/acme/widget/actions/runs/3007/job/1' },
  ])), /Invalid Actions provenance/);
  await assert.rejects(replayLastVerdict(replayFixture([
    { ...run, details_url: 'https://github.com/acme/widget/actions/runs/3008/job/1' },
  ])), /Unexpected workflow|identity mismatch/);
});

// --- hive-posted commit status as evidence for `verify PR contents` ---------

const HIVE_LOGIN = 'hive-gate[bot]';
const VERIFY = 'verify PR contents';
const repo = { owner: 'acme', repo: 'widget' };
const status = (id, state, over = {}) => ({
  id, context: VERIFY, state, creator: { login: HIVE_LOGIN, id: 4242 }, ...over,
});
const statusGithub = statuses => ({
  rest: { repos: { listCommitStatusesForRef: 'statuses' } },
  paginate: async (method, args) => {
    assert.equal(method, 'statuses');
    assert.equal(args.ref, sha(11));
    return clone(statuses);
  },
});

async function withEnv(overrides, fn) {
  const saved = new Map();
  for (const [key, value] of Object.entries(overrides)) {
    saved.set(key, process.env[key]);
    if (value === undefined) delete process.env[key]; else process.env[key] = value;
  }
  try {
    return await fn();
  } finally {
    for (const [key, value] of saved) {
      if (value === undefined) delete process.env[key]; else process.env[key] = value;
    }
  }
}

async function withCreator(login, fn) {
  return withEnv({ [HIVE_CREATOR_ENV]: login }, fn);
}

// Run with a config file the case writes itself. `login === null` writes no
// creator_login; a string writes it verbatim (including a malformed value).
async function withGateConfig(login, fn, env = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'native-queue-policy-gate-'));
  const file = path.join(dir, 'hive-pr-gate.json');
  fs.writeFileSync(file, JSON.stringify(login === null ? { _comment: 'no login' } : { creator_login: login }));
  try {
    return await withEnv({ ...env, [HIVE_GATE_CONFIG_ENV]: file }, fn);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

const removeRun = (f, name) => {
  const runs = f.state.runs.get(sha(11));
  runs.splice(runs.findIndex(r => r.name === name), 1);
};

test('legacy evidence is only widened: other contexts and the original verifier event are unchanged', () => {
  assert.deepEqual(POLICY_CHECKS[VERIFY], ['pr-verifier.yml', ['pull_request', 'pull_request_target', 'workflow_dispatch']]);
  assert.deepEqual(LEGACY_VERIFIER_EVENTS, ['pull_request', 'pull_request_target', 'workflow_dispatch']);
  assert.ok(POLICY_CHECKS[VERIFY][1].includes('pull_request_target'));
  assert.deepEqual(POLICY_CHECK_SOURCE, ['native-queue-policy.yml', ['pull_request', 'pull_request_target']]);
  assert.deepEqual(PR_EVENTS, ['pull_request', 'pull_request_target']);
  assert.deepEqual(POLICY_CHECKS.gate, ['docker.yml', ['push', 'pull_request']]);
  assert.equal(POLICY_CHECKS.DCO, null);
  assert.deepEqual(POLICY_CHECKS['changelog-fragment-guard'], ['changelog-fragment-guard.yml', ['pull_request']]);
  assert.deepEqual(POLICY_CHECKS['Sign-off survives the squash'], ['dco-squash-attribution.yml', ['pull_request']]);
  assert.deepEqual([...HIVE_STATUS_CHECKS], [VERIFY]);
});

test('legacy verifier evidence is accepted from pull_request, pull_request_target and workflow_dispatch', async () => {
  await withCreator(undefined, async () => {
    for (const verifierEvent of LEGACY_VERIFIER_EVENTS) {
      for (const prEvent of PR_EVENTS) {
        const f = fixture(prEvent);
        f.state.verifierEvent = verifierEvent;
        assert.match(await evaluate(f), /five existing policy providers/, `${verifierEvent} under ${prEvent}`);
      }
    }
    // Any other event for that workflow is still a provenance failure.
    for (const verifierEvent of ['push', 'schedule', 'issue_comment', 'merge_group']) {
      const f = fixture('pull_request');
      f.state.verifierEvent = verifierEvent;
      await assert.rejects(evaluate(f), /Unexpected workflow/);
    }
  });
});

test('hive status: only the configured creator counts, newest wins', async () => {
  const pass = (statuses, name = VERIFY) => assertHiveStatus(statusGithub(statuses), repo, sha(11), name, HIVE_LOGIN);
  await pass([status(1, 'success')]);
  // Older failure, newer success: newest wins.
  await pass([status(1, 'failure'), status(2, 'success')]);
  await pass([status(2, 'success'), status(1, 'error')]);
  // Newer failure beats an older success.
  await assert.rejects(pass([status(1, 'success'), status(2, 'failure')]), ProviderVerdict);
  // A newer pending status supersedes an older success: not yet evidence.
  await assert.rejects(pass([status(1, 'success'), status(2, 'pending')]), PendingEvidence);
  // Login comparison is case-insensitive (GitHub logins are).
  await assertHiveStatus(statusGithub([status(1, 'success', { creator: { login: 'HIVE-GATE[bot]' } })]),
    repo, sha(11), VERIFY, HIVE_LOGIN);
});

test('hive status: a spoofed creator is ignored, whatever its state or recency', async () => {
  const forged = (id, state) => status(id, state, { creator: { login: 'github-actions[bot]', id: 41898282 } });
  const run = statuses => assertHiveStatus(statusGithub(statuses), repo, sha(11), VERIFY, HIVE_LOGIN);
  // A forged success never satisfies the gate.
  await assert.rejects(run([forged(9, 'success')]), PendingEvidence);
  await assert.rejects(run([status(1, 'success', { creator: undefined }), status(2, 'success', { creator: {} })]), PendingEvidence);
  await assert.rejects(run([status(1, 'success', { creator: { login: 'hive-gate' } })]), PendingEvidence);
  await assert.rejects(run([status(1, 'success', { creator: { login: 'hive-gate[bot]x' } })]), PendingEvidence);
  // A newer forged success does not mask the genuine failure.
  await assert.rejects(run([status(1, 'failure'), forged(9, 'success')]), ProviderVerdict);
  // A newer forged failure does not mask the genuine success.
  await run([status(1, 'success'), forged(9, 'failure')]);
  // A genuine success for another context is not evidence for this one.
  await assert.rejects(run([status(1, 'success', { context: 'DCO' })]), PendingEvidence);
});

test('hive status: missing and pending are pending evidence, failure and error are verdicts', async () => {
  const run = statuses => assertHiveStatus(statusGithub(statuses), repo, sha(11), VERIFY, HIVE_LOGIN);
  await assert.rejects(run([]), error => error instanceof PendingEvidence && /Missing hive verify PR contents/.test(error.message));
  await assert.rejects(run([status(1, 'pending')]), PendingEvidence);
  for (const state of ['failure', 'error']) {
    await assert.rejects(run([status(1, state)]), error => {
      assert.ok(error instanceof ProviderVerdict);
      assert.ok(!(error instanceof PendingEvidence));
      assert.equal(error.conclusion, state);
      assert.match(error.message, new RegExp(`hive verify PR contents status: ${state} on ${sha(11)}`));
      return true;
    });
  }
});

test('hive status: no variable and no config means not configured, never any creator', async () => {
  for (const value of [undefined, '', '   ']) {
    await withCreator(value, async () => {
      assert.equal(hiveCreatorLogin(), '');
      const github = statusGithub([status(1, 'success'), status(2, 'success', { creator: { login: 'anyone' } })]);
      await assert.rejects(assertHiveStatus(github, repo, sha(11), VERIFY),
        error => !(error instanceof PendingEvidence) && !(error instanceof ProviderVerdict) && /not configured/.test(error.message));
    });
  }
  // A config file that names no login is the same as no config.
  await withGateConfig(null, async () => {
    assert.equal(hiveCreatorLogin(), '');
    await assert.rejects(assertHiveStatus(statusGithub([status(1, 'success')]), repo, sha(11), VERIFY), /not configured/);
  }, { [HIVE_CREATOR_ENV]: '' });
  await withCreator(` ${HIVE_LOGIN} `, async () => {
    assert.equal(hiveCreatorLogin(), HIVE_LOGIN);
    await assertHiveStatus(statusGithub([status(1, 'success')]), repo, sha(11), VERIFY);
  });
});

// #21074: fork-originated `pull_request` runs receive no repository variables,
// so HIVE_PR_GATE_CREATOR_LOGIN is empty. The checked-in base-branch config,
// from the trusted checkout the workflow already makes, must configure it.
test('fork-shaped run: empty variable falls back to the checked-in base-branch config', async () => {
  await withGateConfig(HIVE_LOGIN, async () => {
    assert.equal(process.env[HIVE_CREATOR_ENV], '');
    assert.equal(hiveCreatorLogin(), HIVE_LOGIN);
    await assertHiveStatus(statusGithub([status(1, 'success')]), repo, sha(11), VERIFY);
    // End to end: the hive status is the only evidence the head carries.
    for (const prEvent of PR_EVENTS) {
      const f = fixture(prEvent);
      removeRun(f, VERIFY);
      f.state.statuses = [status(1, 'success')];
      assert.match(await evaluate(f), /five existing policy providers.*hive status accepted for verify PR contents/);
    }
  }, { [HIVE_CREATOR_ENV]: '' });
});

test('the checked-in config names this repository hive bot', () => {
  // Guard the file the fork runs depend on, and prove the path is anchored to
  // this script's checkout rather than the working directory.
  assert.equal(path.basename(HIVE_GATE_CONFIG_DEFAULT), 'hive-pr-gate.json');
  const configPath = hiveGateConfigPath({});
  assert.ok(configPath.endsWith(path.join('.github', 'hive-pr-gate.json')), configPath);
  assert.equal(hiveCreatorLoginFromConfig(configPath), 'hivecommons-hive[bot]');
  assert.equal(hiveCreatorLogin({}), 'hivecommons-hive[bot]');
});

test('gate config: a different creator is still rejected with the config present', async () => {
  await withGateConfig(HIVE_LOGIN, async () => {
    // Spoofed successes and other-context statuses never satisfy the gate.
    await assert.rejects(assertHiveStatus(statusGithub([
      status(1, 'success', { creator: { login: 'github-actions[bot]', id: 41898282 } }),
      status(2, 'success', { creator: { login: 'hive-gate[bot]x' } }),
      status(3, 'success', { creator: { login: 'hive-gate' } }),
    ]), repo, sha(11), VERIFY), PendingEvidence);
    // A genuine failure still outranks a newer forged success.
    await assert.rejects(assertHiveStatus(statusGithub([
      status(1, 'failure'), status(9, 'success', { creator: { login: 'someone-else[bot]' } }),
    ]), repo, sha(11), VERIFY), ProviderVerdict);
    // And the whole gate fails on a forged-only success.
    const f = fixture('pull_request');
    removeRun(f, VERIFY);
    f.state.statuses = [status(1, 'success', { creator: { login: 'someone-else[bot]' } })];
    await assert.rejects(evaluate(f), error => error instanceof PendingEvidence && /Missing verify PR contents/.test(error.message));
  }, { [HIVE_CREATOR_ENV]: '' });
});

test('gate config: a non-blank variable still wins over the file', async () => {
  await withGateConfig('file-login[bot]', async () => {
    assert.equal(hiveCreatorLogin(), HIVE_LOGIN);
    await assertHiveStatus(statusGithub([status(1, 'success')]), repo, sha(11), VERIFY);
    // The file's login is not evidence while the variable is set.
    await assert.rejects(assertHiveStatus(statusGithub([
      status(1, 'success', { creator: { login: 'file-login[bot]' } }),
    ]), repo, sha(11), VERIFY), PendingEvidence);
  }, { [HIVE_CREATOR_ENV]: ` ${HIVE_LOGIN} ` });
});

test('gate config: read only from the trusted checkout, never from PR data', async () => {
  const configPath = hiveGateConfigPath({});
  const saved = process.cwd();
  try {
    process.chdir(os.tmpdir());
    // Resolution ignores the working directory: a decoy config beside it is
    // never read, and the checkout's own file still supplies the login.
    assert.equal(hiveGateConfigPath({}), configPath);
    assert.equal(hiveCreatorLogin({}), 'hivecommons-hive[bot]');
  } finally {
    process.chdir(saved);
  }
  // The resolver takes only the environment; nothing in a PR-shaped payload
  // can redirect it. An absolute override is the only other source.
  assert.equal(hiveGateConfigPath({ [HIVE_GATE_CONFIG_ENV]: '  ' }), configPath);
  const decoy = path.join(os.tmpdir(), 'decoy-hive-pr-gate.json');
  assert.equal(hiveGateConfigPath({ [HIVE_GATE_CONFIG_ENV]: decoy }), decoy);
});

test('gate config: malformed config or a wildcard is a plain error, never unset', async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'native-queue-policy-bad-'));
  try {
    const badJson = path.join(dir, 'bad.json');
    fs.writeFileSync(badJson, '{not json');
    assert.throws(() => hiveCreatorLoginFromConfig(badJson), /not valid JSON/);
    const wildcard = path.join(dir, 'wildcard.json');
    fs.writeFileSync(wildcard, JSON.stringify({ creator_login: '*' }));
    assert.throws(() => hiveCreatorLoginFromConfig(wildcard), /not a wildcard/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('gate without the variable ignores hive statuses entirely and behaves as before', async () => {
  await withCreator(undefined, async () => {
    for (const prEvent of PR_EVENTS) {
      // A missing legacy verifier stays pending, even with a hive success on the head.
      const f = fixture(prEvent);
      removeRun(f, VERIFY);
      f.state.statuses = [status(1, 'success')];
      await assert.rejects(evaluate(f), error => error instanceof PendingEvidence && /Missing verify PR contents/.test(error.message));
      assert.equal(f.state.statusReads, 0);
      // A red legacy verifier stays a verdict.
      const g = fixture(prEvent);
      g.state.runs.get(sha(11)).find(r => r.name === VERIFY).conclusion = 'failure';
      g.state.statuses = [status(1, 'success')];
      await assert.rejects(evaluate(g), ProviderVerdict);
      assert.equal(g.state.statusReads, 0);
    }
  });
});

test('gate with the variable accepts either provider for verify PR contents', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    for (const prEvent of PR_EVENTS) {
      // Legacy green: accepted exactly as before, without consulting statuses.
      const legacy = fixture(prEvent);
      assert.match(await evaluate(legacy), /five existing policy providers/);
      assert.doesNotMatch(await evaluate(fixture(prEvent)), /hive status/);
      assert.equal(legacy.state.statusReads, 0);
      // Hive only: no verifier run at all.
      const hive = fixture(prEvent);
      removeRun(hive, VERIFY);
      hive.state.statuses = [status(1, 'success')];
      assert.match(await evaluate(hive), /five existing policy providers.*hive status accepted for verify PR contents/);
      // Legacy red but the hive status is green: either provider suffices.
      const mixed = fixture(prEvent);
      mixed.state.runs.get(sha(11)).find(r => r.name === VERIFY).conclusion = 'failure';
      mixed.state.statuses = [status(1, 'success')];
      assert.match(await evaluate(mixed), /hive status accepted/);
    }
  });
});

test('gate with the variable: a forged status never satisfies it, missing waits, failure is a verdict', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    for (const prEvent of PR_EVENTS) {
      const forged = fixture(prEvent);
      removeRun(forged, VERIFY);
      forged.state.statuses = [status(1, 'success', { creator: { login: 'github-actions[bot]', id: 41898282 } })];
      await assert.rejects(evaluate(forged), PendingEvidence);

      const missing = fixture(prEvent);
      removeRun(missing, VERIFY);
      await assert.rejects(evaluate(missing), error => error instanceof PendingEvidence && /Missing verify PR contents/.test(error.message));

      const pending = fixture(prEvent);
      removeRun(pending, VERIFY);
      pending.state.statuses = [status(1, 'pending')];
      await assert.rejects(evaluate(pending), PendingEvidence);

      const failed = fixture(prEvent);
      removeRun(failed, VERIFY);
      failed.state.statuses = [status(1, 'failure')];
      await assert.rejects(evaluate(failed), error => error instanceof ProviderVerdict && error.provider === 'hive verify PR contents status');

      // A legacy verdict is not hidden behind a pending hive status.
      const legacyRed = fixture(prEvent);
      legacyRed.state.runs.get(sha(11)).find(r => r.name === VERIFY).conclusion = 'failure';
      await assert.rejects(evaluate(legacyRed), error => error instanceof ProviderVerdict && error.provider === VERIFY);

      // A legacy provenance failure stays a hard failure when the hive status is absent.
      const untrusted = fixture(prEvent);
      untrusted.state.verifierEvent = 'push';
      await assert.rejects(evaluate(untrusted), error => !(error instanceof PendingEvidence) && /Unexpected workflow/.test(error.message));
    }
  });
});

test('a hive status satisfies only verify PR contents, never another required context', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    for (const name of Object.keys(POLICY_CHECKS).filter(n => n !== VERIFY)) {
      const f = fixture('pull_request');
      removeRun(f, name);
      f.state.statuses = [status(1, 'success', { context: name })];
      await assert.rejects(evaluate(f), PendingEvidence, name);
    }
  });
});

test('merge-group evidence accepts either provider for verify PR contents per member head', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    const f = fixture();
    for (const n of [1, 2]) {
      const runs = f.state.runs.get(sha(10 + n));
      runs.splice(runs.findIndex(r => r.name === VERIFY), 1);
    }
    // The verifier is gone on both heads: statuses for the heads decide.
    f.github.paginate = (base => async (method, args) => (method === 'statuses'
      ? [status(1, 'success')] : base(method, args)))(f.github.paginate);
    assert.match(await evaluate(f), /validated all 2 member heads.*hive status accepted for verify PR contents/);
    // A forged status leaves the group pending.
    const g = fixture();
    for (const n of [1, 2]) {
      const runs = g.state.runs.get(sha(10 + n));
      runs.splice(runs.findIndex(r => r.name === VERIFY), 1);
    }
    g.github.paginate = (base => async (method, args) => (method === 'statuses'
      ? [status(1, 'success', { creator: { login: 'mallory' } })] : base(method, args)))(g.github.paginate);
    await assert.rejects(evaluate(g), PendingEvidence);
  });
});

test('forward-merge DCO path still works with the hive provider configured', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    const f = forwardMergeFixture();
    assert.match(await assertEvidence(f.github, f.context.repo, 1, sha(11), POLICY_CHECKS, f.state.prs[0]), /prow dco/);
  });
});

test('cosmetic-flip replay accepts a prior native-queue-policy success from either PR event', async () => {
  for (const prEvent of PR_EVENTS) {
    for (const runEvent of PR_EVENTS) {
      const f = replayFixture([{ id: 7, status: 'completed', conclusion: 'success' }], [], { event: runEvent }, prEvent);
      assert.match(await replayLastVerdict(f), /run 7 \(success\)/, `${runEvent} run under ${prEvent}`);
    }
  }
});

test('forward-merge fixture runs under the plain pull_request event too', async () => {
  const f = forwardMergeFixture();
  f.context.eventName = 'pull_request';
  assert.match(await evaluate(f), /prow dco/);
});

test('a red sign-off provider names the multi-author rule; other providers do not', () => {
  for (const name of ['DCO', 'Sign-off survives the squash']) {
    assert.ok(new ProviderVerdict(name, 'failure', sha(11)).message.includes(SIGNOFF_RULE_HINT), name);
  }
  assert.ok(!new ProviderVerdict('changelog-fragment-guard', 'failure', sha(11)).message.includes(SIGNOFF_RULE_HINT));
  // The verdict stays a hard failure: a legitimate multi-author PR is only blocked by a genuinely red provider.
  assert.equal(new ProviderVerdict('DCO', 'action_required', sha(11)).conclusion, 'action_required');
});

// --- a late or unrecorded hive status must not strand the check (#26079) ----

// What the gate posts when it could not record PR Type or PR Issue.
const UNRECORDED = 'The hive could not record PR Issue on this head; add or remove a label to retry. Not a verdict on the PR.';

test('the recording-failure wording is the one the hive gate posts', () => {
  const gate = fs.readFileSync(path.resolve(__dirname, '..', '..', 'src', 'pkg', 'prgate', 'gate.go'), 'utf8');
  assert.ok(gate.includes(`StatusDescription("${HIVE_UNRECORDED_PREFIX}"`),
    'unrecordedWrapper in src/pkg/prgate/gate.go no longer starts with HIVE_UNRECORDED_PREFIX');
  assert.ok(UNRECORDED.startsWith(HIVE_UNRECORDED_PREFIX));
});

test('hive status: the gate recording failure is pending evidence, every other red status stays a verdict', async () => {
  const run = statuses => assertHiveStatus(statusGithub(statuses), repo, sha(11), VERIFY, HIVE_LOGIN);
  await assert.rejects(run([status(1, 'failure', { description: UNRECORDED })]), error => {
    assert.ok(error instanceof PendingEvidence);
    assert.ok(!(error instanceof ProviderVerdict));
    assert.equal(error.hiveRecordingFailure, true);
    assert.match(error.message, /recording failure, not a verdict/);
    assert.match(error.message, new RegExp(sha(11)));
    return true;
  });
  // It never supplies evidence: a later success is still what passes.
  await run([status(1, 'failure', { description: UNRECORDED }), status(2, 'success')]);
  // Only that wording, only as a failure, only from the configured creator.
  for (const red of [
    status(1, 'failure'),
    status(1, 'failure', { description: null }),
    status(1, 'failure', { description: 'PR title has no type prefix' }),
    status(1, 'failure', { description: `x ${UNRECORDED}` }),
    status(1, 'error', { description: UNRECORDED }),
  ]) {
    await assert.rejects(run([red]), error => error instanceof ProviderVerdict && !(error instanceof PendingEvidence));
  }
  await assert.rejects(
    run([status(9, 'failure', { description: UNRECORDED, creator: { login: 'github-actions[bot]', id: 41898282 } })]),
    error => error instanceof PendingEvidence && !error.hiveRecordingFailure && /Missing hive verify PR contents/.test(error.message));
  assert.equal(hiveRecordingFailure(undefined), false);
  assert.equal(hiveRecordingFailure({ state: 'success', description: UNRECORDED }), false);
});

test('gate: a recording failure waits and is named; it does not hide a legacy verdict', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    for (const prEvent of PR_EVENTS) {
      const unrecorded = fixture(prEvent);
      removeRun(unrecorded, VERIFY);
      unrecorded.state.statuses = [status(1, 'failure', { description: UNRECORDED })];
      await assert.rejects(evaluate(unrecorded),
        error => error instanceof PendingEvidence && /recording failure, not a verdict/.test(error.message));

      // The same head passes once the gate posts the real status.
      unrecorded.state.statuses.push(status(2, 'success'));
      assert.match(await evaluate(unrecorded), /hive status accepted for verify PR contents/);

      const legacyRed = fixture(prEvent);
      legacyRed.state.runs.get(sha(11)).find(r => r.name === VERIFY).conclusion = 'failure';
      legacyRed.state.statuses = [status(1, 'failure', { description: UNRECORDED })];
      await assert.rejects(evaluate(legacyRed), error => error instanceof ProviderVerdict && error.provider === VERIFY);
    }
  });
});

// A clock the injected sleep advances, so the wait runs without real time.
function fakeClock(perEvaluateMs = 0) {
  const clock = { at: 1_000_000, slept: [], pending: [] };
  clock.now = () => clock.at;
  clock.sleep = async ms => { clock.slept.push(ms); clock.at += ms; };
  clock.onPending = message => { clock.pending.push(message); clock.at += perEvaluateMs; };
  return clock;
}

test('the evidence wait returns the verdict as soon as the hive status lands', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    const f = fixture('pull_request');
    removeRun(f, VERIFY);
    const clock = fakeClock();
    const polls = 3;
    clock.sleep = async ms => {
      clock.slept.push(ms);
      clock.at += ms;
      if (clock.slept.length === polls) f.state.statuses = [status(1, 'success')];
    };
    const verdict = await waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep });
    assert.match(verdict, /hive status accepted for verify PR contents/);
    assert.deepEqual(clock.slept, Array(polls).fill(EVIDENCE_POLL_SECONDS * 1000));
    assert.equal(clock.pending.length, polls);
    assert.ok(clock.pending.every(m => /Missing verify PR contents/.test(m)));
  });
});

test('the evidence wait ends as a named timeout inside its wall-clock budget, however slow each poll is', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    const budgetMs = EVIDENCE_WAIT_MINUTES * 60 * 1000;
    // 3s of API reads per poll is what made 90 polls outlast the job timeout.
    for (const perEvaluateMs of [0, 3000, 45000]) {
      const f = fixture('pull_request');
      removeRun(f, VERIFY);
      const clock = fakeClock(perEvaluateMs);
      const started = clock.at;
      await assert.rejects(
        waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }),
        error => {
          assert.ok(error instanceof EvidenceTimeout);
          assert.ok(!(error instanceof PendingEvidence) && !(error instanceof ProviderVerdict));
          assert.ok(error.message.startsWith(`${EVIDENCE_TIMEOUT_PREFIX} after ${EVIDENCE_WAIT_MINUTES} min: `));
          assert.match(error.message, new RegExp(`Missing verify PR contents on ${sha(11)}`));
          assert.match(error.message, /not a verdict on the PR and no source change is requested/);
          assert.equal(error.pending, `Missing verify PR contents on ${sha(11)}`);
          assert.ok(error.cause instanceof PendingEvidence);
          return true;
        });
      assert.ok(clock.at - started <= budgetMs, `waited ${clock.at - started}ms of a ${budgetMs}ms budget`);
      assert.ok(clock.slept.length > 0);
    }
    // With instant polls the whole budget is used: one poll per interval.
    const f = fixture('pull_request');
    removeRun(f, VERIFY);
    const clock = fakeClock();
    await assert.rejects(waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }), EvidenceTimeout);
    // The polls back off on the schedule in EVIDENCE_POLL_BACKOFF, so a
    // provider that never reports is read far fewer times than once per 15s.
    const expected = [];
    for (let elapsed = 0; elapsed + pollDelayMs(elapsed) <= budgetMs; elapsed += pollDelayMs(elapsed)) {
      expected.push(pollDelayMs(elapsed));
    }
    assert.deepEqual(clock.slept, expected);
    assert.equal(expected[0], EVIDENCE_POLL_SECONDS * 1000);
    assert.equal(expected.at(-1), EVIDENCE_POLL_BACKOFF.at(-1)[0] * 1000);
    assert.ok(expected.length < budgetMs / (EVIDENCE_POLL_SECONDS * 1000) / 2,
      `${expected.length} polls is not under half of one per ${EVIDENCE_POLL_SECONDS}s`);
  });
});

test('the poll interval only grows, on the documented steps, and never drops below the first interval', () => {
  const minute = 60 * 1000;
  assert.deepEqual(EVIDENCE_POLL_BACKOFF[0], [EVIDENCE_POLL_SECONDS, 0]);
  for (let i = 1; i < EVIDENCE_POLL_BACKOFF.length; i++) {
    assert.ok(EVIDENCE_POLL_BACKOFF[i][0] > EVIDENCE_POLL_BACKOFF[i - 1][0]);
    assert.ok(EVIDENCE_POLL_BACKOFF[i][1] > EVIDENCE_POLL_BACKOFF[i - 1][1]);
    assert.ok(EVIDENCE_POLL_BACKOFF[i][1] < EVIDENCE_WAIT_MINUTES);
  }
  for (const [seconds, fromMinute] of EVIDENCE_POLL_BACKOFF) {
    assert.equal(pollDelayMs(fromMinute * minute), seconds * 1000);
    if (fromMinute > 0) assert.ok(pollDelayMs(fromMinute * minute - 1) < seconds * 1000);
  }
  assert.equal(pollDelayMs(EVIDENCE_WAIT_MINUTES * minute), EVIDENCE_POLL_BACKOFF.at(-1)[0] * 1000);
  // A caller that asks for a slower first interval is never polled faster.
  assert.equal(pollDelayMs(0, 45 * 1000), 45 * 1000);
  assert.equal(pollDelayMs(3 * minute, 45 * 1000), 45 * 1000);
  assert.equal(pollDelayMs(10 * minute, 45 * 1000), 60 * 1000);
});

// What Octokit throws for a refused request: the status, GitHub's wording and
// the response headers, lower-cased.
const refused = (status, message, headers = {}) =>
  Object.assign(new Error(message), { status, response: { headers } });
const PRIMARY_WORDING = 'API rate limit exceeded for installation. If you reach out to GitHub Support for help, ' +
  'please include the request ID 0000:000000:000000:000000:00000000 and timestamp 2026-12-22 14:02:31 UTC.';
const SECONDARY_WORDING = 'You have exceeded a secondary rate limit. Please wait a few minutes before you try again.';

test('rateLimitOf recognises primary and secondary limits and nothing else', () => {
  const nowMs = 1_700_000_000_000;
  const resetIn = seconds => String(nowMs / 1000 + seconds);
  // Primary: the reset header names when the budget returns.
  assert.deepEqual(
    rateLimitOf(refused(403, PRIMARY_WORDING, { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': resetIn(600) }), nowMs),
    { kind: RATE_LIMIT_PRIMARY, retryAtMs: nowMs + 600 * 1000 });
  // The headers alone are enough, whatever the wording, and so is a 429.
  assert.deepEqual(
    rateLimitOf(refused(429, 'Forbidden', { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': resetIn(30) }), nowMs),
    { kind: RATE_LIMIT_PRIMARY, retryAtMs: nowMs + 30 * 1000 });
  // The wording alone is enough; with no reset named the default wait applies.
  const fallback = nowMs + RATE_LIMIT_DEFAULT_WAIT_SECONDS * 1000;
  assert.deepEqual(rateLimitOf(refused(403, PRIMARY_WORDING), nowMs), { kind: RATE_LIMIT_PRIMARY, retryAtMs: fallback });
  // A reset already in the past is not a time to retry at.
  assert.deepEqual(
    rateLimitOf(refused(403, PRIMARY_WORDING, { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': resetIn(-5) }), nowMs),
    { kind: RATE_LIMIT_PRIMARY, retryAtMs: fallback });
  // Secondary: retry-after, or the default wait when it is absent.
  assert.deepEqual(rateLimitOf(refused(403, SECONDARY_WORDING, { 'retry-after': '90' }), nowMs),
    { kind: RATE_LIMIT_SECONDARY, retryAtMs: nowMs + 90 * 1000 });
  assert.deepEqual(rateLimitOf(refused(429, 'Too Many Requests', { 'retry-after': '7' }), nowMs),
    { kind: RATE_LIMIT_SECONDARY, retryAtMs: nowMs + 7 * 1000 });
  assert.deepEqual(rateLimitOf(refused(403, SECONDARY_WORDING), nowMs), { kind: RATE_LIMIT_SECONDARY, retryAtMs: fallback });
  // Both named: the later one, since both must have passed.
  assert.deepEqual(
    rateLimitOf(refused(403, PRIMARY_WORDING,
      { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': resetIn(600), 'retry-after': '20' }), nowMs),
    { kind: RATE_LIMIT_PRIMARY, retryAtMs: nowMs + 600 * 1000 });
  // A budget that is not spent does not make a reset header a rate limit.
  assert.equal(rateLimitOf(refused(403, 'Resource not accessible by integration',
    { 'x-ratelimit-remaining': '4000', 'x-ratelimit-reset': resetIn(600) }), nowMs), null);
  // Not a rate limit: a permission 403, a missing ref, a 5xx, a non-HTTP failure.
  for (const error of [
    refused(403, 'Resource not accessible by integration'),
    refused(403, 'Forbidden', { 'x-ratelimit-remaining': '', 'retry-after': '' }),
    refused(404, PRIMARY_WORDING, { 'x-ratelimit-remaining': '0' }),
    refused(500, SECONDARY_WORDING, { 'retry-after': '5' }),
    new Error(PRIMARY_WORDING), undefined, null,
  ]) {
    assert.equal(rateLimitOf(error, nowMs), null);
    assert.equal(isRateLimitError(error), false);
  }
  assert.equal(isRateLimitError(refused(403, PRIMARY_WORDING)), true);
  assert.equal(isRateLimitError(new RateLimited({ kind: RATE_LIMIT_PRIMARY, retryAtMs: nowMs }, new Error('x'))), true);
});

// Fail the nth and later check-run listings with error until clear() is called.
function limitChecks(f, error, from = 1) {
  const paginate = f.github.paginate;
  const state = { limited: true, refusedReads: 0, checkReads: 0 };
  f.github.paginate = async (method, args) => {
    if (method === 'checks') {
      state.checkReads++;
      if (state.limited && state.checkReads >= from) {
        state.refusedReads++;
        throw error;
      }
    }
    return paginate(method, args);
  };
  state.clear = () => { state.limited = false; };
  return state;
}

test('a rate-limited read is pending evidence, never a verdict, on both events', async () => {
  for (const eventName of [...PR_EVENTS, 'merge_group']) {
    const f = fixture(eventName);
    const nowMs = 2_000_000_000_000;
    const limited = limitChecks(f, refused(403, PRIMARY_WORDING,
      { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': String(nowMs / 1000 + 120) }));
    await assert.rejects(evaluate({ ...f, now: () => nowMs }), error => {
      assert.ok(error instanceof RateLimited && error instanceof PendingEvidence);
      assert.ok(!(error instanceof ProviderVerdict) && !(error instanceof EvidenceTimeout));
      assert.equal(error.kind, RATE_LIMIT_PRIMARY);
      assert.equal(error.retryAtMs, nowMs + 120 * 1000);
      assert.equal(error.cause.status, 403);
      assert.match(error.message, /GitHub API primary rate limit \(API rate limit exceeded for installation/);
      return true;
    });
    limited.clear();
    assert.match(await evaluate(f), /policy providers succeeded|validated all/);
  }
});

test('the evidence wait sleeps to the reset GitHub named and then returns the verdict', async () => {
  for (const [headers, message, waitSeconds] of [
    [{ 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': 'RESET' }, PRIMARY_WORDING, 400],
    [{ 'retry-after': '75' }, SECONDARY_WORDING, 75],
  ]) {
    const f = fixture('pull_request');
    const clock = fakeClock();
    if (headers['x-ratelimit-reset']) headers['x-ratelimit-reset'] = String(clock.at / 1000 + waitSeconds);
    const limited = limitChecks(f, refused(403, message, headers));
    const sleep = clock.sleep;
    clock.sleep = async ms => { await sleep(ms); limited.clear(); };
    const verdict = await waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep });
    assert.match(verdict, /policy providers succeeded/);
    // One sleep, to just past the reset: the budget is not probed on the way.
    assert.deepEqual(clock.slept, [(waitSeconds + RATE_LIMIT_RESET_PAD_SECONDS) * 1000]);
    assert.equal(limited.refusedReads, 1);
    assert.match(clock.pending[0], /rate limit .*budget returns at /);
  }
});

test('a short retry-after never polls faster than the evidence poll', async () => {
  const f = fixture('pull_request');
  const clock = fakeClock();
  const limited = limitChecks(f, refused(429, SECONDARY_WORDING, { 'retry-after': '1' }));
  const sleep = clock.sleep;
  clock.sleep = async ms => { await sleep(ms); limited.clear(); };
  await waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep });
  assert.deepEqual(clock.slept, [EVIDENCE_POLL_SECONDS * 1000]);
});

test('a reset past the wait ends as the named rate-limit failure at once, not as a verdict or a timeout', async () => {
  const budgetSeconds = EVIDENCE_WAIT_MINUTES * 60;
  for (const eventName of ['pull_request', 'merge_group']) {
    const f = fixture(eventName);
    const clock = fakeClock();
    const reset = clock.at / 1000 + budgetSeconds;
    limitChecks(f, refused(403, PRIMARY_WORDING, { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': String(reset) }));
    await assert.rejects(
      waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }),
      error => {
        assert.ok(error instanceof RateLimitExhausted);
        assert.ok(!(error instanceof PendingEvidence) && !(error instanceof EvidenceTimeout) && !(error instanceof ProviderVerdict));
        assert.ok(error.message.startsWith(`${RATE_LIMIT_PREFIX}: `));
        // The hive matches this wording, lower-cased, to read the failed job as
        // infrastructure (apiRateLimitSignatures in src/pkg/github/ci_git_transport.go).
        assert.ok(error.message.toLowerCase().startsWith('rate limited: the github api '));
        assert.match(error.message, new RegExp(`returns at ${new Date(reset * 1000).toISOString().replace('.', '\\.')}`));
        assert.match(error.message, /not a verdict on the PR and no source change is requested/);
        assert.equal(error.kind, RATE_LIMIT_PRIMARY);
        assert.equal(error.retryAtMs, reset * 1000);
        assert.ok(error.cause instanceof RateLimited);
        return true;
      });
    // Nothing is gained by holding the runner: it ends without sleeping.
    assert.deepEqual(clock.slept, []);
  }
  // The last reset that still fits is waited for; one second later is not.
  for (const [slack, fits] of [[0, true], [1, false]]) {
    const f = fixture('pull_request');
    const clock = fakeClock();
    const reset = clock.at / 1000 + budgetSeconds - RATE_LIMIT_RESET_PAD_SECONDS + slack;
    const limited = limitChecks(f, refused(403, PRIMARY_WORDING, { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': String(reset) }));
    const sleep = clock.sleep;
    clock.sleep = async ms => { await sleep(ms); limited.clear(); };
    const wait = waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep });
    if (fits) assert.match(await wait, /policy providers succeeded/);
    else await assert.rejects(wait, RateLimitExhausted);
  }
});

test('a rate limit that outlasts every retry ends as the named rate-limit failure inside the budget', async () => {
  const f = fixture('pull_request');
  const clock = fakeClock();
  const started = clock.at;
  // No reset named: each refusal waits the default, until the budget is spent.
  const limited = limitChecks(f, refused(403, SECONDARY_WORDING));
  await assert.rejects(waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }),
    error => error instanceof RateLimitExhausted && error.kind === RATE_LIMIT_SECONDARY);
  assert.ok(clock.at - started <= EVIDENCE_WAIT_MINUTES * 60 * 1000);
  assert.ok(clock.slept.length > 1 && clock.slept.every(ms => ms >= RATE_LIMIT_DEFAULT_WAIT_SECONDS * 1000));
  assert.equal(limited.refusedReads, clock.slept.length + 1);
});

test('a rate limit never turns a verdict green: the red provider is still the answer after the reset', async () => {
  const f = fixture('pull_request');
  f.state.runs.get(sha(11)).find(r => r.name === 'changelog-fragment-guard').conclusion = 'failure';
  const clock = fakeClock();
  const limited = limitChecks(f, refused(403, SECONDARY_WORDING, { 'retry-after': '30' }));
  const sleep = clock.sleep;
  clock.sleep = async ms => { await sleep(ms); limited.clear(); };
  await assert.rejects(waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }),
    error => error instanceof ProviderVerdict && error.provider === 'changelog-fragment-guard');
  assert.equal(clock.slept.length, 1);
});

test('the evidence wait binds each finished provider once, not once per poll', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    const f = fixture('pull_request');
    removeRun(f, VERIFY);
    const reads = { workflowRuns: 0, jobs: 0 };
    const getWorkflowRun = f.github.rest.actions.getWorkflowRun;
    f.github.rest.actions.getWorkflowRun = async args => { reads.workflowRuns++; return getWorkflowRun(args); };
    const paginate = f.github.paginate;
    f.github.paginate = async (method, args) => {
      if (method === 'jobs') reads.jobs++;
      return paginate(method, args);
    };
    const clock = fakeClock();
    const polls = 5;
    clock.sleep = async ms => {
      clock.slept.push(ms);
      clock.at += ms;
      if (clock.slept.length === polls) f.state.statuses = [status(1, 'success')];
    };
    await waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep });
    // gate, changelog-fragment-guard and the squash sign-off are Actions
    // providers: one workflow-run read and one job listing each, in all.
    const actionsProviders = Object.entries(POLICY_CHECKS).filter(([name, source]) => source && name !== VERIFY).length;
    assert.equal(reads.workflowRuns, actionsProviders);
    assert.equal(reads.jobs, actionsProviders);
    // The hive status is still read on every poll: only bindings are kept.
    assert.equal(f.state.statusReads, polls + 1);
  });
});

test('a kept binding is never reused for another check run, conclusion or head', async () => {
  const f = fixture('pull_request');
  const repo = f.context.repo;
  const head = sha(11);
  const runs = f.state.runs.get(head);
  f.state.workflowHead = head;
  const gate = runs.find(r => r.name === 'gate');
  const proven = new Set();
  await assertActionsProvenance(f.github, repo, 1, head, gate, POLICY_CHECKS.gate, new Map(), proven);
  assert.equal(proven.size, 1);
  // The same question again makes no read at all.
  const none = { rest: { actions: { getWorkflowRun: async () => { throw new Error('read'); } } }, paginate: async () => { throw new Error('read'); } };
  await assertActionsProvenance(none, repo, 1, head, gate, POLICY_CHECKS.gate, new Map(), proven);
  // Anything else about the check run is a new question and is read again.
  for (const other of [
    { ...gate, id: gate.id + 1 },
    { ...gate, conclusion: 'failure' },
    { ...gate, check_suite: { id: 1 } },
    { ...gate, details_url: 'https://github.com/acme/widget/actions/runs/1001/job/1' },
  ]) {
    await assert.rejects(assertActionsProvenance(none, repo, 1, head, other, POLICY_CHECKS.gate, new Map(), proven), /read/);
  }
  await assert.rejects(assertActionsProvenance(none, repo, 1, sha(12), gate, POLICY_CHECKS.gate, new Map(), proven), /read/);
  await assert.rejects(assertActionsProvenance(none, repo, 2, head, gate, POLICY_CHECKS.gate, new Map(), proven), /read/);
  await assert.rejects(
    assertActionsProvenance(none, repo, 1, head, gate, ['feedback.yml', ['pull_request']], new Map(), proven), /read/);
  // A binding that fails is not kept, and without a set nothing is kept.
  const bad = new Set();
  await assert.rejects(
    assertActionsProvenance(f.github, repo, 1, head, { ...gate, check_suite: { id: 1 } }, POLICY_CHECKS.gate, new Map(), bad),
    /Check suite\/job identity mismatch/);
  assert.equal(bad.size, 0);
  await assertActionsProvenance(f.github, repo, 1, head, gate, POLICY_CHECKS.gate, new Map());
});

test('the evidence wait never waits on a verdict or a plain error', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    const red = fixture('pull_request');
    removeRun(red, VERIFY);
    red.state.statuses = [status(1, 'failure', { description: 'PR title has no type prefix' })];
    const clock = fakeClock();
    await assert.rejects(waitForEvidence({ ...red, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }),
      error => error instanceof ProviderVerdict && !(error instanceof EvidenceTimeout));
    assert.deepEqual(clock.slept, []);

    const draft = fixture('pull_request');
    draft.state.prs[0].draft = true;
    await assert.rejects(waitForEvidence({ ...draft, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }),
      error => !(error instanceof EvidenceTimeout) && /is a draft/.test(error.message));
    assert.deepEqual(clock.slept, []);
  });
});

test('a recording failure that never clears ends as the named timeout, not as a PR verdict', async () => {
  await withCreator(HIVE_LOGIN, async () => {
    const f = fixture('pull_request');
    removeRun(f, VERIFY);
    f.state.statuses = [status(1, 'failure', { description: UNRECORDED })];
    const clock = fakeClock();
    await assert.rejects(waitForEvidence({ ...f, onPending: clock.onPending, now: clock.now, sleep: clock.sleep }),
      error => error instanceof EvidenceTimeout && /recording failure, not a verdict/.test(error.message));
  });
});
