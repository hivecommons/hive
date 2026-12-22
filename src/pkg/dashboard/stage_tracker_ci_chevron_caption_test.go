package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// A pending human decision is the review / human gate's chevron, never
// CI's. hivecommons/quorum-companion#289 (drawn as the sub-row of issue
// #288) lit the CI chevron with "CI 5/5 · required set unknown" — a
// required-set note, not even a verdict — while the row's own gate pill
// read "Needs human · decision" and asked a person to sign the release.
// The decision question rode inside the CI chevron's tooltip, so a review
// state rendered in the CI slot.
//
// The rule these tests pin: the CI chevron describes CI and only CI; the
// Review chevron describes the review; a person-owes-a-decision state
// belongs to the review / human gate. The row may still sit in the shared
// CI / Review display column (the anchor model deliberately shares it) —
// only the lit chevron and its caption must not cross over.
func TestStageTrackerDecisionLightsReviewNotCI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the CI / Review chevron captions were NOT executed by this run")
	}
	html := indexHTML(t)
	script := stageTrackerRowsPreludeJS(t, html) + "\n" + jsConstLine(t, html, "STAGE_TRACKER_PENDING_CHECKS_NAMED") + "\n" + jsFunc(t, html, "stageTrackerOwesHumanDecision") + "\n" + stageTrackerRowsFixtureJS + `
const HEAD ='c04c525f92d5f7b10c47ba27c40e9b972f388edd';
const recent = new Date(now - 30000).toISOString();
const CI_CAPTIONS = {
  '': 'CI unknown · all 5 checks passed · required set unknown',
  unknown: 'CI unknown · all 5 checks passed · required set unknown',
  missing: 'CI unknown · a required check has not reported',
  passing: 'CI green · all 5 checks passed',
  failing: 'CI unknown · build red · required set unknown',
  running: 'CI running · build-and-test',
  queued: 'CI running · build-and-test queued',
};
const REVIEW_CAPTIONS = {
  approved: 'REVIEWCAP approved 5/5',
  human_decision: 'REVIEWCAP needs owner sign-off',
  changes_requested: 'REVIEWCAP changes requested',
  reviewing: 'REVIEWCAP reviewer on it',
  unverified: 'REVIEWCAP unverified head',
};
const ci = state => ({ head: HEAD, state, active: state === 'running' || state === 'queued', checks_total: 5, checks_passed: state === '' || state === 'unknown' || state === 'missing' ? 5 : (state === 'passing' ? 5 : (state === 'failing' ? 3 : 2)), checks_failed: state === 'failing' ? 1 : 0, checks_pending: state === 'running' || state === 'queued' ? ['build-and-test'] : [], caption: CI_CAPTIONS[state] || ('CI ' + state), observed_at: recent, source: 'github' });
const review = state => ({ head: HEAD, state, active: state === 'reviewing', perspectives_total: 5, perspectives_done: state === 'approved' ? 5 : 3, caption: REVIEW_CAPTIONS[state] || ('REVIEWCAP ' + state), observed_at: recent, source: 'github' });
// A PR at the given stage. decision=true is the #289 shape: a person owes a
// decision on the row (stage 085, needs-decision) while CI has no verdict.
const row = (stage, ciState, reviewState, decision) => {
  const it = { kind: 'pr', repo: 'hivecommons/quorum-companion', number: 289, title: 'PR 289', url: 'https://github.com/hivecommons/quorum-companion/pull/289',
    author: 'ann', author_kind: 'human', created_at: '2026-01-01T09:00:00Z', head: HEAD, stage,
    stage_since: new Date(now - 3 * 3600 * 1000).toISOString(), display_column: 0,
    modifiers: decision ? ['regressed', 'needs-decision'] : [],
    caption: 'CI / Review', reason: decision ? 'linked-issue:hold:#247:blocked' : 'check-pending',
    ci_activity: ci(ciState), review_activity: review(reviewState) };
  if (decision) {
    it.decision_needed = { question: 'Sign the Windows and Linux release artifacts?' };
    it.human_gate = { reasons: [{ key: 'decision' }], actions: [] };
  }
  return it;
};
// The two column-50 chevrons out of a rendered strip.
const track = (html, kind) => {
  const m = new RegExp('<li class="ham-seg ham-activity-track ([^"]*)" data-track="' + kind + '"[\\s\\S]*?</li>').exec(html);
  assert.ok(m, 'missing ' + kind + ' track in: ' + html);
  return { cls: m[1], html: m[0] };
};
const lit = t => /(?:^| )active(?: |$)/.test(t.cls);
const copy = t => trackCopyText(t.html);

// 1. The #289 shape, top-level PR and nested sub-row alike: CI green-ish on
// observed checks but no verdict; review approved; a person owes a
// decision. Review is the one lit chevron and carries the review caption;
// the CI chevron is the icon alone with its own CI facts in the tooltip.
for (const decisionStage of [85]) {
  const pr = row(decisionStage, '', 'approved', true);
  const strip = stageTrackerStripItems(pr, stages, null, now, {});
  const sayCI = track(strip, 'ci'), sayReview = track(strip, 'review');
  assert.strictEqual(lit(sayCI), false, '#289 shape: CI must not be the lit chevron: ' + sayCI.html);
  assert.strictEqual(copy(sayCI), '', '#289 shape: CI carries no words while inactive: ' + copy(sayCI));
  assert.strictEqual(lit(sayReview), true, '#289 shape: Review is the lit chevron: ' + sayReview.html);
  assert.strictEqual(copy(sayReview), 'Review 5/5 approved', '#289 shape: Review carries the review caption: ' + copy(sayReview));
  assert.ok(sayCI.html.includes('CI 5/5 · required set unknown'), 'the CI chevron keeps its own CI facts in its hover: ' + sayCI.html);
  assert.ok(!sayCI.html.includes('Review'), 'no review text in the CI chevron: ' + sayCI.html);
  assert.ok(!sayCI.html.includes('Sign the Windows and Linux release artifacts'), 'the decision is not in the CI chevron: ' + sayCI.html);
  assert.ok(sayReview.html.includes('Sign the Windows and Linux release artifacts'), 'the decision rides the review / human gate chevron: ' + sayReview.html);
  // The nested sub-row (PR drawn under the issue it covers) renders the same.
  const issue = { kind: 'issue', repo: 'hivecommons/quorum-companion', number: 288, title: 'Issue 288', url: 'https://github.com/hivecommons/quorum-companion/issues/288',
    author: 'ann', author_kind: 'human', created_at: '2026-01-01T09:00:00Z', stage: 40, stage_since: '2026-01-01T09:00:00Z', modifiers: [],
    linked_prs: [Object.assign({}, pr, { number: 289, title: 'PR 289', url: 'https://github.com/hivecommons/quorum-companion/pull/289' })] };
  // The #288 / #289 shape: one covering PR, drawn inline on the issue row.
  const singleRendered = stageTrackerRowHtml(issue, stages, { nowMs: now });
  const inlineCI = track(singleRendered, 'ci'), inlineReview = track(singleRendered, 'review');
  assert.strictEqual(lit(inlineCI), lit(sayCI), 'inline covering-PR CI lit differs from the top-level row: ' + inlineCI.html);
  assert.strictEqual(copy(inlineCI), copy(sayCI), 'inline covering-PR CI caption differs from the top-level row: ' + copy(inlineCI));
  assert.strictEqual(lit(inlineReview), lit(sayReview), 'inline covering-PR Review lit differs from the top-level row: ' + inlineReview.html);
  assert.strictEqual(copy(inlineReview), copy(sayReview), 'inline covering-PR Review caption differs from the top-level row: ' + copy(inlineReview));
  // Two covering PRs: the PR is a true nested sub-row (stageTrackerSubRowHtml).
  const multi = Object.assign({}, issue, { linked_prs: [
    Object.assign({}, pr, { number: 289, title: 'PR 289', url: 'https://github.com/hivecommons/quorum-companion/pull/289' }),
    { number: 290, stage: 50, title: 'Another PR', url: 'https://github.com/hivecommons/quorum-companion/pull/290' },
  ] });
  const multiRendered = stageTrackerRowHtml(multi, stages, { nowMs: now });
  const marker = 'data-ham-sub-key="hivecommons/quorum-companion/pr#289"';
  assert.ok(multiRendered.includes(marker), 'the covering PR is drawn as a nested sub-row: ' + multiRendered);
  const sub = multiRendered.split(marker)[1].split('data-ham-sub-key=')[0];
  const subCI = track(sub, 'ci'), subReview = track(sub, 'review');
  assert.strictEqual(lit(subCI), lit(sayCI), 'nested sub-row CI lit differs from the top-level row: ' + subCI.html);
  assert.strictEqual(copy(subCI), copy(sayCI), 'nested sub-row CI caption differs from the top-level row: ' + copy(subCI));
  assert.strictEqual(lit(subReview), lit(sayReview), 'nested sub-row Review lit differs from the top-level row: ' + subReview.html);
  assert.strictEqual(copy(subReview), copy(sayReview), 'nested sub-row Review caption differs from the top-level row: ' + copy(subReview));
}

// 2. A red check is a genuine CI finding and keeps CI lit, decision or not;
// a running check is CI motion and likewise leads.
for (const stage of [50, 60, 85]) {
  const red = stageTrackerStripItems(row(stage, 'failing', 'approved', stage === 85), stages, null, now, {});
  const redCI = track(red, 'ci');
  assert.strictEqual(lit(redCI), true, 'a red check at ' + stage + ' keeps CI lit: ' + redCI.html);
  assert.ok(copy(redCI).startsWith('CI '), 'the lit CI chevron speaks a CI caption: ' + copy(redCI));
  const running = stageTrackerStripItems(row(stage, 'running', 'approved', stage === 85), stages, null, now, {});
  const runCI = track(running, 'ci');
  assert.strictEqual(lit(runCI), true, 'a running check at ' + stage + ' lights CI: ' + runCI.html);
  assert.ok(copy(runCI).startsWith('CI '), 'a running CI chevron speaks a CI caption: ' + copy(runCI));
}

// 3. Regression guard: walk every ci_activity × review_activity state (and
// every stage, decision or not) and assert the two chevrons never swap
// captions. A review caption (server caption or "Review …" words) never
// appears in the CI chevron; a CI caption never appears in the Review one;
// and whichever chevron is lit speaks its own track's words.
const ciStates = ['', 'unknown', 'missing', 'passing', 'failing', 'running', 'queued'];
const reviewStates = ['approved', 'human_decision', 'changes_requested', 'reviewing', 'unverified'];
let checked = 0;
for (const stage of [50, 60, 85]) {
  for (const decision of [false, true]) {
    if (decision !== (stage === 85)) continue;
    for (const ciState of ciStates) {
      for (const reviewState of reviewStates) {
        const it = row(stage, ciState, reviewState, decision);
        const s = stageTrackerStripItems(it, stages, null, now, {});
        const c = track(s, 'ci'), r = track(s, 'review');
        const reviewCaption = REVIEW_CAPTIONS[reviewState];
        const ciCaption = CI_CAPTIONS[ciState];
        assert.ok(!c.html.includes(reviewCaption), 'review caption in the CI chevron (stage ' + stage + ', ci ' + ciState + ', review ' + reviewState + '): ' + c.html);
        assert.ok(!copy(c).includes('Review'), 'review words in the CI chevron copy (stage ' + stage + ', ci ' + ciState + ', review ' + reviewState + '): ' + copy(c));
        assert.ok(!r.html.includes(ciCaption), 'CI caption in the Review chevron (stage ' + stage + ', ci ' + ciState + ', review ' + reviewState + '): ' + r.html);
        assert.ok(!/^CI /.test(copy(r)), 'CI words in the Review chevron copy (stage ' + stage + ', ci ' + ciState + ', review ' + reviewState + '): ' + copy(r));
        if (lit(c)) assert.ok(/^CI /.test(copy(c)), 'lit CI chevron without CI words: ' + copy(c));
        if (lit(r)) assert.ok(copy(r) === reviewCaption || /^Review/.test(copy(r)), 'lit Review chevron without review words: ' + copy(r));
        assert.ok(!(lit(c) && lit(r)), 'never two lit column-50 chevrons (stage ' + stage + ', ci ' + ciState + ', review ' + reviewState + '): ' + s);
        checked++;
      }
    }
  }
}
assert.ok(checked >= 100, 'the table walked ' + checked + ' state combinations');
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node fixture failed: %v\n%s", err, out)
	}
}

// TestStageTrackerOwesHumanDecisionPredicate pins the pure rule the lit
// chevron follows: a PR parked on a decision at 085 (or carrying a
// needs-decision ask / question) owes a person; a structured blocker, a
// missing App permission, an issue and a plain CI row do not.
func TestStageTrackerOwesHumanDecisionPredicate(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the decision predicate was NOT executed by this run")
	}
	html := indexHTML(t)
	script := strings.Join([]string{
		"const assert = require('assert');",
		jsConstLine(t, html, "STAGE_TRACKER_NEEDS_DECISION"),
		jsFunc(t, html, "stageTrackerOwesHumanDecision"),
	}, "\n") + `
const pr = extra => Object.assign({ kind: 'pr', repo: 'o/r', number: 1, stage: 85 }, extra || {});
assert.strictEqual(stageTrackerOwesHumanDecision(pr()), true, '085 PR owes a decision');
assert.strictEqual(stageTrackerOwesHumanDecision(pr({ stage: 50, modifiers: ['needs-decision'] })), true, 'needs-decision modifier owes a decision');
assert.strictEqual(stageTrackerOwesHumanDecision(pr({ stage: 50, decision_needed: { question: 'Which one?' } })), true, 'a decision question owes a decision');
assert.strictEqual(stageTrackerOwesHumanDecision(pr({ stage: 50, decision_needed: { question: '   ' } })), false, 'a blank question is not an ask');
assert.strictEqual(stageTrackerOwesHumanDecision(pr({ stage: 50 })), false, 'a plain CI row does not owe a decision');
assert.strictEqual(stageTrackerOwesHumanDecision(pr({ unauthorized_step: 'approve workflow runs' })), false, 'a missing permission is its own pill, not a decision');
assert.strictEqual(stageTrackerOwesHumanDecision(pr({ blocker: { short: 'App lacks workflows permission' } })), false, 'a structured blocker is its own pill, not a decision');
assert.strictEqual(stageTrackerOwesHumanDecision(pr({ kind: 'issue', stage: 45 })), false, 'an issue decision belongs to the issue column');
assert.strictEqual(stageTrackerOwesHumanDecision(null), false);
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node fixture failed: %v\n%s", err, out)
	}
}
