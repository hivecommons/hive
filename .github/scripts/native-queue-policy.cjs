'use strict';

const fs = require('node:fs');
const path = require('node:path');

// This is an owned evidence gate, not a publisher of another App's statuses.
const ACTIONS_APP_ID = 15368;
const DCO_APP_ID = 1861;
// The PR-side events the gate and its legacy providers may run on.
// `pull_request_target` is blocked by default on public repositories from
// 2026-12-02, so the plain `pull_request` event is accepted beside it.
const PR_EVENTS = ['pull_request', 'pull_request_target'];
// Events of the retired pr-verifier.yml (#19040). Its check runs are still
// accepted on heads that carry one from before the retirement; a new head
// gets `verify PR contents` only as the hive's commit status.
const LEGACY_VERIFIER_EVENTS = ['pull_request', 'pull_request_target', 'workflow_dispatch'];
// Contexts the hive posts as a commit status instead of an Actions check run.
// Either provider satisfies the context, and with pr-verifier.yml retired the
// hive status is the only one a new head gets: a creator login must be
// configured, or `verify PR contents` stays missing.
const HIVE_STATUS_CHECKS = new Set(['verify PR contents']);
// Repository variable naming the App bot login whose statuses count as hive
// evidence. Installations use differently named Apps, so it is configuration.
// Unset or blank means the hive provider is not configured, never "any creator".
// Fork `pull_request` runs never receive repository variables, so this is only
// the first source; see HIVE_GATE_CONFIG_DEFAULT below.
const HIVE_CREATOR_ENV = 'HIVE_PR_GATE_CREATOR_LOGIN';
// Checked-in base-branch config read when the variable is blank or absent (the
// fork-run case). The workflow checks out the trusted base ref, never PR code,
// so this file is always ours. Format:
//   {"creator_login": "<App bot login>"}
// Unknown keys are ignored; `_comment` documents the file itself. The login is
// matched exactly (case-insensitive), never as a wildcard.
const HIVE_GATE_CONFIG_DEFAULT = '.github/hive-pr-gate.json';
// Path override for installations that keep the config elsewhere.
const HIVE_GATE_CONFIG_ENV = 'HIVE_PR_GATE_CONFIG';
// This script's repository root (`.github/scripts/`). Resolving the config
// against it keeps the lookup anchored to the trusted checkout: the path is
// never derived from the PR payload or the working directory.
const SCRIPT_REPO_ROOT = path.resolve(__dirname, '..', '..');
const POLICY_CHECKS = {
  gate: ['docker.yml', ['push', 'pull_request']],
  DCO: null,
  'changelog-fragment-guard': ['changelog-fragment-guard.yml', ['pull_request']],
  'verify PR contents': ['pr-verifier.yml', LEGACY_VERIFIER_EVENTS],
  'Sign-off survives the squash': ['dco-squash-attribution.yml', ['pull_request']],
};
const BUILD_CHECKS = {
  'build-and-test': ['v2-ci.yml', ['pull_request']],
  test: ['v2-tests.yml', ['pull_request']],
  coverage: ['v2-tests.yml', ['pull_request']],
  'golangci-lint': ['go-security-analysis.yml', ['pull_request']],
  'gosec (insecure patterns)': ['go-security-analysis.yml', ['pull_request']],
  // The gate's own regression tests, split out of the gosec job (#29013) so
  // no PR-head code runs in the job that judges the PR. Required here for
  // the same reason the gosec job is: a PR that breaks the gate script or
  // its baseline must not pass admission with a red-but-ignored check and
  // land a gate that then fails closed for every later PR.
  'gosec HIGH gate self-test': ['go-security-analysis.yml', ['pull_request']],
  'govulncheck (known vulnerabilities)': ['go-security-analysis.yml', ['pull_request']],
};
const SHA = /^[a-f0-9]{40}$/;
const BLOCKED_LABEL = /^(hold|needs-human|release-in-progress|do-not-merge(?:\/.*)?)$/i;
// The deliberate "do not land yet" labels. On a PR event a head held ONLY by
// these is reported as held, not failed: the check still validates every
// policy provider, and a held PR is never admitted, because every merge-group
// evaluation re-reads holds with the strict assertEligible below. Before this,
// a forgotten hold on an all-green PR read as a red CI check for hours and the
// hive could not tell it from a real failure.
const HOLD_LABEL = /^(hold|do-not-merge\/hold)$/i;
// Leads the success message of a held PR so the workflow can surface it as a
// notice and the job summary instead of a plain pass.
const HELD_VERDICT_PREFIX = 'HELD:';
const MAX_QUEUE_PAGES = 10;
const POLICY_CHECK_NAME = 'native-queue-policy';
const POLICY_CHECK_SOURCE = ['native-queue-policy.yml', PR_EVENTS];
// Decision B on #17030: a v5→v6 forward-merge opened by v6-topup.yml carries
// commits that already passed v5's DCO gate, and probot DCO cannot be repaired
// PR-side. Only that exact shape may substitute prow's `dco` status.
const FORWARD_MERGE = {
  head: 'sync/v5-to-v6', base: 'v6', source: 'v5',
  author: { login: 'github-actions[bot]', id: 41898282, type: 'Bot' },
};
// Decision on #28430: the v6→v7 forward-merge opened by v7-sync.yml carries
// commits that already passed v6's DCO gate — this very policy requires
// App-1861 DCO on v6 — and probot DCO cannot be repaired PR-side there
// either: the v6 squash merge authors each carried commit with the PR
// author's account email while the branch commits kept their pushers'
// `Signed-off-by` email forms, so probot's exact-email match stays red on
// every regenerated head (#28430, #28432) while the repo's own
// account-matching rule (src/docs/dco-multi-author-signoff.md) judges those
// same sign-offs green. Prow posts no `dco` status on the v7 line, so there
// is no independent status to substitute: that exact shape replaces probot
// DCO with the still-required 'Sign-off survives the squash' check instead.
const FORWARD_MERGE_V7 = {
  head: 'sync/v6-to-v7', base: 'v7', source: 'v6', carriedGate: true,
  author: { login: 'github-actions[bot]', id: 41898282, type: 'Bot' },
};
const FORWARD_MERGES = [FORWARD_MERGE, FORWARD_MERGE_V7];
const PROW = { login: 'kubestellar-prow[bot]', id: 208851060, context: 'dco' };
// Line-to-line forward-merge heads (v6-topup.yml's `sync/v5-to-v6`, a hand-carried
// `sync/v5-to-v6-<date>`, `sync/v4-to-v5`, `topup/...`). They must land by merge
// commit: a squash or rebase keeps the content but drops the source line's
// history, and every later top-up then re-conflicts on all of it (#18931).
const FORWARD_MERGE_HEAD = /^(?:sync\/v\d+-to-v\d+|topup\/)/;
// REST pull-request commit listing stops at 250; at or past it the carry is
// verified structurally on the head's parents instead of per commit.
const MAX_PR_COMMITS = 250;
const PROBOT_DCO_PATH = 'DCO path: probot DCO (App 1861)';

// How the hive's PR gate words the `verify PR contents` status it posts when
// it could not record `PR Type` or `PR Issue` on the head (unrecordedWrapper in
// src/pkg/prgate/gate.go; the test pins both spellings together). The gate
// replaces it with the real status on a later pass, so it is a recording
// failure to wait out, never this PR's verdict. Like the DCO enumeration text
// below it only classifies a non-passing status: it can never supply evidence.
const HIVE_UNRECORDED_PREFIX = 'The hive could not record ';
// The bounded evidence wait. It is a wall-clock budget, not an attempt count:
// every poll also spends seconds on API reads, and 90 polls of "15s" ran past
// the 25 minute job timeout, so the job was cancelled with no reason instead
// of failing with one (#26079). test-native-queue-workflows.py keeps the
// budget inside the workflow's timeout-minutes.
const EVIDENCE_WAIT_MINUTES = 20;
const EVIDENCE_POLL_SECONDS = 15;
const MS_PER_SECOND = 1000;
const SECONDS_PER_MINUTE = 60;
// Leads the failure of a wait that expired. native-queue-reevaluate.cjs reads
// it from the check's annotations to tell this failure, which a later
// evaluation can clear, from a verdict on the PR, which it cannot.
const EVIDENCE_TIMEOUT_PREFIX = 'Evidence wait expired';
// The wait backs off: evidence that is seconds away is still seen within one
// short poll, while a provider that takes many minutes is not re-read 80 times.
// Every poll is several REST reads on the workflow token's per-repository
// budget, which 82 PRs opened in 30 minutes exhausted on 2026-12-22. Each
// entry is [poll seconds, from this many minutes into the wait], in order.
const EVIDENCE_POLL_BACKOFF = [[EVIDENCE_POLL_SECONDS, 0], [30, 2], [60, 6]];

// A rate-limited read is the API budget failing, not the evidence: GitHub
// answers 403 or 429 for both the primary limit ("API rate limit exceeded for
// installation", x-ratelimit-remaining: 0) and a secondary one (retry-after).
// A 403 or 429 with neither the headers nor the wording stays a hard failure.
const RATE_LIMIT_STATUSES = new Set([403, 429]);
const RATE_LIMIT_MESSAGE = /API rate limit exceeded|secondary rate limit|abuse detection/i;
const RATE_LIMIT_PRIMARY = 'primary';
const RATE_LIMIT_SECONDARY = 'secondary';
// Wait this long when GitHub names no reset or retry time.
const RATE_LIMIT_DEFAULT_WAIT_SECONDS = 60;
// Past the advertised reset, so the first read after it is not the one that
// finds the window still closed on a skewed clock.
const RATE_LIMIT_RESET_PAD_SECONDS = 5;
// Leads the failure of a wait that could not outlast a rate limit. The
// rate-limit sweep (native-queue-policy-rate-limit-sweep.yml) and the hive
// read it to tell this failure from a verdict on the PR.
const RATE_LIMIT_PREFIX = 'Rate limited';

const closedNoop = (pr) => `PR #${pr.number} is closed; nothing to evaluate`;

class PendingEvidence extends Error {}

// The wait ran out while a provider was still missing or pending on the head.
// Not a verdict on the PR and not PendingEvidence: this run is over, and only
// a later evaluation of the same head can pass.
class EvidenceTimeout extends Error {
  constructor(waitedMinutes, pending) {
    super(`${EVIDENCE_TIMEOUT_PREFIX} after ${waitedMinutes} min: ${pending.message}. ` +
      'A provider did not report on this head in time. This is not a verdict on the PR and no source change is ' +
      'requested: the check is re-evaluated when the hive\'s verify PR contents status lands on this head ' +
      '(native-queue-policy-reevaluate.yml), and re-running this job re-reads the evidence.', { cause: pending });
    this.pending = pending.message;
  }
}

// One read was refused for a rate limit. It is PendingEvidence so that every
// caller that already waits on pending evidence waits on this too; retryAtMs
// is when GitHub said the budget is back.
class RateLimited extends PendingEvidence {
  constructor(limit, cause) {
    super(`GitHub API ${limit.kind} rate limit (${cause?.message ?? 'no message'}); ` +
      `budget returns at ${new Date(limit.retryAtMs).toISOString()}`, { cause });
    this.kind = limit.kind;
    this.retryAtMs = limit.retryAtMs;
  }
}

// The rate limit resets after the wait ends. Not a verdict on the PR and not
// PendingEvidence: this run is over. It can never pass the check, because no
// evidence was read; it names the failure so that it is re-run, not fixed.
class RateLimitExhausted extends Error {
  constructor(limited) {
    super(`${RATE_LIMIT_PREFIX}: the GitHub API ${limited.kind} rate limit for this workflow's token is spent and ` +
      `returns at ${new Date(limited.retryAtMs).toISOString()}, after this job's evidence wait ends. ` +
      'No evidence could be read, so this is not a verdict on the PR and no source change is requested: ' +
      'the check is re-run after the reset (native-queue-policy-rate-limit-sweep.yml), and re-running this job ' +
      're-reads the evidence.', { cause: limited });
    this.kind = limited.kind;
    this.retryAtMs = limited.retryAtMs;
  }
}

// A provider's inability to evaluate is not a negative sign-off verdict. It
// still blocks admission, and is deliberately not PendingEvidence: polling or
// retrying the admission job cannot repair the external provider.
const DCO_ENUMERATION_SUMMARY_PREFIX =
  'The DCO check could not be evaluated because the complete pull request commit list could not be retrieved.';
const DCO_ENUMERATION_SUMMARY_FALLBACK =
  'That fallback did not complete, so the DCO verdict is unknown.';
const DCO_PROVIDER_UNAVAILABLE_TEXT = 'DCO provider unavailable';
const DCO_PROVIDER_RUNBOOK = 'src/docs/operator-reference/dco-provider-unavailable.md';

class ProviderUnavailable extends Error {
  constructor(run, head) {
    super(`${DCO_PROVIDER_UNAVAILABLE_TEXT} on ${head}: verdict UNKNOWN (App ${DCO_APP_ID}, ` +
      `check run ${run.id}, conclusion ${run.conclusion}). Admission remains blocked. ` +
      'An operator must investigate the DCO provider enumeration path; see ' +
      `${DCO_PROVIDER_RUNBOOK}. No PR source change is requested.`);
  }
}

// A provider that completed red on this exact head is that PR's own verdict
// (a missing sign-off, a missing changelog fragment, a failed verifier), never
// a broken admission workflow. Name it as such: four PRs each red on their own
// provider read like one shared incident and got filed as one (#18280). It is
// a hard failure, deliberately not PendingEvidence: waiting cannot change a
// completed verdict, and only a new push to the PR re-runs the providers.
const PROVIDER_VERDICT_NOTE =
  'per-PR provider verdict, not a shared CI incident: fix it on this PR; the next push re-evaluates';

// The DCO rules for multi-author and agent PRs live in one place
// (src/scripts/check-squash-signoff-attribution.sh, documented in
// src/docs/dco-multi-author-signoff.md). This gate does not re-derive them: it
// requires the exact-head verdict of the two sign-off providers and, when one
// is red, points at the rule so a pusher fixes the sign-off rather than
// squashing a legitimate multi-author PR into a single author.
const SIGNOFF_PROVIDERS = new Set(['DCO', 'Sign-off survives the squash']);
const SIGNOFF_RULE_HINT =
  'sign-off rule for multi-author and agent PRs: every commit needs a human Signed-off-by who is the PR ' +
  'author, a commit author or a Co-authored-by human in this PR (an agent commit needs its owning human\'s ' +
  'sign-off; a bot sign-off never counts); see src/docs/dco-multi-author-signoff.md';

class ProviderVerdict extends Error {
  constructor(provider, conclusion, head) {
    super(`${provider}: ${conclusion} on ${head} (${PROVIDER_VERDICT_NOTE})` +
      (SIGNOFF_PROVIDERS.has(provider) ? `; ${SIGNOFF_RULE_HINT}` : ''));
    this.provider = provider;
    this.conclusion = conclusion;
  }
}

function dcoEnumerationUnavailable(run) {
  // This text only classifies a diagnostic, never supplies passing evidence.
  // Call only after validating provider, head and completed status.
  return run.name === 'DCO' && run.conclusion === 'failure' &&
    typeof run.output?.summary === 'string' &&
    run.output.summary.startsWith(DCO_ENUMERATION_SUMMARY_PREFIX) &&
    run.output.summary.includes(DCO_ENUMERATION_SUMMARY_FALLBACK);
}

function membersForGroup(entries, group) {
  if (!SHA.test(group.head_sha) || !SHA.test(group.base_sha) ||
      !group.base_ref?.startsWith('refs/heads/') ||
      !group.head_ref?.startsWith('refs/heads/gh-readonly-queue/')) {
    throw new Error('Malformed merge-group identity');
  }
  const ordered = [...entries].sort((a, b) => a.position - b.position);
  const last = ordered.findIndex(e => e.headCommit?.oid === group.head_sha);
  if (last < 0) throw new PendingEvidence('Group SHA is not present in the live queue');
  const members = ordered.slice(0, last + 1);
  const seen = new Set();
  for (const [index, entry] of members.entries()) {
    const pr = entry.pullRequest;
    if (entry.position !== index + 1 || !entry.id || !pr ||
        !Number.isSafeInteger(pr.number) || pr.number <= 0 ||
        !SHA.test(pr.headRefOid) || !SHA.test(entry.headCommit?.oid) ||
        !SHA.test(entry.baseCommit?.oid) || seen.has(pr.number) ||
        pr.baseRefName !== group.base_ref.slice('refs/heads/'.length)) {
      throw new Error('Incomplete or inconsistent queue membership');
    }
    seen.add(pr.number);
  }
  // The event's base and every intermediate merge must describe one chain;
  // guessing from the PR number in gh-readonly-queue/... misses earlier PRs.
  let base = group.base_sha;
  for (const entry of members) {
    if (entry.baseCommit.oid !== base) throw new Error('Queue base chain changed');
    base = entry.headCommit.oid;
  }
  return members;
}

// Name the condition that tripped: every one of these is a per-PR state the
// author or an operator must change, never a shared CI incident. An opaque
// "moved, draft, closed, or held" verdict across several held or draft PRs
// reads like a broken workflow and gets filed as one (#18128).
//
// allowHold (PR events only) lets labels matching HOLD_LABEL through; every
// other blocking label, and every merge-group read, stays fail closed.
function ineligibleReason(pr, head, base, { allowHold = false } = {}) {
  if (pr.state !== 'open') return `is ${pr.state}, not open`;
  if (pr.draft) return 'is a draft';
  if (pr.head?.sha !== head) return `head moved to ${pr.head?.sha} (event head ${head})`;
  if (pr.base?.ref !== base) return `base moved to ${pr.base?.ref} (event base ${base})`;
  const held = (pr.labels ?? []).filter(l => BLOCKED_LABEL.test(l.name) && !(allowHold && HOLD_LABEL.test(l.name)))
    .map(l => l.name);
  if (held.length) return `is held by label ${held.join(', ')}`;
  return null;
}

// The HOLD_LABEL names on a PR, in label order.
function holdLabels(pr) {
  return (pr?.labels ?? []).map(l => l.name).filter(name => typeof name === 'string' && HOLD_LABEL.test(name));
}

// The success message for a PR whose evidence is green but which is held.
// Not a failure and not an admission: the merge group re-checks holds.
function heldVerdict(pr, labels, detail) {
  return `${HELD_VERDICT_PREFIX} PR #${pr.number} is held by label ${labels.join(', ')}; ${detail}. ` +
    'Not admitted while held: release the hold to land it (every merge-group run re-checks holds).';
}

function isHeldVerdict(message) {
  return typeof message === 'string' && message.startsWith(HELD_VERDICT_PREFIX);
}

function assertEligible(pr, head, base, options) {
  const reason = ineligibleReason(pr, head, base, options);
  if (reason) {
    throw new Error(`#${pr.number} ${reason}; not eligible for admission ` +
      '(PR state, not a CI failure: re-evaluated on the next synchronize, ready_for_review or hold-label change)');
  }
}

function evidenceForHead(runs, head, checks) {
  return Object.entries(checks).map(([name, source]) => {
    const run = runs.filter(r => r.name === name).sort((a, b) => b.id - a.id)[0];
    if (!run) throw new PendingEvidence(`Missing ${name} on ${head}`);
    const app = source ? ACTIONS_APP_ID : DCO_APP_ID;
    if (run.app?.id !== app || run.head_sha !== head) {
      throw new Error(`Untrusted provider or wrong head for ${name}`);
    }
    if (run.status !== 'completed') throw new PendingEvidence(`${name} is pending`);
    if (dcoEnumerationUnavailable(run)) throw new ProviderUnavailable(run, head);
    // Existing PR path scoping legitimately skips technical jobs only. Policy
    // proofs, especially external DCO, must have actually succeeded.
    const scopedSkip = Object.hasOwn(BUILD_CHECKS, name) && run.conclusion === 'skipped';
    if (run.conclusion !== 'success' && !scopedSkip) throw new ProviderVerdict(name, run.conclusion, head);
    return { run, source };
  });
}

// The workflow run id an Actions check run's details_url points at, or null
// when it is not a github.com Actions run URL of this repository.
function actionsRunID(repo, run) {
  let url;
  try {
    url = new URL(run.details_url);
  } catch {
    return null;
  }
  const prefix = `/${repo.owner}/${repo.repo}/actions/runs/`;
  const id = url.pathname.startsWith(prefix) && url.pathname.slice(prefix.length).split('/')[0];
  return url.hostname === 'github.com' && /^[0-9]+$/.test(id) ? Number(id) : null;
}

// One workflow-run read per run id per evaluation. Jobs are read only when a
// run is bound (assertActionsProvenance), never for one that is passed over.
async function workflowRunFor(github, repo, runID, workflows) {
  if (!workflows.has(runID)) {
    const { data: workflow } = await github.rest.actions.getWorkflowRun({ ...repo, run_id: runID });
    workflows.set(runID, { workflow });
  }
  return workflows.get(runID);
}

// Every Actions workflow shares one App id, so a same-named check run proves
// nothing: bind it to the expected workflow file, event, head, suite and job.
// A check run that was bound once stays bound: its id, head, conclusion and
// the workflow run behind it never change (a re-run mints a new check run id).
// The key carries everything the binding compared, so a proof is only reused
// for the same question.
function provenanceKey(number, head, run, source) {
  return JSON.stringify([number, head, run.id, run.name, run.conclusion, run.check_suite?.id, run.details_url, source]);
}

// proven, when given, is the set of bindings already made in this job. The
// evidence wait passes one across its polls, so a provider that finished
// early costs its two reads once, not once per poll.
async function assertActionsProvenance(github, repo, number, head, run, source, workflows, proven) {
  const key = proven ? provenanceKey(number, head, run, source) : null;
  if (proven?.has(key)) return;
  const runID = actionsRunID(repo, run);
  if (runID === null) throw new Error(`Invalid Actions provenance for ${run.name}`);
  const cached = await workflowRunFor(github, repo, runID, workflows);
  const { workflow } = cached;
  const [file, events] = source;
  if (workflow.path !== `.github/workflows/${file}` || !events.includes(workflow.event) ||
      workflow.head_sha !== head || workflow.id !== runID) {
    throw new Error(`Unexpected workflow/event/head for ${run.name} on #${number}`);
  }
  if (!cached.jobs) {
    cached.jobs = await github.paginate(github.rest.actions.listJobsForWorkflowRun, {
      ...repo, run_id: runID, per_page: 100, filter: 'latest',
    });
  }
  const { jobs } = cached;
  // details_url is only a locator. The API-owned suite and job identities
  // must independently bind this exact check run to the expected workflow.
  const checkURL = `https://api.github.com/repos/${repo.owner}/${repo.repo}/check-runs/${run.id}`;
  if (!Number.isSafeInteger(run.check_suite?.id) ||
      run.check_suite.id !== workflow.check_suite_id ||
      !jobs.some(job => job.run_id === runID && job.name === run.name &&
        job.head_sha === head && job.check_run_url === checkURL &&
        job.status === 'completed' && job.conclusion === run.conclusion)) {
    throw new Error(`Check suite/job identity mismatch for ${run.name} on #${number}`);
  }
  proven?.add(key);
}

// All Actions workflows share one App id, so the newest run of a check name
// can come from another workflow: feedback.yml's `gate` job is skipped when a
// PR closes unmerged, and a same-head adoption (copy opened, original closed)
// leaves that skip newer than docker.yml's `gate`. Pass over, newest first,
// only runs that are completed as skipped AND whose suite-bound
// workflow run is another workflow file. The scan stops at the first run that
// is still running (no API call, so the pending poll costs what it did), did
// not conclude skipped (a foreign failure or success still blocks), is not an
// Actions run of this repository, or is not bound to its workflow run's
// suite; that run, and everything older, is left for
// evidenceForHead and assertActionsProvenance exactly as before. If every run
// of the name is passed over, the newest is bound here, so the result is its
// provenance failure, never its conclusion read as this PR's verdict.
async function sourceWorkflowRuns(github, repo, number, head, runs, checks, workflows, proven) {
  const foreign = new Set();
  for (const [name, source] of Object.entries(checks)) {
    if (!source) continue; // Probot DCO is not an Actions workflow.
    const candidates = runs.filter(r => r.name === name).sort((a, b) => b.id - a.id);
    const passed = [];
    for (const run of candidates) {
      if (run.status !== 'completed' || run.conclusion !== 'skipped' || run.app?.id !== ACTIONS_APP_ID) break;
      const runID = actionsRunID(repo, run);
      if (runID === null) break;
      const { workflow } = await workflowRunFor(github, repo, runID, workflows);
      if (workflow.id !== runID || !Number.isSafeInteger(run.check_suite?.id) ||
          run.check_suite.id !== workflow.check_suite_id ||
          workflow.path === `.github/workflows/${source[0]}`) {
        break;
      }
      passed.push(run);
    }
    if (passed.length && passed.length === candidates.length) {
      await assertActionsProvenance(github, repo, number, head, passed[0], source, workflows, proven);
    }
    for (const run of passed) foreign.add(run);
  }
  return foreign.size ? runs.filter(r => !foreign.has(r)) : runs;
}

async function reachableFrom(github, repo, branch, commit) {
  const { data } = await github.rest.repos.compareCommitsWithBasehead({
    ...repo, basehead: `${branch}...${commit}`,
  });
  return ['behind', 'identical'].includes(data.status);
}

// Returns null when the PR is not a forward-merge shape at all, otherwise
// whether that shape's DCO substitution applies and why. Any doubt keeps
// probot DCO required.
async function forwardMergeDCOPath(github, repo, pr, head) {
  const shape = FORWARD_MERGES.find(s => {
    const author = s.author;
    return pr?.head?.ref === s.head && pr.base?.ref === s.base &&
      pr.head.repo?.full_name === `${repo.owner}/${repo.repo}` &&
      pr.user?.login === author.login && pr.user.id === author.id && pr.user.type === author.type;
  });
  if (!shape) return null;
  const commits = await github.paginate(github.rest.pulls.listCommits, {
    ...repo, pull_number: pr.number, per_page: 100,
  });
  const fallback = why => ({ prow: false, path: `${PROBOT_DCO_PATH}; ${shape.head} fallback: ${why}` });
  if (commits.length === 0) {
    return fallback('commit list unverifiable (0 commits)');
  }
  if (commits.length >= MAX_PR_COMMITS) {
    // The REST listing stops at 250 commits, so a longer carry cannot be
    // checked one commit at a time. The property the loop below verifies per
    // commit is implied by the head's own shape: a two-parent merge has no
    // commits of its own besides itself, so every other commit reachable
    // from the head is reachable from one of its parents, and the ones from
    // the base-side parent are not in this PR's commit list at all. A head
    // whose first parent is base history and whose second is source history
    // therefore carries, besides itself, only source-reachable commits —
    // exactly what the loop demands. Verify that structure on the head
    // directly and keep the substitution; any doubt still falls back to
    // probot DCO. Without this, a sync pull request that stays open past 250
    // carried commits is permanently red on a list no branch-side push can
    // shorten (#28430).
    const { data: headCommit } = await github.rest.repos.getCommit({ ...repo, ref: head });
    const parents = headCommit.parents || [];
    const [ours, theirs] = parents.map(p => p.sha);
    if (parents.length !== 2 || !SHA.test(ours) || !SHA.test(theirs) ||
        !await reachableFrom(github, repo, shape.base, ours) ||
        !await reachableFrom(github, repo, shape.source, theirs)) {
      return fallback(`head ${head} is not a merge of ${shape.source} into ${shape.base}`);
    }
    return shape.carriedGate
      ? {
          carried: true,
          path: `DCO path: ${shape.source}-reachable ${shape.head} forward-merge gated by Sign-off survives the squash (#28430)`,
        }
      : {
          prow: true,
          path: `DCO path: prow ${PROW.context} for ${shape.source}-reachable ${shape.head} forward-merge (#17030)`,
        };
  }
  for (const commit of commits) {
    if (!SHA.test(commit.sha)) return fallback('malformed commit list');
    // The tip is the sync workflow's own `--no-ff` merge of the source line
    // onto the base line, so it is never on the source line itself: its
    // parents must be base and source history exactly.
    if (commit.sha === head) {
      const [ours, theirs] = (commit.parents || []).map(p => p.sha);
      if (commit.parents?.length !== 2 || !SHA.test(ours) || !SHA.test(theirs) ||
          !await reachableFrom(github, repo, shape.base, ours) ||
          !await reachableFrom(github, repo, shape.source, theirs)) {
        return fallback(`head ${head} is not a merge of ${shape.source} into ${shape.base}`);
      }
    } else if (!await reachableFrom(github, repo, shape.source, commit.sha)) {
      return fallback(`${commit.sha} is not reachable from ${shape.source}`);
    }
  }
  if (!commits.some(c => c.sha === head)) return fallback(`head ${head} is not in the commit list`);
  return shape.carriedGate
    ? {
        carried: true,
        path: `DCO path: ${shape.source}-reachable ${shape.head} forward-merge gated by Sign-off survives the squash (#28430)`,
      }
    : {
        prow: true,
        path: `DCO path: prow ${PROW.context} for ${shape.source}-reachable ${shape.head} forward-merge (#17030)`,
      };
}

async function assertProwDCO(github, repo, head) {
  const statuses = await github.paginate(github.rest.repos.listCommitStatusesForRef, {
    ...repo, ref: head, per_page: 100,
  });
  // Any workflow token can post a `dco` status; only prow's own is evidence.
  const status = statuses
    .filter(s => s.context === PROW.context && s.creator?.login === PROW.login && s.creator.id === PROW.id)
    .sort((a, b) => b.id - a.id)[0];
  if (!status) throw new PendingEvidence(`Missing prow ${PROW.context} on ${head}`);
  if (status.state === 'pending') throw new PendingEvidence(`prow ${PROW.context} is pending`);
  if (status.state !== 'success') throw new ProviderVerdict(`prow ${PROW.context}`, status.state, head);
}

// Absolute path of the checked-in config: the HIVE_PR_GATE_CONFIG override
// when set, otherwise the default under this script's trusted checkout. An
// absolute override wins as-is; a relative one is anchored to the checkout
// root, never to the working directory or any PR-supplied value.
function hiveGateConfigPath(env = process.env) {
  const value = env?.[HIVE_GATE_CONFIG_ENV];
  const configured = typeof value === 'string' && value.trim() ? value.trim() : HIVE_GATE_CONFIG_DEFAULT;
  return path.resolve(SCRIPT_REPO_ROOT, configured);
}

// `creator_login` from the checked-in config, or '' when the file is absent or
// names no login. A malformed file is a plain error, not a silent "unset": a
// broken gate must fail loudly rather than quietly disable the hive provider.
function hiveCreatorLoginFromConfig(configPath = hiveGateConfigPath()) {
  let text;
  try {
    text = fs.readFileSync(configPath, 'utf8');
  } catch (error) {
    if (error.code === 'ENOENT') return '';
    throw new Error(`Hive status provider config ${configPath} could not be read: ${error.message}`);
  }
  let data;
  try {
    data = JSON.parse(text);
  } catch (error) {
    throw new Error(`Hive status provider config ${configPath} is not valid JSON: ${error.message}`);
  }
  const login = data?.creator_login;
  if (login === undefined || login === null) return '';
  if (typeof login !== 'string') {
    throw new Error(`Hive status provider config ${configPath}: creator_login must be a string`);
  }
  const trimmed = login.trim();
  // The comparison is exact; a wildcard would only ever match nothing while
  // looking like "accept any creator". Reject it outright.
  if (trimmed.includes('*')) {
    throw new Error(`Hive status provider config ${configPath}: creator_login must be an exact App bot login, not a wildcard`);
  }
  return trimmed;
}

// The configured hive App bot login, or '' when the hive provider is not
// configured. Whitespace-only counts as unset. Resolution order: the
// repository variable, then the checked-in base-branch config (which is what
// fork `pull_request` runs can see, since they get no repository variables).
function hiveCreatorLogin(env = process.env) {
  const value = env?.[HIVE_CREATOR_ENV];
  const fromEnv = typeof value === 'string' ? value.trim() : '';
  if (fromEnv) return fromEnv;
  return hiveCreatorLoginFromConfig(hiveGateConfigPath(env));
}

// Hive-posted commit status as evidence for a context. Anyone with a workflow
// token can post a status of any name, so only the configured App bot's own
// status counts; every other creator is ignored. Not configured is a plain
// error (never PendingEvidence: waiting cannot configure it), and callers
// only reach this when a login is set.
async function assertHiveStatus(github, repo, head, name, creatorLogin = hiveCreatorLogin()) {
  if (!creatorLogin) {
    throw new Error(`Hive status provider is not configured (${HIVE_CREATOR_ENV} is unset and ` +
      `${HIVE_GATE_CONFIG_DEFAULT} has no creator_login)`);
  }
  const statuses = await github.paginate(github.rest.repos.listCommitStatusesForRef, {
    ...repo, ref: head, per_page: 100,
  });
  const wanted = creatorLogin.toLowerCase();
  const status = statuses
    .filter(s => s.context === name && typeof s.creator?.login === 'string' &&
      s.creator.login.toLowerCase() === wanted)
    .sort((a, b) => b.id - a.id)[0];
  if (!status) throw new PendingEvidence(`Missing hive ${name} status on ${head}`);
  if (status.state === 'pending') throw new PendingEvidence(`hive ${name} status is pending`);
  if (hiveRecordingFailure(status)) {
    const pending = new PendingEvidence(`hive ${name} status on ${head} is a recording failure, not a verdict ` +
      `("${status.description}"); waiting for the hive to post it again`);
    pending.hiveRecordingFailure = true;
    throw pending;
  }
  if (status.state !== 'success') throw new ProviderVerdict(`hive ${name} status`, status.state, head);
}

// The gate's own "could not record" wrapper (HIVE_UNRECORDED_PREFIX). Call
// only with a status already bound to the configured creator and context. Any
// other failure, and every `error`, stays a verdict.
function hiveRecordingFailure(status) {
  return status?.state === 'failure' && typeof status.description === 'string' &&
    status.description.startsWith(HIVE_UNRECORDED_PREFIX);
}

// Accept either provider for one context. The legacy Actions evidence is
// validated exactly as before; the hive status is only consulted when it
// fails. A completed (non-pending) failure from either provider outranks a
// pending one, so a real verdict is never hidden behind a wait.
async function assertEitherProvider(github, repo, number, head, name, source, runs, workflows, creatorLogin, proven) {
  let legacy;
  try {
    const chosen = await sourceWorkflowRuns(github, repo, number, head, runs, { [name]: source }, workflows, proven);
    for (const { run, source: src } of evidenceForHead(chosen, head, { [name]: source })) {
      await assertActionsProvenance(github, repo, number, head, run, src, workflows, proven);
    }
    return 'actions';
  } catch (error) {
    legacy = error;
  }
  try {
    await assertHiveStatus(github, repo, head, name, creatorLogin);
    return 'hive';
  } catch (hive) {
    if (!(legacy instanceof PendingEvidence)) throw legacy;
    // Both pending: the legacy "Missing" message stands, except when the hive
    // posted its recording-failure wrapper, which says more about the wait.
    throw !(hive instanceof PendingEvidence) || hive.hiveRecordingFailure ? hive : legacy;
  }
}

async function assertEvidence(github, repo, number, head, checks, pr, proven) {
  const dco = Object.hasOwn(checks, 'DCO') ? await forwardMergeDCOPath(github, repo, pr, head) : null;
  const required = { ...checks };
  // Both forward-merge shapes replace the external DCO requirement: the v5→v6
  // top-up with prow's own `dco` status (asserted below), the v6→v7 sync with
  // the 'Sign-off survives the squash' check that stays in `required` — it is
  // this repo's own account-matching sign-off gate, and prow posts no `dco`
  // status on the v7 line.
  if (dco?.prow || dco?.carried) delete required.DCO;
  // With the hive provider unconfigured (no variable and no checked-in login)
  // this set is empty and the legacy path below is exactly what it was before.
  const creatorLogin = hiveCreatorLogin();
  const either = creatorLogin ? Object.keys(required).filter(n => HIVE_STATUS_CHECKS.has(n)) : [];
  const eitherSources = Object.fromEntries(either.map(n => [n, required[n]]));
  for (const n of either) delete required[n];
  const viaHive = [];
  const runs = await github.paginate(github.rest.checks.listForRef, {
    ...repo, ref: head, per_page: 100, filter: 'latest',
  });
  const workflows = new Map();
  try {
    const chosen = await sourceWorkflowRuns(github, repo, number, head, runs, required, workflows, proven);
    for (const { run, source } of evidenceForHead(chosen, head, required)) {
      if (!source) continue; // Probot DCO is deliberately not impersonated.
      await assertActionsProvenance(github, repo, number, head, run, source, workflows, proven);
    }
    if (dco?.prow) await assertProwDCO(github, repo, head);
    for (const [n, source] of Object.entries(eitherSources)) {
      if (await assertEitherProvider(github, repo, number, head, n, source, runs, workflows, creatorLogin, proven) === 'hive') {
        viaHive.push(n);
      }
    }
  } catch (error) {
    if (dco && !(error instanceof ProviderUnavailable)) error.message += ` [${dco.path}]`;
    throw error;
  }
  const path = dco?.path || PROBOT_DCO_PATH;
  return viaHive.length ? `${path}; hive status accepted for ${viaHive.join(', ')}` : path;
}

async function assertReviews(github, repo, number, head) {
  const reviews = await github.paginate(github.rest.pulls.listReviews, {
    ...repo, pull_number: number, per_page: 100,
  });
  const latest = new Map();
  for (const review of reviews.sort((a, b) => a.id - b.id)) {
    if (['APPROVED', 'CHANGES_REQUESTED', 'DISMISSED'].includes(review.state)) {
      latest.set(review.user?.login, review);
    }
  }
  for (const review of latest.values()) {
    if (review.state === 'CHANGES_REQUESTED' || review.state === 'DISMISSED' ||
        (review.state === 'APPROVED' && review.commit_id !== head)) {
      throw new Error(`#${number}: changes requested or stale approval`);
    }
  }
}

async function readQueue(github, repo, group) {
  const entries = [];
  let cursor = null;
  for (let page = 0; page < MAX_QUEUE_PAGES; page++) {
    const data = await github.graphql(`query($owner:String!,$repo:String!,$base:String!,$cursor:String) {
      repository(owner:$owner,name:$repo) { mergeQueue(branch:$base) {
        entries(first:100,after:$cursor) {
          nodes { id position baseCommit { oid } headCommit { oid }
            pullRequest { number headRefOid baseRefName } }
          pageInfo { hasNextPage endCursor }
        }
      } }
    }`, { ...repo, base: group.base_ref.slice('refs/heads/'.length), cursor });
    const queue = data.repository?.mergeQueue?.entries;
    if (!queue) throw new Error('Live queue unavailable');
    entries.push(...queue.nodes);
    if (entries.some(e => e.headCommit?.oid === group.head_sha) || !queue.pageInfo.hasNextPage) {
      return membersForGroup(entries, group);
    }
    cursor = queue.pageInfo.endCursor;
    if (!cursor) throw new Error('Incomplete queue pagination');
  }
  throw new Error('Queue exceeds bounded membership lookup');
}

function snapshot(members) {
  return JSON.stringify(members);
}

// A 5xx from GitHub is the API failing, not the evidence failing: three v5
// PRs saw `GET .../check-runs - 500` in the same second (#16258) and the
// bounded wait above threw on the first attempt. Retry it like pending
// evidence; the loop still fails closed when it never clears. 4xx stays a
// hard failure (missing refs and permissions do not fix themselves).
function isTransientAPIError(error) {
  const status = Number(error?.status);
  return Number.isInteger(status) && status >= 500 && status <= 599;
}

// The rate limit a refused request names, or null when error is not one.
// Octokit puts the response headers on error.response.headers, lower-cased.
// retryAtMs is when the budget returns: the later of retry-after and, for a
// spent primary limit, x-ratelimit-reset; a default wait when GitHub named
// neither.
function rateLimitOf(error, nowMs = Date.now()) {
  if (!RATE_LIMIT_STATUSES.has(Number(error?.status))) return null;
  const headers = error.response?.headers ?? {};
  const seconds = name => {
    const value = Number(headers[name]);
    return headers[name] !== undefined && headers[name] !== '' && Number.isFinite(value) && value >= 0 ? value : null;
  };
  const retryAfter = seconds('retry-after');
  const spent = seconds('x-ratelimit-remaining') === 0;
  const worded = typeof error.message === 'string' && RATE_LIMIT_MESSAGE.test(error.message);
  if (retryAfter === null && !spent && !worded) return null;
  const primary = spent || /API rate limit exceeded/i.test(error.message ?? '');
  const reset = seconds('x-ratelimit-reset');
  const named = [];
  if (retryAfter !== null) named.push(nowMs + retryAfter * MS_PER_SECOND);
  // A reset in the past (clock skew, or the window turned over as the request
  // failed) names nothing to wait for: the default wait applies instead.
  if (primary && reset !== null && reset * MS_PER_SECOND > nowMs) named.push(reset * MS_PER_SECOND);
  return {
    kind: primary ? RATE_LIMIT_PRIMARY : RATE_LIMIT_SECONDARY,
    retryAtMs: named.length ? Math.max(...named) : nowMs + RATE_LIMIT_DEFAULT_WAIT_SECONDS * MS_PER_SECOND,
  };
}

function isRateLimitError(error) {
  return error instanceof RateLimited || error instanceof RateLimitExhausted || rateLimitOf(error) !== null;
}

async function evaluate(args) {
  try {
    return await evaluateOnce(args);
  } catch (error) {
    const limit = rateLimitOf(error, (args.now ?? Date.now)());
    if (limit) throw new RateLimited(limit, error);
    if (!isTransientAPIError(error)) throw error;
    throw new PendingEvidence(`GitHub API ${error.status} (${error.message}); retrying`, { cause: error });
  }
}

const defaultSleep = ms => new Promise(resolve => setTimeout(resolve, ms));

// The poll interval elapsedMs into a wait whose first interval is pollMs: the
// last EVIDENCE_POLL_BACKOFF step already reached, never below pollMs.
function pollDelayMs(elapsedMs, pollMs = EVIDENCE_POLL_SECONDS * MS_PER_SECOND) {
  let delay = pollMs;
  for (const [seconds, fromMinute] of EVIDENCE_POLL_BACKOFF) {
    if (elapsedMs >= fromMinute * SECONDS_PER_MINUTE * MS_PER_SECOND) delay = Math.max(pollMs, seconds * MS_PER_SECOND);
  }
  return delay;
}

// The bounded wait around evaluate: poll while the evidence is pending, return
// the verdict, rethrow anything that is not pending at once, and end as
// EvidenceTimeout when the next poll would start past the budget. A
// rate-limited read waits for the reset GitHub named when that is inside the
// budget and ends as RateLimitExhausted when it is not. The clock and the
// sleep are injectable for the tests only.
async function waitForEvidence({
  github, context, onPending = () => {}, now = Date.now, sleep = defaultSleep,
  waitMinutes = EVIDENCE_WAIT_MINUTES, pollSeconds = EVIDENCE_POLL_SECONDS,
}) {
  const pollMs = pollSeconds * MS_PER_SECOND;
  const started = now();
  const deadline = started + waitMinutes * SECONDS_PER_MINUTE * MS_PER_SECOND;
  const proven = new Set();
  for (;;) {
    try {
      return await evaluate({ github, context, proven, now });
    } catch (error) {
      if (!(error instanceof PendingEvidence)) throw error;
      let delayMs = pollDelayMs(now() - started, pollMs);
      if (error instanceof RateLimited) {
        delayMs = Math.max(delayMs, error.retryAtMs - now() + RATE_LIMIT_RESET_PAD_SECONDS * MS_PER_SECOND);
        if (now() + delayMs > deadline) throw new RateLimitExhausted(error);
      } else if (now() + delayMs > deadline) {
        throw new EvidenceTimeout(waitMinutes, error);
      }
      onPending(error.message);
      await sleep(delayMs);
    }
  }
}

// A labeled/unlabeled event only matters when the label is one assertEligible
// reads (BLOCKED_LABEL); every other flip cannot change the verdict.
function isCosmeticLabelFlip({ eventName, payload }) {
  return PR_EVENTS.includes(eventName) &&
    ['labeled', 'unlabeled'].includes(payload.action) &&
    typeof payload.label?.name === 'string' &&
    !BLOCKED_LABEL.test(payload.label.name);
}

// A cosmetic flip skips the evidence wait but must not mint a fresh passing
// required check: replay the latest completed `success` run of this check on
// the head (rejecting one not from this workflow) and still read live PR
// eligibility and the POLICY_CHECKS evidence. Returns null when there is
// nothing to replay — no completed run, or the latest one did not succeed (a
// failed, cancelled or timed-out wait), or a policy provider is missing,
// still running or reporting UNKNOWN — so the caller falls through to the
// full evidence wait instead of pinning that earlier verdict onto every later
// stage-label flip.
async function replayLastVerdict({ github, context, currentCheckRunId }) {
  const repo = context.repo;
  const event = context.payload.pull_request;
  const { data: pr } = await github.rest.pulls.get({ ...repo, pull_number: event.number });
  if (pr.state === 'closed') return closedNoop(pr);
  assertEligible(pr, event.head.sha, event.base.ref, { allowHold: true });
  const runs = await github.paginate(github.rest.checks.listForRef, {
    ...repo, ref: pr.head.sha, check_name: POLICY_CHECK_NAME, per_page: 100, filter: 'all',
  });
  const prior = runs
    .filter(r => r.name === POLICY_CHECK_NAME && r.status === 'completed' &&
      r.head_sha === pr.head.sha && r.app?.id === ACTIONS_APP_ID && r.id !== currentCheckRunId)
    .sort((a, b) => b.id - a.id)[0];
  if (!prior) return null;
  // A re-run of a label-flip run finds the earlier attempt of its own workflow
  // run here. The jobs API lists only the latest attempt, so that check run can
  // never be bound to a job; run the full evidence wait instead.
  if (actionsRunID(repo, prior) === context.runId) return null;
  // A same-named job from any other workflow shares the Actions App id; only
  // a run of this workflow file on this event may be replayed.
  await assertActionsProvenance(github, repo, pr.number, pr.head.sha, prior, POLICY_CHECK_SOURCE, new Map());
  if (prior.conclusion !== 'success') return null;
  // The prior success is only valid while the providers it validated are
  // still green: one re-run red on this head must not be papered over. A
  // provider that is missing or still running is not a verdict either way;
  // fall through so the caller runs the full polling wait instead of failing.
  // A DCO enumeration UNKNOWN also falls through: the full wait re-raises it
  // once and renders the runbook job summary, so operators see the same
  // surface whichever event fired.
  let path;
  try {
    path = await assertEvidence(github, repo, pr.number, pr.head.sha, POLICY_CHECKS, pr);
  } catch (error) {
    if (error instanceof PendingEvidence || error instanceof ProviderUnavailable) return null;
    throw error;
  }
  const replayed = `replayed ${POLICY_CHECK_NAME} run ${prior.id} (success) on ${pr.head.sha}; ${path}`;
  const holds = holdLabels(pr);
  return holds.length ? heldVerdict(pr, holds, replayed) : `PR #${pr.number}: ${replayed}`;
}

async function evaluateOnce({ github, context, proven }) {
  const repo = context.repo;
  if (PR_EVENTS.includes(context.eventName)) {
    const event = context.payload.pull_request;
    const { data: pr } = await github.rest.pulls.get({ ...repo, pull_number: event.number });
    // Post-merge label/comment edits re-fire this event; a closed PR has nothing to gate.
    if (pr.state === 'closed') return closedNoop(pr);
    // A hold is PR state, not CI: the evidence is still validated in full so
    // a held PR's check is green only when its providers are, and any other
    // blocking label still fails.
    assertEligible(pr, event.head.sha, event.base.ref, { allowHold: true });
    const path = await assertEvidence(github, repo, pr.number, pr.head.sha, POLICY_CHECKS, pr, proven);
    const { data: current } = await github.rest.pulls.get({ ...repo, pull_number: event.number });
    if (current.state === 'closed') return closedNoop(current);
    assertEligible(current, event.head.sha, event.base.ref, { allowHold: true });
    const evidence = `five existing policy providers succeeded on ${pr.head.sha}; ${path}`;
    const holds = holdLabels(current);
    return holds.length ? heldVerdict(current, holds, evidence) : `PR #${pr.number}: ${evidence}`;
  }
  if (context.eventName !== 'merge_group' || context.payload.action !== 'checks_requested') {
    throw new Error('Unsupported policy event');
  }
  const group = context.payload.merge_group;
  const members = await readQueue(github, repo, group);
  const paths = [];
  for (const entry of members) {
    const { number, headRefOid: head } = entry.pullRequest;
    const { data: pr } = await github.rest.pulls.get({ ...repo, pull_number: number });
    assertEligible(pr, head, group.base_ref.slice('refs/heads/'.length));
    const { data: comparison } = await github.rest.repos.compareCommitsWithBasehead({
      ...repo, basehead: `${head}...${group.head_sha}`,
    });
    if (!['ahead', 'identical'].includes(comparison.status) || comparison.merge_base_commit?.sha !== head) {
      // A queue configured to squash or rebase never contains the PR's own head
      // commit, so the containment test above is also the merge-method guard
      // for top-ups; name it, because "not contained" reads like a CI fault.
      throw new Error(FORWARD_MERGE_HEAD.test(pr.head?.ref ?? '')
        ? `#${number}: forward-merge PR ${pr.head.ref} must land with a merge commit, never a squash or rebase ` +
          `(the tested group does not contain its head ${head}, so v5's ancestry would be lost; #18931). ` +
          'Remove it from the queue and merge it with the merge-commit method'
        : `#${number}: current PR head is not contained in the tested group`);
    }
    await assertReviews(github, repo, number, head);
    paths.push(`#${number} ${await assertEvidence(github, repo, number, head, { ...POLICY_CHECKS, ...BUILD_CHECKS }, pr, proven)}`);
  }
  // Re-read both membership and mutable gates after all evidence reads. This
  // bounds TOCTOU, but GitHub/Hive reconciliation is not an atomic transaction.
  if (snapshot(await readQueue(github, repo, group)) !== snapshot(members)) {
    throw new Error('Queue membership/head changed during validation');
  }
  for (const entry of members) {
    const { number, headRefOid: head } = entry.pullRequest;
    const { data: pr } = await github.rest.pulls.get({ ...repo, pull_number: number });
    assertEligible(pr, head, group.base_ref.slice('refs/heads/'.length));
    await assertReviews(github, repo, number, head);
  }
  const { data: ref } = await github.rest.git.getRef({
    ...repo, ref: group.head_ref.slice('refs/'.length),
  });
  if (ref.object?.sha !== group.head_sha) throw new Error('Synthetic group ref moved');
  return `Group ${group.head_sha}: validated all ${members.length} member heads (${paths.join('; ')})`;
}

module.exports = {
  ACTIONS_APP_ID, DCO_APP_ID, POLICY_CHECKS, BUILD_CHECKS,
  PendingEvidence, membersForGroup, assertEligible, evidenceForHead, closedNoop, evaluate,
  isTransientAPIError, isCosmeticLabelFlip, replayLastVerdict, BLOCKED_LABEL,
  HOLD_LABEL, HELD_VERDICT_PREFIX, holdLabels, isHeldVerdict,
  PR_EVENTS, LEGACY_VERIFIER_EVENTS, HIVE_STATUS_CHECKS, HIVE_CREATOR_ENV, POLICY_CHECK_SOURCE,
  HIVE_GATE_CONFIG_ENV, HIVE_GATE_CONFIG_DEFAULT, hiveGateConfigPath, hiveCreatorLoginFromConfig,
  hiveCreatorLogin, assertHiveStatus, assertEvidence,
  ProviderUnavailable, ProviderVerdict, PROVIDER_VERDICT_NOTE, SIGNOFF_RULE_HINT, FORWARD_MERGE, FORWARD_MERGE_V7, FORWARD_MERGES, FORWARD_MERGE_HEAD, PROW,
  DCO_ENUMERATION_SUMMARY_PREFIX, DCO_ENUMERATION_SUMMARY_FALLBACK,
  DCO_PROVIDER_UNAVAILABLE_TEXT, DCO_PROVIDER_RUNBOOK,
  HIVE_UNRECORDED_PREFIX, hiveRecordingFailure, EvidenceTimeout, EVIDENCE_TIMEOUT_PREFIX,
  EVIDENCE_WAIT_MINUTES, EVIDENCE_POLL_SECONDS, waitForEvidence, POLICY_CHECK_NAME,
  EVIDENCE_POLL_BACKOFF, pollDelayMs, RateLimited, RateLimitExhausted, RATE_LIMIT_PREFIX, RATE_LIMIT_PRIMARY,
  RATE_LIMIT_SECONDARY, RATE_LIMIT_DEFAULT_WAIT_SECONDS, RATE_LIMIT_RESET_PAD_SECONDS, rateLimitOf, isRateLimitError,
  assertActionsProvenance,
};
