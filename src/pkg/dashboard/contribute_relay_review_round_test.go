package dashboard

import "testing"

// After every fifth finished task an interactive relay gives itself a review of
// the pull requests it opened. That is new work, so a relay that may ask the
// hive for none must not start it either. These tests run the relay's own
// finishCurrentTask under node, with stand-ins for everything around it.

const reviewRoundStubs = `
const calls = [];
let currentTask = null, currentTaskStartedAt = null, taskForgeBaseline = null, taskAssignedAt = 0;
let progressInterval = null, taskTimeoutHandle = null;
let tasksCompletedCount = 0, prsShippedSinceReview = 0, reposShippedSinceReview = [];
const relayOpenedPRs = new Set(), FIX_PR_KIND = 'fix-pr';
const takeReviewRecord = (task) => task.openedPRs || [], pruneReviewPRs = () => {};
let relayDrained = false, shuttingDown = false, quotaHold = false, loginHold = false, quota = { admit: true };
let relayIntakeAll = false, relayIntakeHives = new Set();
let logged = '';
const BACKEND = 'claude', CONTRIBUTOR_LOGIN = 'ct-bot', STANDBY_MODE = false, HIVE_VERDICT_BLOCKED = 'blocked';
const PR_REVIEW_EVERY_N = 5, LOCAL_TASK_ID_PREFIX = 'pr-review-';
const authorizedRepos = new Set(['acme/app']);
const hubs = [{ sourceURL: 'https://one.example' }, { sourceURL: 'https://two.example' }];
const canonicalHiveID = (url) => url;
const console = { log: (line) => { logged = line; }, error: () => {}, warn: () => {} };
const nothing = () => {};
const fields = () => ({});
const send = nothing, stopAgentForTaskExit = nothing, discardPendingTask = nothing, writeRelayStatus = nothing;
const releaseQuotaPoolReservation = nothing, noteTaskFinishedForQuotaFallback = nothing, startProgressReporting = nothing;
const nextSeq = () => 1, isAlreadyDoneNoWork = () => false;
const verdictWireFields = fields, idleReasonWireFields = fields, effectiveSelectionFields = fields;
const modelSourceFields = fields, modelsUsedFields = fields, usageFields = fields;
const quotaHoldActive = () => quotaHold, loginHoldActive = () => loginHold;
const readContributorQuotaReading = () => ({}), evaluateContributorQuota = () => quota;
const buildReviewPrompt = (repos) => 'review ' + repos.join(',');
const tmuxSendKeys = (text) => calls.push(text);
const sendReadyForNextTask = () => calls.push('ready');
// finish ends one task that opened a pull request, or none, as task number
// count, and returns what the relay did next.
const finish = (count, prURL) => {
  calls.length = 0;
  tasksCompletedCount = count - 1;
  currentTask = { task_id: 't-' + count, repo: 'acme/app', number: count, openedPRs: prURL ? [prURL] : [] };
  finishCurrentTask({ prURL, tmuxLines: [] });
  return calls.join(' + ');
};
const wrong = [];
const want = (name, got, expected) => {
  if (got !== expected) wrong.push(name + ': the relay did "' + got + '", want "' + expected + '"');
  return got === expected;
};
`

const reviewRoundEnd = `
process.stdout.write(wrong.join('\n'));
process.exit(wrong.length ? 1 : 0);
`

var reviewRoundFunctions = []string{"finishCurrentTask", "hubIntakeStopped", "isLocalOnlyTask", "isLocalOnlyTaskId"}

func TestRelayReviewRoundWaitsWhileNoNewWorkIsTaken(t *testing.T) {
	quotaScopeRunRelayJS(t, reviewRoundFunctions, reviewRoundStubs, `
const holds = {
  'drained': (on) => { relayDrained = on; },
  'intake stopped for every hive': (on) => { relayIntakeAll = on; },
  'intake stopped for one of two hives': (on) => { relayIntakeHives = new Set(on ? ['https://two.example'] : []); },
  'at the quota reserve': (on) => { quota = { admit: !on }; },
  'provider quota used up': (on) => { quotaHold = on; },
  'login expired': (on) => { loginHold = on; },
  'shutting down': (on) => { shuttingDown = on; },
};
for (const [name, hold] of Object.entries(holds)) {
  prsShippedSinceReview = 0; reposShippedSinceReview = [];
  hold(true);
  if (!want(name, finish(5, 'https://github.com/acme/app/pull/1'), 'ready')) { hold(false); continue; }
  if (!logged.includes('takes no new work now')) wrong.push(name + ': the log does not say why there is no review');
  hold(false);
  want(name + ', next round after it', finish(10, null), 'review acme/app');
}
`+reviewRoundEnd, "the relay reviews its pull requests although it takes no new work")
}

func TestRelayReviewRoundStillRuns(t *testing.T) {
	quotaScopeRunRelayJS(t, reviewRoundFunctions, reviewRoundStubs, `
const pr = 'https://github.com/acme/app/pull/1';
want('fourth task', finish(4, pr), 'ready');
want('fifth task', finish(5, null), 'review acme/app');
want('tenth task, no pull request since', finish(10, null), 'ready');
relayIntakeHives = new Set(['https://not-served.example']);
want('intake stopped for a hive this relay does not serve', finish(15, pr), 'review acme/app');
`+reviewRoundEnd, "the relay does not review its pull requests as before")
}
