'use strict';

// Re-evaluate `native-queue-policy` when its evidence lands late (#26079).
//
// `verify PR contents` on a new head is a commit status the hive posts
// (src/pkg/prgate). A commit status does not fire `pull_request`, so when it
// arrives after the policy job stopped waiting, the dead run stays the newest
// `native-queue-policy` check on the head and an approved PR sits red with
// nothing to fix. native-queue-policy-reevaluate.yml runs this on the `status`
// event and re-runs that one policy run.
//
// It supplies no evidence and no verdict: the re-run is the policy job itself,
// which reads every provider on the exact head again. So the worst a wrong
// decision here can cost is one more read-only policy run.

const {
  PendingEvidence, ProviderVerdict, PR_EVENTS, POLICY_CHECK_NAME, POLICY_CHECK_SOURCE, HIVE_STATUS_CHECKS,
  EVIDENCE_TIMEOUT_PREFIX, assertHiveStatus, hiveCreatorLogin,
} = require('./native-queue-policy.cjs');

const SHA = /^[a-f0-9]{40}$/;
const POLICY_WORKFLOW_FILE = POLICY_CHECK_SOURCE[0];
const POLICY_WORKFLOW_PATH = `.github/workflows/${POLICY_WORKFLOW_FILE}`;
// A run is re-run only while its attempt is below this, so a head whose
// evidence keeps arriving late costs a bounded number of runs. The hive posts
// one success per head and title, so one re-run is the normal case.
const MAX_POLICY_RUN_ATTEMPTS = 3;
// Conclusions that carry no verdict of the policy: the job timeout cancelled
// the wait (workflows that predate the wall-clock budget), or GitHub timed
// the run out.
const NO_VERDICT_CONCLUSIONS = new Set(['cancelled', 'timed_out']);
// Repository variable HIVE_NATIVE_QUEUE_REEVALUATE=off keeps this workflow
// reporting what it would do without re-running anything.
const SWITCH_ENV = 'NATIVE_QUEUE_REEVALUATE';
const SWITCH_OFF = 'off';

function switchedOff(env = process.env) {
  const value = env?.[SWITCH_ENV];
  return typeof value === 'string' && value.trim().toLowerCase() === SWITCH_OFF;
}

// Whether the failed policy job of run ended on an expired evidence wait: its
// check run carries the EvidenceTimeout message as a failure annotation. Any
// other failure is the policy's verdict on the PR and is left alone.
async function failedOnEvidenceTimeout(github, repo, run) {
  const jobs = await github.paginate(github.rest.actions.listJobsForWorkflowRun, {
    ...repo, run_id: run.id, per_page: 100, filter: 'latest',
  });
  for (const job of jobs) {
    if (job.name !== POLICY_CHECK_NAME || job.conclusion !== 'failure') continue;
    const annotations = await github.paginate(github.rest.checks.listAnnotations, {
      ...repo, check_run_id: job.id, per_page: 100,
    });
    if (annotations.some(a => a.annotation_level === 'failure' && typeof a.message === 'string' &&
        a.message.includes(EVIDENCE_TIMEOUT_PREFIX))) {
      return true;
    }
  }
  return false;
}

// Decide what one `status` event means for the policy check on its commit.
// Returns { rerun: <run id or null>, reason }. It re-runs nothing itself.
async function decide({ github, context }) {
  const repo = context.repo;
  const event = context.payload;
  const skip = reason => ({ rerun: null, reason });
  if (context.eventName !== 'status') return skip(`unsupported event ${context.eventName}`);
  if (!HIVE_STATUS_CHECKS.has(event.context) || event.state !== 'success') {
    return skip(`status ${event.context} (${event.state}) is not hive evidence becoming green`);
  }
  const head = event.sha;
  if (typeof head !== 'string' || !SHA.test(head)) return skip('event carries no commit SHA');
  if (!hiveCreatorLogin()) return skip('hive status provider is not configured');
  // The payload only says a status of that name changed. Whether it is the
  // configured App bot's newest status on this commit is read from the API
  // with the policy's own check, so a status anyone else posts re-runs nothing.
  try {
    await assertHiveStatus(github, repo, head, event.context);
  } catch (error) {
    // Missing, pending, another creator's, or red again by the time it is
    // read: nothing here is green evidence, and the policy run reports a red
    // status itself.
    if (!(error instanceof PendingEvidence) && !(error instanceof ProviderVerdict)) throw error;
    return skip(`no green hive ${event.context} status on ${head}: ${error.message}`);
  }
  const runs = await github.paginate(github.rest.actions.listWorkflowRuns, {
    ...repo, workflow_id: POLICY_WORKFLOW_FILE, head_sha: head, per_page: 100,
  });
  // The newest PR-event run of the policy workflow on this exact head is the
  // one whose check the PR shows.
  const newest = runs
    .filter(r => r.head_sha === head && r.path === POLICY_WORKFLOW_PATH && PR_EVENTS.includes(r.event))
    .sort((a, b) => b.id - a.id)[0];
  if (!newest) return skip(`no ${POLICY_CHECK_NAME} run on ${head}`);
  if (newest.status !== 'completed') {
    return skip(`run ${newest.id} is ${newest.status}: it reads the status itself`);
  }
  if (newest.conclusion === 'success') return skip(`run ${newest.id} already succeeded`);
  if (!Number.isSafeInteger(newest.run_attempt) || newest.run_attempt >= MAX_POLICY_RUN_ATTEMPTS) {
    return skip(`run ${newest.id} is at attempt ${newest.run_attempt}: the re-run budget of ` +
      `${MAX_POLICY_RUN_ATTEMPTS} attempts is spent`);
  }
  if (NO_VERDICT_CONCLUSIONS.has(newest.conclusion)) {
    return { rerun: newest.id, reason: `run ${newest.id} ended ${newest.conclusion} on ${head} before the evidence landed` };
  }
  if (newest.conclusion === 'failure' && await failedOnEvidenceTimeout(github, repo, newest)) {
    return { rerun: newest.id, reason: `run ${newest.id} failed on an expired evidence wait on ${head}` };
  }
  return skip(`run ${newest.id} concluded ${newest.conclusion} for a reason of its own: a verdict, not a late provider`);
}

// decide, then re-run the failed jobs of the chosen run unless switched off.
async function reevaluate({ github, context, env = process.env }) {
  const decision = await decide({ github, context });
  if (decision.rerun === null) return `Nothing to re-evaluate: ${decision.reason}`;
  if (switchedOff(env)) return `Would re-run (${SWITCH_ENV}=${SWITCH_OFF}, nothing re-run): ${decision.reason}`;
  await github.rest.actions.reRunWorkflowFailedJobs({ ...context.repo, run_id: decision.rerun });
  return `Re-running ${POLICY_CHECK_NAME}: ${decision.reason}`;
}

module.exports = {
  MAX_POLICY_RUN_ATTEMPTS, NO_VERDICT_CONCLUSIONS, POLICY_WORKFLOW_FILE, POLICY_WORKFLOW_PATH,
  SWITCH_ENV, SWITCH_OFF, switchedOff, failedOnEvidenceTimeout, decide, reevaluate,
};
