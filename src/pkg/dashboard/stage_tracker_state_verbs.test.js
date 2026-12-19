// The verbs a row offers depend on its state, not on a fixed list
//. A row reading "CI 73/77 · 4 failing" still
// offered "Approve as-is" and a vague "Let hive decide" — two answers that
// contradict the row and each other. This runs the shipped gate pill and the
// shipped row-menu builder over the four states the matrix names, on the
// dashboard's two verb surfaces:
//
//   CI red                  no Approve as-is, no Merge; "Ask author to fix CI"
//   CI inconclusive         no Approve as-is, no Merge; "Let hive decide"
//                           (nothing is failing, so nothing to repair)
//   CI green, asking        Approve and Merge offered; "Let hive decide"
//   needs-human, other cause  the present decision set, unchanged
//   sentinel hold           "Confirm safe" and "Let hive decide", red or green
//   hold                    hold / release as today
//
// and pins the CI-red nudge copy (the confirm dialog and the plan preview).
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}
const fn = (name, args) => pick(new RegExp('function ' + name + '\\(' + args + '\\) \\{[\\s\\S]*?\\n    \\}\\n'), name);
const line = name => pick(new RegExp('const ' + name + ' = [^\\n]*\\n'), name);

const src = [
  'var toasts = []; var fetched = 0; var _stageTrackerEtag = "e"; var _stageTrackerSig = "s"; var _stageTracker = null;',
  'function showToast(msg, type) { toasts.push(type + ":" + msg); }',
  'function fetchStageTracker() { fetched++; }',
  'function esc(s) { return String(s == null ? "" : s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"); }',
  line('STAGE_TRACKER_TERMINAL'),
  line('STAGE_TRACKER_DECISION_STAGES'),
  line('STAGE_TRACKER_DELEGATE_ALL_MIN'),
  line('STAGE_TRACKER_WHY_WRITE'),
  pick(/const STAGE_TRACKER_DELEGATE_EXPLANATION = [^\n]*\n/, 'STAGE_TRACKER_DELEGATE_EXPLANATION'),
  line('STAGE_TRACKER_PLAN_TITLE'),
  line('STAGE_TRACKER_PLAN_EYEBROW'),
  line('STAGE_TRACKER_PLAN_BUTTON_DELEGATE'),
  line('STAGE_TRACKER_PLAN_BUTTON_MERGE'),
  line('STAGE_TRACKER_PLAN_MERGE_ACTIONS'),
  line('STAGE_TRACKER_PLAN_MERGE_WHY'),
  line('STAGE_TRACKER_PLAN_NEXT_MAX'),
  line('STAGE_TRACKER_PLAN_TITLE_MAX'),
  line('STAGE_TRACKER_PLAN_RAILS'),
  pick(/function stageTrackerRefOf\(item\) \{[^\n]*\n/, 'stageTrackerRefOf'),
  pick(/function stageTrackerItemKey\(it\) \{[^\n]*\n/, 'stageTrackerItemKey'),
  fn('stageTrackerLinkedPRItem', 'issue, lp'),
  fn('stageTrackerLinkedPROpen', 'lp, issue'),
  fn('stageTrackerNestedOpenPRs', 'issue'),
  fn('stageTrackerPRParked', 'it'),
  fn('stageTrackerOffersMerge', 'it'),
  fn('stageTrackerParkedNestedPRs', 'item'),
  fn('stageTrackerDecisionTarget', 'item'),
  fn('stageTrackerDelegateTargets', 'item'),
  fn('stageTrackerServerDelegate', 'item'),
  fn('stageTrackerDecideOptions', 'item, ctx'),
  fn('stageTrackerSentinelPreface', 'items'),
  fn('stageTrackerDelegateConfirm', 'items'),
  fn('stageTrackerPlanSentence', 'pl'),
  fn('stageTrackerPlanTruncate', 'text, max'),
  fn('stageTrackerPlanClankers', 'pl'),
  fn('stageTrackerDelegatePlanMergeAction', 'plans'),
  fn('stageTrackerDelegatePlanOffersMerge', 'plans'),
  fn('stageTrackerDelegatePlanMergeLabel', 'plans'),
  fn('stageTrackerDelegatePlanMergeable', 'plans'),
  fn('stageTrackerDelegatePlanMergeReason', 'plans'),
  fn('stageTrackerDelegatePlanView', 'plans, sentinel, copy'),
  'function stageTrackerActionLabel(id) { return id === "decide:delegate" ? "Let hive decide" : id; }',
  'function stageTrackerSentinelAlertOpen(item) { return false; }',
  'function stageTrackerNothingToActOn(id, rows) {}',
  // The two modules under test, as shipped.
  fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-human-gate.js'), 'utf8'),
  fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-gate-truth.js'), 'utf8'),
  // The shipped pure helpers the row-menu and preview builders share.
  fn('stageTrackerCIVerbLabel', 'id, item'),
  `return {
    gateHtml: stageTrackerHumanGateHtml,
    verbs: stageTrackerHumanGateVerbs,
    reasons: stageTrackerHumanGateReasons,
    decideOptions: stageTrackerDecideOptions,
    confirm: stageTrackerDelegateConfirm,
    planView: stageTrackerDelegatePlanView,
    ciState: stageTrackerCIGateState,
    blocks: stageTrackerCIBlocksHead,
    allows: stageTrackerCIAllowsAction,
    nudgeLabel: () => STAGE_TRACKER_CI_NUDGE_LABEL,
    ciWhyRed: stageTrackerCIWhyRed,
  };`,
].join('\n');
const api = new Function(src)();

const verbsOf = h => Array.from(h.matchAll(/data-ham-act="([^"]*)"/g)).map(m => m[1]).filter((v, i, a) => a.indexOf(v) === i);
const labelOf = (h, id) => {
  const m = new RegExp('data-ham-act="' + id + '"[^>]*>([^<]*)<').exec(h);
  return m ? m[1] : '';
};
const titleOf = (h, id) => {
  const m = new RegExp('data-ham-act="' + id + '"[^>]*title="([^"]*)"').exec(h);
  return m ? m[1] : '';
};

// A PR parked at 085 on a decision (the state that drew "Approve as-is"),
// with the CI the matrix varies.
function parkedPR(ciState, extra) {
  const it = {
    repo: 'acme/api', number: 73, kind: 'pr', stage: 85, head: 'abc1234',
    modifiers: ['needs-decision'], needs_human: true, author_kind: 'clanker',
    reason: 'contributor-lane:changes-requested',
  };
  if (ciState) it.ci_activity = { head: 'abc1234', state: ciState, checks_passed: 73, checks_total: 77 };
  return Object.assign(it, extra || {});
}

const DECISION_VERBS = ['gate:decide', 'decide:approve', 'decide:delegate'];
const BLOCKED_VERBS = ['gate:decide', 'decide:delegate'];

// ── 1. CI red ──────────────────────────────────────────────────────────
test('CI red: no Approve as-is, no Merge, and the one verb is the author nudge', () => {
  const it = parkedPR('failing');
  it.ci_activity.checks_failing = ['lint', 'build', 'test', 'pr-title'];
  it.ci_activity.checks_failed = 4;
  assert.strictEqual(api.ciState(it), 'red');
  assert.strictEqual(api.blocks(it), true);

  // The gate pill: the approval is gone, the delegate verb is the nudge.
  const row = api.gateHtml(it, it, Date.now());
  assert.deepStrictEqual(verbsOf(row), BLOCKED_VERBS, 'gate verbs: ' + row);
  assert.ok(verbsOf(row).indexOf('decide:approve') < 0, 'Approve as-is never rides a red head: ' + row);
  assert.strictEqual(labelOf(row, 'decide:delegate'), 'Ask author to fix CI');
  assert.ok(!/Approve as-is|Let hive decide/.test(row.replace(/title="[^"]*"/g, '')), 'neither old verb is named: ' + row);

  // The row menu / modal options: same matrix, no approval or merge.
  const opts = api.decideOptions(it, { canHold: true, user: 'maintainer' });
  const ids = opts.map(o => o.id);
  assert.ok(ids.indexOf('decide:approve') < 0, 'no approve option: ' + ids.join(','));
  assert.ok(ids.indexOf('decide:merge-now') < 0 && ids.indexOf('decide:queue-merge') < 0, 'no merge option: ' + ids.join(','));
  const delegate = opts.find(o => o.id === 'decide:delegate');
  assert.strictEqual(delegate.label, 'Ask author to fix CI');
  assert.match(delegate.consequence, /CI is red on this head/, 'the hover says why approve and merge are gone');
  for (const check of ['lint', 'build']) {
    assert.ok(delegate.consequence.includes(check), 'the nudge names the failing check ' + check + ': ' + delegate.consequence);
  }
  // The other decision verbs that are neither approval nor merge stay.
  assert.ok(ids.indexOf('decide:direction') >= 0 && ids.indexOf('decide:close-superseded') >= 0);
});

test('CI red: the nudge copy names one instruction, never a merge decision', () => {
  const it = parkedPR('failing');
  const c = api.confirm([it]);
  assert.strictEqual(c.title, 'Ask author to fix CI');
  assert.strictEqual(c.confirmLabel, 'Ask author to fix CI');
  assert.match(c.message, /posts one instruction/);
  assert.match(c.message, /nothing is approved, merged, or re-authored/i);
  assert.ok(!/Let the hive decide/.test(c.message), c.message);

  // The plan preview: nudge title and primary, and no merge button beside it
  // even when the plan calls the head mergeable as it is.
  const plan = { ref: 'acme/api#73', would: 'ask the author to fix CI', consequences: ['the author is nudged'], alternatives: [{ action: 'decide:queue-merge', label: 'Approve and let hive merge', enabled: true }], mergeable_as_is: true };
  const view = api.planView([plan], '', { nudge: true, title: 'Ask author to fix CI', primary: 'Ask author to fix CI' });
  assert.strictEqual(view.title, 'Ask author to fix CI');
  assert.strictEqual(view.primary, 'Ask author to fix CI');
  assert.strictEqual(view.nudge, true);
  assert.strictEqual(view.showMerge, false, 'no merge button on the nudge');
});

// ── 1b. The named-checks cap ────────────────────────────────────────────
// The nudge names at most STAGE_TRACKER_CI_FAILING_NAMED (3) failing
// checks, then "and N more". The server builds the same sentence from its
// own cap (decisionCINudgeChecksNamed in stage_tracker_decision.go); the Go
// twin of this test is TestDecisionCINudgeNamesCappedChecks
// (stage_tracker_state_verbs_test.go). Change both caps together or the two
// tests fail.
test('CI red: the nudge names three failing checks, then "and N more"', () => {
  const it = parkedPR('failing');
  it.ci_activity.checks_failing = ['lint', 'build', 'test', 'pr-title', 'e2e'];
  it.ci_activity.checks_failed = 5;
  assert.strictEqual(
    api.ciWhyRed(it),
    'CI is red on this head (lint, build, test and 2 more), so nothing is approved or merged. '
  );
});

// ── 2. CI inconclusive ──────────────────────────────────────────────────
// No verdict blocks the merge and the approval, but it is not a failure:
// with no failing blocking check the delegate keeps its plain label and the
// row never claims the author has CI to fix (hivecommons/hive#24344).
test('CI inconclusive (no verdict): no approve or merge, but no author nudge either', () => {
  for (const state of ['missing', 'unknown']) {
    const it = parkedPR(state, { ci_activity: { head: 'abc1234', state, checks_passed: 91, checks_total: 91, checks_failed: 0 } });
    assert.strictEqual(api.ciState(it), 'inconclusive', state);
    assert.strictEqual(api.blocks(it), true, state);
    const row = api.gateHtml(it, it, Date.now());
    assert.deepStrictEqual(verbsOf(row), BLOCKED_VERBS, state + ' gate verbs: ' + row);
    assert.strictEqual(labelOf(row, 'decide:delegate'), 'Let hive decide', state);
    assert.ok(!/Ask author to fix CI/.test(row), state + ' must not ask for a fix that is not there: ' + row);
    const opts = api.decideOptions(it, { canHold: true, user: 'maintainer' });
    const ids = opts.map(o => o.id);
    assert.ok(ids.indexOf('decide:approve') < 0, state + ' no approve: ' + ids.join(','));
    assert.ok(!opts.some(o => o.label === 'Ask author to fix CI'), state + ' menu never nudges: ' + ids.join(','));
  }
});

// ── 2b. Sentinel holds ──────────────────────────────────────────────────
// A sentinel alert is a maintainer confirmation, not a repair: its verbs are
// Confirm safe and Let hive decide, red or green (hivecommons/hive#24344).
// On a red head the verb keeps its decision reading but not the warning:
// the hover, the menu consequence and the confirm still say CI is red.
test('a sentinel hold offers Confirm safe and Let hive decide, never the CI nudge', () => {
  for (const state of ['passing', 'unknown', 'failing']) {
    const it = { repo: 'hivecommons/hive', number: 24344, kind: 'pr', stage: 90, head: 'abc1234', author_kind: 'clanker',
      reason: 'sentinel-alert', human_merge_reason: 'sentinel-alert',
      sentinel_alert: true, sentinel_reason: 'touch .github/workflows', ci_activity: { head: 'abc1234', state, checks_passed: 19, checks_total: 19, checks_failing: state === 'failing' ? ['lint'] : [] } };
    const row = api.gateHtml(it, it, Date.now());
    assert.deepStrictEqual(verbsOf(row), ['gate:confirm-sentinel', 'decide:delegate'], state + ' gate verbs: ' + row);
    assert.strictEqual(labelOf(row, 'gate:confirm-sentinel'), 'Confirm safe', state);
    assert.strictEqual(labelOf(row, 'decide:delegate'), 'Let hive decide', state);
    assert.ok(!/Ask author to fix CI/.test(row), state + ' sentinel row never nudges: ' + row);
    const hover = titleOf(row, 'decide:delegate');
    if (state === 'failing') {
      assert.ok(/CI is red on this head/.test(hover), state + ' delegate hover keeps the CI-red warning: ' + hover);
      assert.ok(/lint/.test(hover), state + ' delegate hover names the failing check: ' + hover);
      const opts = api.decideOptions(it, { canHold: true, user: 'maintainer' });
      const delegate = opts.find(o => o.id === 'decide:delegate');
      assert.ok(delegate, state + ' keeps the delegate option');
      assert.ok(/CI is red on this head/.test(String(delegate.consequence || '')), state + ' delegate consequence keeps the CI-red warning: ' + JSON.stringify(delegate));
      assert.ok(!/Ask author to fix CI/.test(delegate.label), state + ' delegate label stays a decision');
      const confirm = api.confirm([it]);
      assert.ok(/CI is red on this head/.test(confirm.message), state + ' delegate confirm keeps the CI-red warning: ' + confirm.message);
      assert.strictEqual(confirm.title, 'Let hive decide', state + ' confirm title stays a decision');
    } else {
      assert.ok(!/CI is red on this head/.test(hover), state + ' delegate hover must not claim red CI: ' + hover);
    }
  }
});

// ── 3. CI green, awaiting a human merge decision ────────────────────────
test('CI green: Approve as-is and Merge are offered, and Let hive decide is the merge decision', () => {
  const it = parkedPR('passing');
  assert.strictEqual(api.ciState(it), 'green');
  assert.strictEqual(api.blocks(it), false);
  const row = api.gateHtml(it, it, Date.now());
  assert.deepStrictEqual(verbsOf(row), DECISION_VERBS, 'gate verbs: ' + row);
  assert.strictEqual(labelOf(row, 'decide:approve'), 'Approve as-is');
  assert.strictEqual(labelOf(row, 'decide:delegate'), 'Let hive decide');
  const opts = api.decideOptions(it, { canHold: true, user: 'maintainer' });
  const ids = opts.map(o => o.id);
  assert.ok(ids.indexOf('decide:approve') >= 0, ids.join(','));
  assert.strictEqual(opts.find(o => o.id === 'decide:delegate').label, 'Let hive decide');
  // The merge verbs the row's popover and the widget letter live on (the
  // server's decision options) are allowed on a green head.
  for (const id of ['decide:approve', 'decide:queue-merge', 'decide:merge-now']) {
    assert.strictEqual(api.allows(id, it), true, id + ' is allowed on a green head');
  }
});

// ── 4. Needs-human for a reason other than CI ───────────────────────────
test('needs-human for another reason: the present decision set is unchanged', () => {
  // A reviewer's sign-off ask on a green head: Approve and the ask, not a nudge.
  const review = parkedPR('passing', { review_activity: { head: 'abc1234', state: 'human_decision', caption: 'needs owner sign-off' } });
  const reviewRow = api.gateHtml(review, review, Date.now());
  assert.ok(verbsOf(reviewRow).indexOf('decide:approve') >= 0, 'review ask keeps Approve: ' + reviewRow);
  assert.strictEqual(labelOf(reviewRow, 'decide:delegate'), 'Let hive decide');

  // A blocking sentinel alert on a head the hive did not park: only its own
  // answer acts, exactly as before.
  const sentinel = { repo: 'acme/api', number: 60, kind: 'pr', stage: 60, head: 'abc1234', author_kind: 'clanker',
    sentinel_alert: true, sentinel_reason: 'workflow change', ci_activity: { head: 'abc1234', state: 'passing' } };
  const reasons = api.reasons(sentinel);
  assert.ok(reasons.some(r => r.key === 'sentinel'), JSON.stringify(reasons));
  const row = api.gateHtml(sentinel, sentinel, Date.now());
  assert.ok(verbsOf(row).indexOf('gate:confirm-sentinel') >= 0, 'Confirm safe stays: ' + row);
  assert.ok(!/Ask author to fix CI/.test(row), 'a green head is never a nudge: ' + row);
});

// ── 5. Hold rows ────────────────────────────────────────────────────────
test('hold: hold and release are unchanged; a red head still offers no approve', () => {
  const held = parkedPR('passing', { modifiers: ['hold'], hold: { by: 'clubanderson', reason: 'soak' } });
  const row = api.gateHtml(held, held, Date.now());
  assert.ok(verbsOf(row).indexOf('release') >= 0, 'Release hold stays: ' + row);
  assert.ok(verbsOf(row).indexOf('decide:approve') >= 0, 'a green held head keeps Approve: ' + row);

  const heldRed = parkedPR('failing', { modifiers: ['hold'], hold: { by: 'clubanderson', reason: 'soak' } });
  const redRow = api.gateHtml(heldRed, heldRed, Date.now());
  assert.ok(verbsOf(redRow).indexOf('release') >= 0, 'Release hold stays on a red head: ' + redRow);
  assert.ok(verbsOf(redRow).indexOf('decide:approve') < 0, 'but Approve does not: ' + redRow);
  assert.strictEqual(labelOf(redRow, 'decide:delegate'), 'Ask author to fix CI');
});

// ── 6. Regression: approve/merge never appear while CI is red ───────────
test('regression: no approve or merge verb on any red or inconclusive row, on either surface', () => {
  for (const ciState of ['failing', 'missing', 'unknown']) {
    for (const stage of [85, 90]) {
      const it = parkedPR(ciState, stage === 90 ? { stage: 90, modifiers: [], reason: 'untrusted-author', manual_merge: true } : {});
      const row = api.gateHtml(it, it, Date.now());
      for (const id of verbsOf(row)) {
        assert.ok(id !== 'decide:approve' && id !== 'decide:merge-now' && id !== 'decide:queue-merge', ciState + '/' + stage + ' gate drew ' + id + ': ' + row);
      }
      assert.ok(!/Approve as-is/.test(row), ciState + '/' + stage + ' drew Approve as-is');
      const ids = api.decideOptions(it, { canHold: true, user: 'maintainer' }).map(o => o.id);
      for (const id of ['decide:approve', 'decide:merge-now', 'decide:queue-merge']) {
        assert.ok(ids.indexOf(id) < 0, ciState + '/' + stage + ' menu drew ' + id);
      }
    }
  }
});

// ── 7. In flight is not red ─────────────────────────────────────────────
test('CI running is mid-flight, not a CI failure: the verbs stay, disabled with the reason', () => {
  const it = parkedPR('running');
  assert.strictEqual(api.ciState(it), 'running');
  assert.strictEqual(api.blocks(it), false);
  const row = api.gateHtml(it, it, Date.now());
  const ids = verbsOf(row);
  assert.ok(ids.indexOf('decide:approve') >= 0, 'the approval is still named: ' + row);
  assert.strictEqual(labelOf(row, 'decide:delegate'), 'Let hive decide');
});

// ── 8. Server state wins over the client's own read ─────────────────────
test('the server human_gate.ci drives the matrix when the payload carries it', () => {
  // A payload with no ci_activity but the server's gate state red: still blocked.
  const it = parkedPR('', { human_gate: { reasons: ['decision'], actions: BLOCKED_VERBS, ci: 'red' } });
  assert.strictEqual(api.ciState(it), 'red');
  assert.strictEqual(api.blocks(it), true);
  assert.deepStrictEqual(verbsOf(api.gateHtml(it, it, Date.now())), BLOCKED_VERBS);
});
