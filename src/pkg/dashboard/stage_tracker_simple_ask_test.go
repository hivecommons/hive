package dashboard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// A row that asks says whether it can be sent back, and names the one person
// the review's question asks.
func TestStageTrackerSimpleAskNamesWhoAndWhat(t *testing.T) {
	now := time.Date(2026, 12, 26, 23, 0, 0, 0, time.UTC)
	hoursAgo := func(h int) *time.Time { at := now.Add(-time.Duration(h) * time.Hour); return &at }
	const named = "@sam should merge (or decline) this new workflow."
	ask := func(edit func(*StageTrackerItem)) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateHumanDecision)
		it.Author, it.NeedsHuman = "acme-hive[bot]", true
		it.ReviewActivity.Blocker, it.ReviewActivity.askedQuestion, it.ReviewActivity.Since = named, named, hoursAgo(6)
		it.DecisionNeeded = &StageTrackerDecision{Question: named, Options: []StageTrackerDecisionOption{
			decisionOption(decisionActionDelegate, "Let hive decide", true, ""), decisionOption(decisionActionApprove, "Approve", true, ""), decisionOption(decisionActionDirection, "Give direction", true, "")}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	lapsed := yourTurn(OwnershipReasonReviewRequiresHuman, reviewDeciderLapsedReason("sam", now.Add(-80*time.Hour), now))
	for _, tc := range []struct {
		name     string
		item     StageTrackerItem
		sendBack bool
		waitsFor string
	}{
		{"the question names one person", ask(nil), true, "sam"},
		{"it names nobody", ask(func(it *StageTrackerItem) {
			it.ReviewActivity.askedQuestion = "Should this alert page a person?"
		}), true, ""},
		{"it names two people", ask(func(it *StageTrackerItem) {
			it.ReviewActivity.askedQuestion = "@sam or @ann should decide."
		}), true, ""},
		{"the name is only in a reviewer's summary", ask(func(it *StageTrackerItem) {
			it.ReviewActivity.askedQuestion = ""
			it.ReviewActivity.Blocker = "security requires human: @sam wrote the token code."
			it.DecisionNeeded.Question = "A reviewer handed this to a person: " + it.ReviewActivity.Blocker
		}), true, ""},
		{"the person had three days", ask(func(it *StageTrackerItem) { it.ReviewActivity.Since = hoursAgo(73) }), true, ""},
		{"the time of the question is unknown", ask(func(it *StageTrackerItem) { it.ReviewActivity.Since = nil }), true, ""},
		{"ownership says the person let it lapse on an older head", ask(func(it *StageTrackerItem) { it.Ownership = &lapsed }), true, ""},
		{"approved, held for another reason", ask(func(it *StageTrackerItem) { it.ReviewActivity.State = reviewStateApproved }), true, ""},
		{"nobody can carry a direction", ask(func(it *StageTrackerItem) { it.DecisionNeeded.Options[2].Enabled = false }), false, "sam"},
		{"a merged pull request replaced it, so the row asks to close it", ask(func(it *StageTrackerItem) {
			it.Superseded = &github.ReviewQueueSuperseded{Reason: github.ReviewQueueSupersededReason, KeepReason: github.SupersessionHeldReason, CloserPR: 81}
		}), false, ""},
		{"a row that asks nothing", consistencyPR(80, "passing", reviewStateApproved), false, ""},
	} {
		resp := StageTrackerResponse{GeneratedAt: now, Items: []StageTrackerItem{tc.item}}
		(&Server{}).stageTrackerApplyConsistency(&resp)
		s := resp.Items[0].Simple
		if s.SendBack != tc.sendBack || s.WaitsFor != tc.waitsFor {
			t.Errorf("%s: send_back=%v waits_for=%q, want %v %q", tc.name, s.SendBack, s.WaitsFor, tc.sendBack, tc.waitsFor)
		}
	}
	raw, err := json.Marshal(StageTrackerSimple{SendBack: true, WaitsFor: "sam"})
	if err != nil || !strings.Contains(string(raw), `"send_back":true`) || !strings.Contains(string(raw), `"waits_for":"sam"`) {
		t.Errorf("wire = %s, %v", raw, err)
	}
}

// Only a question that ownership lets name a decider reaches waits_for. A
// verdict held by the fix-cycle cap shows a reviewer's summary as its blocker,
// and a login in it hides nobody's buttons.
func TestStageTrackerSimpleWaitsForReadsOnlyTheAskedQuestion(t *testing.T) {
	now := time.Date(2026, 12, 26, 23, 0, 0, 0, time.UTC)
	recorded := now.Add(-6 * time.Hour)
	pr := github.PullRequest{Repo: "acme/api", Number: 7, HeadSHA: consistencyHead}
	const question, summary = "@sam should merge (or decline) this.", "security: @sam wrote the token code"
	for _, tc := range []struct {
		name     string
		edit     func(*review.Aggregate)
		blocker  string
		waitsFor string
	}{
		{"a recorded question", func(a *review.Aggregate) {}, question, "sam"},
		{"the cap, with only a summary", func(a *review.Aggregate) {
			a.DecisionRequested, a.DecisionQuestion, a.FixAttempts, a.MaxFixAttempts = false, "", 3, 3
		}, summary, ""},
		{"the cap keeps its question", func(a *review.Aggregate) { a.FixAttempts, a.MaxFixAttempts = 3, 3 }, question, ""},
		{"no decision was requested", func(a *review.Aggregate) { a.DecisionRequested = false }, question, ""},
	} {
		for _, carried := range []bool{false, true} {
			agg := review.Aggregate{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Verdict: review.VerdictRequiresHuman, RequiresHuman: true,
				DecisionRequested: true, DecisionQuestion: question, HumanSummaries: []string{summary}, RecordedAt: recorded}
			tc.edit(&agg)
			var bundle *evidence.Bundle
			if carried {
				agg.Delta = &review.DeltaReviewInfo{PreviousHead: "26fe096bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Trivial: true}
			} else {
				bundle = &evidence.Bundle{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, UpdatedAt: recorded,
					Verdicts: []evidence.Verdict{{Perspective: "security", Verdict: "requires_human", RecordedAt: recorded}}}
			}
			activity := stageTrackerReviewActivity(pr, bundle, &agg, review.DispatchState{}, nil, now)
			activity.Since = &recorded
			it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateHumanDecision)
			it.Author, it.NeedsHuman, it.ReviewActivity = "acme-hive[bot]", true, activity
			resp := StageTrackerResponse{GeneratedAt: now, Items: []StageTrackerItem{it}}
			(&Server{}).stageTrackerApplyConsistency(&resp)
			s := resp.Items[0].Simple
			if activity.State != reviewStateHumanDecision || activity.Blocker != tc.blocker || !s.NeedsDecision || s.WaitsFor != tc.waitsFor {
				t.Errorf("%s (carried=%v): state=%q blocker=%q needs_decision=%v waits_for=%q, want blocker %q waits_for %q",
					tc.name, carried, activity.State, activity.Blocker, s.NeedsDecision, s.WaitsFor, tc.blocker, tc.waitsFor)
			}
		}
	}
}

// The Simple row says what it wants from the reader, why, and whose it is when
// it is not the reader's.
func TestStageTrackerSimpleRowSaysWhatItWants(t *testing.T) {
	src, err := os.ReadFile("static-src/js/tracker-row-simple.js")
	if err != nil {
		t.Fatal(err)
	}
	runNodeScript(t, `
const assert = require('assert');
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const stageTrackerRefOf = it => it.repo + '#' + it.number;
global.window = { _hiveGitHubLogin: 'ann' };
`+string(src)+`
const pr = { kind: 'pr', repo: 'acme/api', number: 7, url: 'https://github.com/acme/api/pull/7' };
const issue = { kind: 'issue', repo: 'acme/api', number: 3, url: 'https://github.com/acme/api/issues/3' };
const pill = html => (/<span class="ham-badge[^>]*>([^<]*)</.exec(html) || [])[1];
const buttons = html => [...html.matchAll(/<button type="button" class="([^"]*)" data-ham-act="([^"]+)"[^>]*>([^<]+)</g)].map(m => m[2] + '=' + m[3] + (m[1].includes('ham-act-secondary') ? '' : '*'));
const why = (state, subject) => stageTrackerSimpleWhyHtml(subject || pr, state).replace(/<[^>]+>/g, '');
const ask = extra => Object.assign({ stage: 'Review', fact: 'passed', needs_decision: true, approve: 'decide:approve', send_back: true, why: 'The reviewer wants your sign-off.' }, extra);
const row = (state, subject) => { const html = stageTrackerSimpleMarkerHtml(subject || pr, state); return [pill(html)].concat(buttons(html)); };

assert.deepStrictEqual(row(ask()), ['You: decide', 'decide:approve=Approve and merge*', 'decide:delegate=Let hive decide'], 'no Send back button: Give direction is in the row menu');
assert.deepStrictEqual(row(ask({ approve: 'decide:queue-merge' }))[1], 'decide:queue-merge=Approve and merge*');
assert.deepStrictEqual(row(ask(), issue), ['You: decide', 'decide:approve=Approve*', 'decide:delegate=Let hive decide'], 'an issue has nothing to merge');
assert.deepStrictEqual(row(ask({ approve: 'decide:merge-now', send_back: false }))[1], 'decide:merge-now=Approve and merge*', 'a pull request has one lead label');
assert.deepStrictEqual(row(ask({ approve: '', send_back: false }), issue), ['You: decide', 'decide:delegate=Let hive decide*']);
assert.deepStrictEqual(row(ask({ approve: '', send_back: false, answer: 'It stays blocked.', actions: [{ id: 'decide:approve', label: 'Unblock' }, { id: 'hold', label: 'Put on hold' }] }), issue), ['You: decide', 'decide:approve=Unblock*', 'hold=Put on hold']);

assert.deepStrictEqual(row(ask({ waits_for: 'sam' })), ['Waiting for sam'], 'another person: nothing to press');
assert.strictEqual(why(ask({ waits_for: 'sam' })), "Waiting for sam: the review's question names them. The reviewer wants your sign-off.", 'a row never names a person without saying why');
// The hive's owner can act on any row, so the owner is always asked.
window._hiveRole = 'owner';
assert.deepStrictEqual(row(ask({ waits_for: 'sam' })), ['You: decide', 'decide:approve=Approve and merge*', 'decide:delegate=Let hive decide']);
assert.strictEqual(why(ask({ waits_for: 'sam' })), 'Why you: The reviewer wants your sign-off.');
window._hiveRole = 'read-write';
assert.strictEqual(row(ask({ waits_for: 'Ann' }))[0], 'You: decide', 'the reader is that person');
window._hiveGitHubLogin = '';
assert.strictEqual(row(ask({ waits_for: 'sam' }))[0], 'You: decide', 'a reader the page cannot name is still asked');
window._hiveGitHubLogin = 'ann';

// The sentence is the server's (simple.why): drawn whole, never cut or
// reworded here; the whole reason (simple.why_full) is the hover.
assert.strictEqual(why(ask()), 'Why you: The reviewer wants your sign-off.');
assert.ok(stageTrackerSimpleWhyHtml(pr, ask({ why_full: 'A reviewer handed this to a person: the gate is new.' })).includes('title="A reviewer handed this to a person: the gate is new."'));
assert.ok(stageTrackerSimpleWhyHtml(pr, ask()).includes('title="The reviewer wants your sign-off."'));
assert.ok(stageTrackerSimpleWhyHtml(pr, ask({ why: 'Waits on #5.' })).includes('href="https://github.com/acme/api/issues/5"'));
assert.strictEqual(why(ask({ why: 'The issue it closes is on hold: #5.' })), 'Why you: The issue it closes is on hold: #5.');
// One tooltip on each button, the same on every row.
const tips = html => [...html.matchAll(/<button type="button"[^>]*data-ham-act="([^"]+)"[^>]*title="([^"]*)"/g)].map(m => m[1] + '=' + m[2]);
assert.deepStrictEqual(tips(stageTrackerSimpleMarkerHtml(pr, ask())), ['decide:approve=Records your approval. The hive merges the pull request once its checks pass.', 'decide:delegate=The hive shows what it would do and why, and does it only when you confirm.']);
assert.deepStrictEqual(tips(stageTrackerSimpleMarkerHtml(issue, ask({ approve: '' }))), ['decide:delegate=The hive shows what it would do and why, and does it only when you confirm.']);
assert.strictEqual(why(ask({ blocked: true, why: 'Waiting for you: create the certificate.' }), issue), 'Why you: Waiting for you: create the certificate.', 'a blocked row that asks says what it waits for on the same line');
for (const quiet of [{ needs_decision: false }, { marker: 'hold', needs_decision: false }, { answer: 'x' }, { why: '' }]) assert.strictEqual(why(ask(quiet)), '', JSON.stringify(quiet));

// "Why you" is drawn only while the row asks, from the same freshly resolved
// state as the pill: once the row does not ask — approved, sent back, back in
// review, merged, moved stage — the line is gone in that same render, and it
// is never carried over from the rule's own answer (a report-mode outcome, an
// ask ahead of readiness whose buttons cannot act yet) or from an earlier
// build of the row (hivecommons/hive#27810).
const resolved = extra => Object.assign({ needs_decision: false, approve: '', send_back: false }, extra);
assert.strictEqual(why(ask()), 'Why you: The reviewer wants your sign-off.', 'an asking row has the line');
for (const done of [
  resolved({ stage: 'Merge queue', fact: '', why: '' }),
  resolved({ answer: 'Approved; the hive carries on.' }),
  resolved({ outcome: { state: 'moving', line: 'The hive re-runs the failed checks.' } }),
  resolved({ outcome: { state: 'asks', line: 'A security flag stands on this pull request: it needs your security sign-off.' } }),
  resolved({ outcome: { state: 'asks', line: 'The hive could not read the reviews; a person must look.' } }),
]) assert.strictEqual(why(ask(done)), '', 'a row without the pill has no "Why you" line: ' + JSON.stringify(done));
// A plain wait is not an ask and keeps its one line without a pill.
assert.strictEqual(why(ask(resolved({ outcome: { state: 'waiting-for-you', line: 'Waiting for you: create the certificate.' } }))), 'Waiting for you: create the certificate.');
`)
}
