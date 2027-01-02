package dashboard

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// boardVerdictConfig is a configuration whose board reads the one verdict.
func boardVerdictConfig(level int) *config.Config {
	cfg := &config.Config{}
	cfg.Decisions.BoardVerdict = config.BoardVerdictEvaluate
	cfg.ACMMLevel = &level
	return cfg
}

// TestBoardVerdictLegacyDefaultChangesNothing: the default answer is the
// legacy one — no verdict is computed, no row field moves.
func TestBoardVerdictLegacyDefaultChangesNothing(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	it := askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.triageWaiting = true })
	why, approve, asked := it.Simple.Why, it.Simple.Approve, it.Simple.NeedsDecision
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict != nil {
		t.Fatalf("a legacy board computed a verdict: %+v", row.Verdict)
	}
	if row.Why != why || row.Approve != approve || row.NeedsDecision != asked {
		t.Fatalf("the legacy answer moved the row: why %q (was %q), approve %q (was %q), asks %v (was %v)",
			row.Why, why, row.Approve, approve, row.NeedsDecision, asked)
	}
}

// TestBoardVerdictEvaluateAnswersTriageRow: the verdict owns the ask, the
// buttons and the words — a triage row asks the evaluator's triage question
// with the evaluator's buttons.
func TestBoardVerdictEvaluateAnswersTriageRow(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	it := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 5,
		Stage: stagelabels.TriageNeeded.Number(), triageWaiting: true,
		Simple: &StageTrackerSimple{Stage: simpleStageOpen}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask == nil || row.Verdict.Ask.Kind != string(askpolicy.AskIssueTriage) {
		t.Fatalf("triage verdict = %+v", row.Verdict)
	}
	if !row.NeedsDecision || row.Approve != decisionActionAcceptTriage {
		t.Fatalf("the row did not take the verdict's ask: %+v", *row)
	}
	if row.Surface == nil || len(row.Surface.Buttons) != 2 ||
		row.Surface.Buttons[0].Verb != askpolicy.VerbApprove || row.Surface.Buttons[1].Verb != askpolicy.VerbClose {
		t.Fatalf("the row did not take the verdict's buttons: %+v", row.Surface)
	}
	if row.Why != askpolicy.ReasonTriage {
		t.Fatalf("the row's words = %q, want the evaluator's triage question", row.Why)
	}
	if row.Outcome == nil || row.Outcome.State != string(askpolicy.StateAsks) || row.Outcome.Ask != string(askpolicy.AskIssueTriage) {
		t.Fatalf("the row's outcome = %+v, want it to agree with the verdict", row.Outcome)
	}
}

// TestBoardVerdictNamesRepositoryACMMCap: a row whose verdict the ACMM cap
// changed says so (#28678): the ask names the level in force for the
// repository, where the verdict's own words stay generic.
func TestBoardVerdictNamesRepositoryACMMCap(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(5)}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{readyPRRow(nil)}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask == nil || row.Verdict.Ask.Kind != string(askpolicy.AskPRHiveMayNotMerge) {
		t.Fatalf("cap verdict = %+v", row.Verdict)
	}
	if want := askpolicy.ReasonPersonMergesAtLevel(5); row.Why != want {
		t.Fatalf("the cap ask = %q, want %q", row.Why, want)
	}
	if !row.Ready || row.Stage != simpleStageMerge {
		t.Fatalf("a capped ready row = stage %q ready %v", row.Stage, row.Ready)
	}
}

// TestBoardVerdictUntrustedOpenerAsk: a ready pull request by an untrusted
// opener at L6 asks exactly the evaluator's untrusted-author question, with
// the evaluator's buttons.
func TestBoardVerdictUntrustedOpenerAsk(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{
		readyPRRow(func(it *StageTrackerItem) { it.hiveAuthored, it.AuthorKind = false, "human" }),
	}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask == nil || row.Verdict.Ask.Kind != string(askpolicy.AskPRUntrustedAuthor) {
		t.Fatalf("untrusted verdict = %+v", row.Verdict)
	}
	if !row.NeedsDecision || row.Why != askpolicy.ReasonUntrusted || !row.Ready {
		t.Fatalf("the row did not take the verdict's ask: %+v", *row)
	}
	if row.Surface == nil || len(row.Surface.Buttons) != 2 ||
		row.Surface.Buttons[0].Verb != askpolicy.VerbApprove || row.Surface.Buttons[1].Verb != askpolicy.VerbDelegate {
		t.Fatalf("the row did not take the verdict's buttons: %+v", row.Surface)
	}
}

// TestBoardVerdictHeldRowKeepsItsColumn: a held row keeps the column the
// build put it in and carries the verdict's hold marker and reason.
func TestBoardVerdictHeldRowKeepsItsColumn(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	it := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 9,
		Labels: []string{"hold"}, Hold: &StageTrackerHold{By: "person", Reason: "waiting for the owner"},
		Simple: &StageTrackerSimple{Stage: simpleStageClaimed}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Hold == nil || row.Verdict.Hold.By != "person" {
		t.Fatalf("hold verdict = %+v", row.Verdict)
	}
	if row.Stage != simpleStageClaimed {
		t.Fatalf("a held row moved columns: %q", row.Stage)
	}
	if row.Marker != simpleMarkerHold || row.Why != "held: waiting for the owner" {
		t.Fatalf("the row did not take the verdict's hold: marker %q why %q", row.Marker, row.Why)
	}
	if row.NeedsDecision {
		t.Fatalf("a held row asks nobody: %+v", *row)
	}
}

// TestBoardVerdictAutomaticRow: a row the verdict does not ask about offers
// no lead button, carries the verdict for the decision endpoint, and keeps
// the presentation the row pipeline settled — the board renders the same row
// in both modes (hivecommons/hive#28657's soak).
func TestBoardVerdictAutomaticRow(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{readyPRRow(nil)}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask != nil {
		t.Fatalf("automatic verdict = %+v", row.Verdict)
	}
	if row.Verdict.Next.Kind != "merge" || !row.Verdict.Ready {
		t.Fatalf("an L6 ready hive pull request = %+v, want the merge step", row.Verdict.Next)
	}
	if row.NeedsDecision || row.Approve != "" {
		t.Fatalf("an automatic row offers no decision: %+v", *row)
	}
	if !row.Ready {
		t.Fatalf("an automatic row carries the verdict's readiness: %+v", *row)
	}
}

// TestBoardVerdictReviewTrackMatchesThePipeline: the rows the row pipeline
// resolves for the review track render identically under evaluate and legacy
// — every row the verdict pass does not ask about and does not hold comes
// out of it exactly as the pipeline built it (hivecommons/hive#28657's
// soak).
func TestBoardVerdictReviewTrackMatchesThePipeline(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	// The shield is the Review column's: a head whose checks run reads CI
	// first (a running check outranks the review), so the security
	// hand-off is pinned on a checked head whose review is counting.
	inReview := consistencyPR(stagelabels.ReviewPending.Number(), "passing", "reviewing")
	inReview.ReviewActivity.PerspectivesDone, inReview.ReviewActivity.PerspectivesTotal = 2, 5
	inReview.ReviewActivity.Perspectives = []StageTrackerPerspective{
		{Name: "correctness", Verdict: "approve"}, {Name: "security", Verdict: reviewVerdictRequiresHuman},
		{Name: "tests", Verdict: "pending"}, {Name: "design", Verdict: "pending"},
	}
	approvedWhileChecksRun := consistencyPR(stagelabels.ReviewPending.Number(), "running", "approved")
	changesRequested := consistencyPR(stagelabels.ReviewPending.Number(), "passing", "changes_requested")
	reviewed := consistencyPR(stagelabels.Reviewed.Number(), "passing", "approved")
	items := []StageTrackerItem{inReview, approvedWhileChecksRun, changesRequested, reviewed}
	resp := consistencyApply(items...)
	if !resp.Items[0].Simple.Security {
		t.Fatal("a security hand-off did not carry the pipeline's security shield")
	}
	want := make([]StageTrackerSimple, len(resp.Items))
	for i := range resp.Items {
		want[i] = *resp.Items[i].Simple
	}
	checked := 0
	stageTrackerVerdictPass(s, &resp)
	securityVerdict := resp.Items[0].Simple.Verdict
	if securityVerdict == nil || securityVerdict.abstained() || securityVerdict.Ask != nil || securityVerdict.Hold != nil {
		t.Fatalf("the security hand-off did not take the no-ask/no-hold path: %+v", securityVerdict)
	}
	for i := range resp.Items {
		before, after := want[i], *resp.Items[i].Simple
		verdict := after.Verdict
		after.Verdict, after.Ready = nil, false
		if verdict != nil && !verdict.abstained() && (verdict.Ask != nil || verdict.Hold != nil) {
			// A row the verdict asks about or holds is the verdict's by
			// design; the ask and hold tests pin those.
			continue
		}
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("row %d: the verdict pass moved a row it does not ask about: got %+v, want %+v",
				resp.Items[i].Number, after, before)
		}
		checked++
	}
	if checked == 0 {
		t.Fatalf("no row was compared")
	}
}

// TestBoardVerdictKeepsReviewTrackProgress: the soak's regression
// (hivecommons/hive#28657): a row the verdict does not ask about and does not
// hold keeps the review track's progress exactly as the row pipeline settled
// it — the perspective counts, the reviewing and passed states, the
// merge-admission captions — so the board renders the review track
// identically under evaluate and legacy.
func TestBoardVerdictKeepsReviewTrackProgress(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	inReview := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 7, hiveAuthored: true,
		Stage: stagelabels.ReviewPending.Number(),
		ReviewActivity: &StageTrackerActivity{State: "running", Perspectives: []StageTrackerPerspective{
			{Name: "correctness", Verdict: "approve"}, {Name: "security", Verdict: "approve"},
			{Name: "tests", Verdict: "pending"}, {Name: "design", Verdict: "pending"}, {Name: "docs", Verdict: "pending"},
		}},
		CIActivity: &StageTrackerActivity{State: "unknown", ChecksTotal: 3, ChecksPassed: 3},
		Simple: &StageTrackerSimple{Stage: simpleStageReview, Fact: "2/5",
			Why:     "the review is running",
			Outcome: &StageTrackerOutcome{State: string(askpolicy.StateMoving), Line: "the reviewer is on it"}}}
	mergeAdmission := readyPRRow(func(it *StageTrackerItem) {
		it.Stage = stagelabels.AwaitingMergeAdmission.Number()
		it.Simple.Stage, it.Simple.Fact = simpleStageMerge, "passed"
		it.Simple.Why = "Review passed; waiting for merge admission"
	})
	checksPending := readyPRRow(func(it *StageTrackerItem) {
		it.Stage = stagelabels.ReviewPending.Number()
		it.CIActivity = &StageTrackerActivity{State: "running", ChecksTotal: 3, ChecksPassed: 1}
		it.Simple.Stage, it.Simple.Fact = simpleStageReview, "1/3"
		it.Simple.Why = "CI is running"
	})
	rows := []StageTrackerItem{inReview, mergeAdmission, checksPending}
	want := make([]StageTrackerSimple, len(rows))
	for i := range rows {
		want[i] = *rows[i].Simple
	}
	stageTrackerVerdictPass(s, &StageTrackerResponse{Items: rows})
	for i, it := range rows {
		before, after := want[i], *it.Simple
		verdict := after.Verdict
		after.Verdict, after.Ready = nil, false
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("%s: the verdict pass moved the row's presentation: got %+v, want %+v",
				it.Simple.Why, after, before)
		}
		if verdict == nil || verdict.Ask != nil {
			t.Fatalf("%s: no automatic verdict carried: %+v", it.Simple.Why, verdict)
		}
		if after.Blocked {
			t.Fatalf("%s: an in-progress review rendered blocked", it.Simple.Why)
		}
	}
	if kind := rows[0].Simple.Verdict.Next.Kind; kind != string(stageengine.ActionHandToWorker) {
		t.Fatalf("an in-review pull request's verdict = %q, want the reviewer hand-off", kind)
	}
	if kind := rows[2].Simple.Verdict.Next.Kind; kind != string(stageengine.ActionWait) || rows[2].Simple.Verdict.Next.WaitFor != "checks" {
		t.Fatalf("a checks-pending pull request's verdict = %+v, want a wait for checks", rows[2].Simple.Verdict.Next)
	}
}

// TestBoardVerdictSettledDisagreementReplacesAsk: a row the pipeline asked
// about but the verdict does not is one of the disagreements the owner
// settled — the ask goes, the verdict's answer words replace it, and a wait
// the row's own progress owes renders as moving, never as blocked.
func TestBoardVerdictSettledDisagreementReplacesAsk(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	asked := readyPRRow(func(it *StageTrackerItem) {
		it.Simple.NeedsDecision, it.Simple.Approve = true, decisionActionApprove
		it.Simple.Why = "an approval is recorded while the row keeps asking"
	})
	waiting := readyPRRow(func(it *StageTrackerItem) {
		it.Simple.NeedsDecision, it.Simple.Approve = true, decisionActionApprove
		it.Simple.Why = "the row keeps asking while its checks run"
		it.CIActivity = &StageTrackerActivity{State: "running", ChecksTotal: 3, ChecksPassed: 1}
	})
	rows := []StageTrackerItem{asked, waiting}
	stageTrackerVerdictPass(s, &StageTrackerResponse{Items: rows})
	for _, it := range rows {
		row := it.Simple
		if row.NeedsDecision || row.Approve != "" {
			t.Fatalf("a settled disagreement still asks: %+v", *row)
		}
		if row.Blocked || row.Marker != "" {
			t.Fatalf("a row the verdict re-answered rendered parked: blocked %v marker %q", row.Blocked, row.Marker)
		}
		if row.Outcome == nil || row.Outcome.State != string(askpolicy.StateMoving) {
			t.Fatalf("the re-answered row's outcome = %+v, want moving", row.Outcome)
		}
		if row.Why == "" {
			t.Fatalf("the re-answered row kept the ask's words: %+v", *row)
		}
	}
}

// TestVerdictWaitIsOutside: the one rule's line between a wait the item's own
// progress owes (moving) and a wait on something outside it (blocked). A
// freeze window and a shared CI incident are waits the hive itself chose:
// the deriver and the deferral lane render both as waits in their own words,
// so the verdict carries them as moving with their reason, never as blocked.
func TestVerdictWaitIsOutside(t *testing.T) {
	wait := func(on string) stageengine.Verdict {
		return stageengine.Verdict{Next: stageengine.EvalAction{Kind: stageengine.ActionWait, WaitFor: on}}
	}
	for _, progress := range []string{"checks", "mergeability", "soak", "merge-queue", "author-ready", "covering-pr", "ci-incident", "freeze", ""} {
		if verdictWaitIsOutside(wait(progress)) {
			t.Fatalf("a wait for %q rendered outside", progress)
		}
		if got := verdictOutcomeState(wait(progress)); got != askpolicy.StateMoving {
			t.Fatalf("a wait for %q = %s, want moving", progress, got)
		}
	}
	for _, outside := range []string{"blocker", "base-ci"} {
		if !verdictWaitIsOutside(wait(outside)) {
			t.Fatalf("a wait for %q did not render outside", outside)
		}
		if got := verdictOutcomeState(wait(outside)); got != askpolicy.StateOutsideWait {
			t.Fatalf("a wait for %q = %s, want waiting-outside", outside, got)
		}
	}
	if got := verdictOutcomeState(wait("person")); got != askpolicy.StateOwnerWait {
		t.Fatalf("a wait for a person = %s, want waiting-for-you", got)
	}
}

// TestBoardVerdictReviewTrackRendersItsProgress: the page draws a
// verdict-carrying review row's progress — the perspective counts, the
// passed state — exactly as a legacy row's, and a verdict wait for the row's
// own checks never renders the row as parked (hivecommons/hive#28657's
// soak: the review track showed "Review · blocked" instead).
func TestBoardVerdictReviewTrackRendersItsProgress(t *testing.T) {
	health, err := os.ReadFile("static-src/js/tracker-health.js")
	if err != nil {
		t.Fatal(err)
	}
	mark, err := os.ReadFile("static-src/js/tracker-work-mark.js")
	if err != nil {
		t.Fatal(err)
	}
	simple, err := os.ReadFile("static-src/js/tracker-row-simple.js")
	if err != nil {
		t.Fatal(err)
	}
	runNodeScript(t, string(health)+"\n"+string(mark)+"\n"+string(simple)+`
const assert = require('assert');
const row = (fact, verdict) => ({ simple: { stage: 'Review', fact, outcome: { state: 'moving', line: 'the reviewer is on it' }, verdict } });
const inReview = row('2/5', { stage: '050-review-pending', next: { kind: 'hand-to-worker', worker: 'reviewer' } });
const checks = row('1/3', { stage: '050-review-pending', next: { kind: 'wait', wait_for: 'checks' } });
const passed = row('passed', { stage: '080-awaiting-merge-admission', ready: true, next: { kind: 'merge' } });
const legacy = (fact) => row(fact, undefined);
const say = (item) => stageTrackerSimpleLabel(item.simple, item, 0, {}).words;
assert.deepStrictEqual(say(inReview), 'Review · 2/5');
assert.deepStrictEqual(say(checks), 'Review · 1/3');
assert.deepStrictEqual(say(passed), 'Review · passed');
// The same words the legacy row draws, verdict or none.
assert.deepStrictEqual(say(inReview), say(legacy('2/5')));
assert.deepStrictEqual(say(passed), say(legacy('passed')));
// A verdict wait for the row's own progress is not a park.
for (const item of [inReview, checks, passed]) {
  assert.strictEqual(stageTrackerParkedWord(item), '', 'a verdict wait for the row\'s own progress is not blocked');
}
`)
}

// TestApproveRefusalReadsTheVerdict: the decision endpoint reads the same
// verdict the page renders — an approval of an item the verdict does not ask
// about is refused with the verdict's reason; one it asks about is not.
func TestApproveRefusalReadsTheVerdict(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	asking := readyPRRow(func(it *StageTrackerItem) {
		it.hiveAuthored, it.AuthorKind, it.Number = false, "human", 8
	})
	items := []StageTrackerItem{readyPRRow(nil), asking}
	stageTrackerVerdictPass(s, &StageTrackerResponse{Items: items})
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.items = items
	s.stageTrackerCacheMu.Unlock()

	if why, refused := s.approveRefusal("acme/repo", 5, "pr"); !refused {
		t.Fatalf("an approval of a row the verdict does not ask about was not refused")
	} else if !strings.Contains(why, "ready to merge") {
		t.Fatalf("the refusal = %q, want the verdict's reason", why)
	}
	if _, refused := s.approveRefusal("acme/repo", 8, "pr"); refused {
		t.Fatalf("an approval of a row the verdict asks about was refused")
	}
	if _, refused := s.delegatedDecideRefusal("acme/repo", 8, "pr"); refused {
		t.Fatalf("\"Let hive decide\" was refused on a row the verdict asks about")
	}
	if why, refused := s.delegatedDecideRefusal("acme/repo", 5, "pr"); !refused || !strings.Contains(why, "ready to merge") {
		t.Fatalf("\"Let hive decide\" on an automatic row = (%q, %v), want the verdict's reason", why, refused)
	}
}

// TestForgeNounWords: the page adds the forge's own noun where the verdict's
// forge-neutral words say "change request"; the neutral noun and an empty
// noun change nothing.
func TestForgeNounWords(t *testing.T) {
	const words = "a change request the label writer refuses"
	if got := forgeNounWords(words, "pull request"); got != "a pull request the label writer refuses" {
		t.Fatalf("github noun = %q", got)
	}
	if got := forgeNounWords(words, "merge request"); got != "a merge request the label writer refuses" {
		t.Fatalf("gitlab noun = %q", got)
	}
	if got := forgeNounWords(words, forge.NeutralChangeRequestNoun); got != words {
		t.Fatalf("the neutral noun rewrote the words: %q", got)
	}
	if got := forgeNounWords(words, ""); got != words {
		t.Fatalf("no noun rewrote the words: %q", got)
	}
}

// TestForgeChangeRequestNoun: each forge's own noun for a change request.
func TestForgeChangeRequestNoun(t *testing.T) {
	cases := map[forge.Kind]string{
		forge.KindGitHub:  "pull request",
		forge.KindGitLab:  "merge request",
		forge.KindGitea:   "pull request",
		forge.KindForgejo: "pull request",
		forge.Kind(""):    forge.NeutralChangeRequestNoun,
	}
	for kind, want := range cases {
		if got := kind.ChangeRequestNoun(); got != want {
			t.Fatalf("%s noun = %q, want %q", kind, got, want)
		}
	}
}

// TestBoardVerdictModeIsTheSetting: an unset or unknown value keeps the
// legacy answer; only `evaluate` turns the verdict on.
func TestBoardVerdictModeIsTheSetting(t *testing.T) {
	cases := map[string]string{
		"":         config.BoardVerdictLegacy,
		"legacy":   config.BoardVerdictLegacy,
		"evaluate": config.BoardVerdictEvaluate,
		"EVALUATE": config.BoardVerdictEvaluate,
		"nonsense": config.BoardVerdictLegacy,
	}
	for set, want := range cases {
		cfg := &config.Config{}
		cfg.Decisions.BoardVerdict = set
		if got := cfg.Decisions.BoardVerdictMode(); got != want {
			t.Fatalf("board_verdict %q = %q, want %q", set, got, want)
		}
	}
}

// TestApproveRefusalAbstainingVerdictFallsBack: a verdict in which the
// evaluator answered nothing is no answer — the approval is judged by the
// legacy row exactly as if the row carried no verdict, the way
// delegatedDecideRefusal already falls through.
func TestApproveRefusalAbstainingVerdictFallsBack(t *testing.T) {
	if !(&StageTrackerVerdict{AbstainReason: "no lane observed the PR"}).abstained() || (&StageTrackerVerdict{Stage: "090-ready"}).abstained() {
		t.Fatalf("abstained() does not read the blanked stage")
	}
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	items := []StageTrackerItem{readyPRRow(nil)}
	stageTrackerVerdictPass(s, &StageTrackerResponse{Items: items})
	answer := func(v *StageTrackerVerdict) (string, bool) {
		row := items[0]
		simple := *row.Simple
		simple.Verdict = v
		row.Simple = &simple
		s.stageTrackerCacheMu.Lock()
		s.stageTrackerCache.items = []StageTrackerItem{row}
		s.stageTrackerCacheMu.Unlock()
		return s.approveRefusal("acme/repo", row.Number, "pr")
	}
	wantWhy, wantRefused := answer(nil)
	if why, refused := answer(&StageTrackerVerdict{AbstainReason: "no lane observed the PR"}); why != wantWhy || refused != wantRefused {
		t.Fatalf("abstaining verdict = (%q, %v), want the legacy answer (%q, %v)", why, refused, wantWhy, wantRefused)
	}
}

func TestBoardVerdictBlockedIssueKeepsItsColumn(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	for _, tc := range []struct {
		stage  stagelabels.Stage
		column string
	}{
		{stagelabels.Excluded, simpleStageOpen},
		{stagelabels.Actionable, simpleStageActionable},
	} {
		t.Run(tc.column, func(t *testing.T) {
			const why = "Waiting for #10 to be done."
			resp := &StageTrackerResponse{Items: []StageTrackerItem{{
				Kind: "issue", Repo: "acme/repo", Number: 9, Stage: tc.stage.Number(),
				Simple: &StageTrackerSimple{Stage: tc.column, Marker: simpleMarkerBlocked, Blocked: true, Fact: simpleFactBlocked, Why: why},
			}}}
			stageTrackerVerdictPass(s, resp)
			row := resp.Items[0].Simple
			if row.Verdict == nil || row.Verdict.Next.WaitFor != "blocker" || row.Verdict.Next.Reason != why {
				t.Fatalf("verdict = %+v, want a wait for the blocker: %s", row.Verdict, why)
			}
			if row.Stage != tc.column || row.Marker != simpleMarkerBlocked || !row.Blocked || row.Fact != simpleFactBlocked || row.Why != why || row.NeedsDecision {
				t.Fatalf("row = %+v, want %s · blocked with its reason and no ask", *row, tc.column)
			}
		})
	}
}

// TestBoardVerdictRidingRowKeepsThePullRequestsAsk: an issue's row that
// speaks for its pull request (stageTrackerRidePR, hivecommons/hive#27991:
// "the issue's row is the one people see") carries the pull request's ask and
// track. The verdict for the issue would re-answer that row from the issue's
// own facts — a covered-by-pr wait — and collapse the ask the row is showing,
// so the row stands as built and the pull request's own row carries its
// verdict (the second soak of 2027-01-01).
func TestBoardVerdictRidingRowKeepsThePullRequestsAsk(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	pr := readyPRRow(func(it *StageTrackerItem) {
		it.hiveAuthored, it.AuthorKind, it.Number = false, "human", 8
		it.Simple.Stage, it.Simple.NeedsDecision, it.Simple.Approve = simpleStageReview, true, decisionActionApprove
		it.Simple.Why = "An outside contributor wrote this; it passed review and CI"
	})
	riding := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 9, WaitingOnPR: true,
		Simple: &StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true,
			Approve: decisionActionApprove, Why: "An outside contributor wrote this; it passed review and CI", PR: 8}}
	want := *riding.Simple
	resp := &StageTrackerResponse{Items: []StageTrackerItem{pr, riding}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[1].Simple
	if row.Verdict != nil {
		t.Fatalf("a row that speaks for its pull request carries the issue's verdict: %+v", row.Verdict)
	}
	if after := *row; after.Verdict != nil || !reflect.DeepEqual(after, want) {
		t.Fatalf("the riding row moved: got %+v, want %+v", after, want)
	}
	if prRow := resp.Items[0].Simple; prRow.Verdict == nil || prRow.Verdict.Ask == nil {
		t.Fatalf("the pull request's own row lost its verdict: %+v", prRow.Verdict)
	}
}

// TestBoardVerdictAskCarriesNoParkAndNoAnswer: the verdict's ask replaces
// whatever the pipeline parked or answered on the row — a pill beside a
// blocked marker, or beside an answer's words and actions, asks two things
// at once, and the row's own grammar never draws them together.
func TestBoardVerdictAskCarriesNoParkAndNoAnswer(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(5)}
	it := readyPRRow(func(it *StageTrackerItem) {
		it.Simple.Stage = simpleStageMerge
		it.Simple.NeedsDecision, it.Simple.Approve = true, decisionActionApprove
		it.Simple.Marker, it.Simple.Blocked = simpleMarkerBlocked, true
		it.Simple.Answer = "only a person may close the shared account"
		it.Simple.Actions = []StageTrackerSimpleAction{{ID: "decide:close", Label: "Close it"}}
		it.Simple.WaitsFor = "sam"
	})
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if !row.NeedsDecision || row.Approve == "" {
		t.Fatalf("the row did not take the verdict's ask: %+v", *row)
	}
	if row.Marker != "" || row.Blocked {
		t.Fatalf("an asked row kept its park: marker %q blocked %v", row.Marker, row.Blocked)
	}
	if row.Answer != "" || len(row.Actions) != 0 || row.WaitsFor != "" {
		t.Fatalf("an asked row kept its answer: %q %+v %q", row.Answer, row.Actions, row.WaitsFor)
	}
}

// TestBoardVerdictAskKeepsThePipelinesColumn: a row the pipeline asked keeps
// the column its own ask grammar settled — triage asks at Open, a held CI run
// at CI — so the board renders the same column in both modes; a row only the
// verdict asks takes the verdict's column.
func TestBoardVerdictAskKeepsThePipelinesColumn(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	askedTriage := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 5,
		Stage: stagelabels.TriageNeeded.Number(), triageWaiting: true,
		Simple: &StageTrackerSimple{Stage: simpleStageOpen, NeedsDecision: true, Approve: decisionActionAcceptTriage}}
	freshTriage := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 6,
		Stage: stagelabels.TriageNeeded.Number(), triageWaiting: true,
		Simple: &StageTrackerSimple{Stage: simpleStageOpen}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{askedTriage, freshTriage}}
	stageTrackerVerdictPass(s, resp)
	if got := resp.Items[0].Simple.Stage; got != simpleStageOpen {
		t.Fatalf("a row the pipeline asked moved columns: %q, want %q", got, simpleStageOpen)
	}
	if got := resp.Items[1].Simple.Stage; got != simpleStageActionable {
		t.Fatalf("a row only the verdict asked kept the pipeline's column: %q, want %q", got, simpleStageActionable)
	}
}

// TestBoardVerdictHiveChosenWaitCarriesItsReason: a wait the hive itself
// chose — a freeze window, a shared CI incident — is motion with its reason,
// never a blocked marker: the deriver pins a frozen row's stage and keeps its
// words, and the deferral lane renders "Waiting on shared CI" as a wait, so
// the verdict re-answers both as moving (the second soak of 2027-01-01).
func TestBoardVerdictHiveChosenWaitCarriesItsReason(t *testing.T) {
	for _, tc := range []struct {
		waitFor, reason string
	}{
		{"freeze", "change freeze: the release window is open until Friday"},
		{"ci-incident", "shared CI incident: the ubuntu runners are down"},
	} {
		t.Run(tc.waitFor, func(t *testing.T) {
			it := readyPRRow(func(it *StageTrackerItem) {
				it.Simple.NeedsDecision, it.Simple.Approve = true, decisionActionApprove
				it.Simple.Stage = simpleStageMerge
			})
			verdict := stageengine.Verdict{
				Stage: stageengine.StageInfo{Stage: stagelabels.ReviewPending},
				Next:  stageengine.EvalAction{Kind: stageengine.ActionWait, WaitFor: tc.waitFor, Reason: tc.reason},
				Row:   stageengine.RowText{Stage: stagelabels.ReviewPending.String(), Fact: tc.waitFor, Why: tc.reason},
			}
			stageTrackerRowFromVerdict(&it, verdict, stageengine.Cap{Level: 6}, "")
			row := it.Simple
			if row.Blocked || row.Marker != "" {
				t.Fatalf("a %s wait rendered parked: blocked %v marker %q", tc.waitFor, row.Blocked, row.Marker)
			}
			if row.Outcome == nil || row.Outcome.State != string(askpolicy.StateMoving) {
				t.Fatalf("a %s wait's outcome = %+v, want moving", tc.waitFor, row.Outcome)
			}
			if row.Why != tc.reason || row.Outcome.Line != tc.reason {
				t.Fatalf("a %s wait lost its reason: why %q line %q, want %q", tc.waitFor, row.Why, row.Outcome.Line, tc.reason)
			}
		})
	}
}
