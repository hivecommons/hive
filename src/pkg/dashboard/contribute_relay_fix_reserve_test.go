package dashboard

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// A fix-pr that arrives while a relay works on a task starts a second agent
// beside the task, or interrupts it. That is new work, so a relay that takes
// none (at its quota reserve, out of provider quota, logged out) must hand the
// fix back unstarted. The relay half runs the relay's own functions under node,
// with stand-ins for everything around them.

const fixReserveStubs = `
const calls = [];
let quotaHold = false, loginHold = false, quota = { admit: true };
let currentTask = { task_id: 'task-1', repo: 'acme/app', number: 1 };
let preemptingFix = null, displacedPrimaryPrompt = null, tokenExpiresAt = null, tokenRefreshFailedAt = null, activeHubIndex = 0;
const BACKEND = 'claude', CONTRIBUTOR_MODE = 'interactive', MODE_HEADLESS = 'headless', FIX_PR_MAX_PARALLEL = 1;
const parallelFixes = new Map(), deferredFixes = [], heldFixes = [];
const hub = { url: 'https://hive.example' }, hubs = [hub];
const console = { log: () => {}, warn: () => {}, error: () => {} };
const nothing = () => {};
const sanitizeHubText = String, nextSeq = () => 1, currentTaskHub = () => hub;
const fixPRLabel = (task) => 'acme/app#' + task.number;
const fixPRIdentity = fixPRLabel, fixPRHeldTask = (id) => parallelFixes.get(id) || null;
const fixPRRunningWhere = () => '', activeFixWorkerFor = () => null, fixPRsOverlap = () => false;
const noteTaskAttemptStart = () => calls.push('attempt'), injectGhToken = () => calls.push('token'), recordAuthorizedRepo = nothing;
const relaySupportsParallelFixes = () => true, writeTaskFooter = () => true, clearTaskFooter = nothing, failCurrentTask = nothing;
const declineObsoleteFix = () => false, releaseHeldFixes = nothing, isLocalOnlyTask = () => false, preemptedTaskLabel = () => 'the task';
const tmuxSendKeys = nothing;
const spawnParallelFix = (task) => calls.push('spawn ' + task.task_id);
const preemptInteractiveSession = (task) => calls.push('interrupt ' + task.task_id);
const sendTo = (_, frame) => calls.push([frame.type, frame.task_id, frame.task_gen, frame.reason].filter(Boolean).join(' '));
const quotaHoldActive = () => quotaHold, loginHoldActive = () => loginHold;
const evaluateContributorQuota = (task, reading, opts) => (opts.hub === hub ? quota : { admit: true });
const logContributorQuotaDecision = (_, decision) => calls.push('held ' + decision.reason);
const consumeQuotaOverrideOnce = () => calls.push('override spent');
const fix = (mode) => ({ kind: 'fix-pr', task_id: 'fix-1', task_gen: 7, repo: 'acme/app', number: 99, mode, github_token: 'x' });
// arrive hands the relay one fix-pr while its task runs, and returns what it did.
const arrive = (mode) => { calls.length = 0; handleFixPRInterrupt(fix(mode), hub); return calls.join(' + '); };
const wrong = [];
const want = (name, got, expected) => {
  if (got !== expected) wrong.push(name + ': the relay did "' + got + '", want "' + expected + '"');
};
`

const fixReserveEnd = `
process.stdout.write(wrong.join('\n'));
process.exit(wrong.length ? 1 : 0);
`

func runFixReserveJS(t *testing.T, cases, failMessage string) {
	t.Helper()
	relay, err := os.ReadFile("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"handleFixPRInterrupt", "settlePreemptingFix"}
	if strings.Contains(string(relay), "function declineFixWhileHeld(") {
		names = append(names, "declineFixWhileHeld")
	}
	quotaScopeRunRelayJS(t, names, fixReserveStubs, cases+fixReserveEnd, failMessage)
}

func TestRelayStartsNoFixBesideATaskWhileItTakesNoNewWork(t *testing.T) {
	runFixReserveJS(t, `
const declined = 'task_declined fix-1 7 local_capacity_guard';
const holds = {
  'at the quota reserve': ['held guarded + ' + declined, (on) => { quota = on ? { admit: false, reason: 'guarded' } : { admit: true }; }],
  'provider quota used up': [declined, (on) => { quotaHold = on; }],
  'login expired': [declined, (on) => { loginHold = on; }],
};
for (const [name, [expected, hold]] of Object.entries(holds)) {
  hold(true);
  want(name + ', beside the task', arrive('spawn'), expected);
  want(name + ', in place of the task', arrive('preempt'), expected);
  // A fix that waited behind another one meets the same check when its turn comes.
  calls.length = 0;
  preemptingFix = { task_id: 'fix-0', number: 98 };
  deferredFixes.push({ task: fix('preempt'), hub });
  settlePreemptingFix(true);
  want(name + ', after another fix', calls.join(' + '), 'task_complete fix-0 + ' + expected);
  hold(false);
}
quota = { admit: true, override: 'continue_once' };
want('continue-once', arrive('spawn'), 'override spent + attempt + token + spawn fix-1');
`, "the relay starts a fix beside its task although it takes no new work")
}

func TestRelayStillStartsAFixBesideATask(t *testing.T) {
	runFixReserveJS(t, `
want('beside the task', arrive('spawn'), 'attempt + token + spawn fix-1');
want('in place of the task', arrive('preempt'), 'attempt + token + interrupt fix-1');
// The hive repeats an assignment after a reconnect. The fix that runs goes on.
parallelFixes.set('fix-1', fix('spawn'));
quota = { admit: false, reason: 'guarded' };
want('repeated while it runs, at the reserve', arrive('spawn'), '');
`, "the relay does not start a fix beside its task as before")
}

// The hive's half: a fix handed back that way keeps its place in the queue, and
// no attempt is counted against the pull request.
func TestFixDeclinedForLocalCapacityStaysQueued(t *testing.T) {
	hub, c, fix, dispatched, _ := spawnedFixForDecline(t)
	(&wsSession{h: hub, contributor: c}).handleTaskDeclined(WSMessage{
		Type: "task_declined", TaskID: fix.TaskID, TaskGen: fix.TaskGen, Reason: "local_capacity_guard",
	})
	q := hub.FixQueueItems("bob")
	if len(q) != 1 || q[0].Number != 7 {
		t.Fatalf("queued = %+v, want org/r#7 back in the fix queue", q)
	}
	if q[0].Attempts != 0 {
		t.Errorf("attempts = %d, want none counted", q[0].Attempts)
	}
	if st := hub.FixQueueStatus("bob"); st.InFlight != 0 {
		t.Errorf("still in flight: %+v", st)
	}
	if len(*dispatched) != 0 {
		t.Errorf("handed straight back to the relay: %+v", *dispatched)
	}
	if !fixOwned(hub, "bob", "org/r#7") {
		t.Error("the fix is no longer recorded as the contributor's")
	}
}

// A fix handed out at a task boundary leaves the queue when it is declined, as
// before: the boundary serves queued fixes first, so it would only come again.
func TestFixDeclinedAtATaskBoundaryLeavesTheQueue(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixAckGrace = time.Millisecond
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)
	hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
	if len(*got) != 1 || (*got)[0].Mode != "boundary" {
		t.Fatalf("dispatches = %+v, want one at the task boundary", *got)
	}
	fix := (*got)[0]
	(&wsSession{h: hub, contributor: c}).handleTaskDeclined(WSMessage{
		Type: "task_declined", TaskID: fix.TaskID, TaskGen: fix.TaskGen, Reason: "local_capacity_guard",
	})
	if q := hub.FixQueueItems("alice"); len(q) != 0 {
		t.Fatalf("queued = %+v, want none", q)
	}
}
