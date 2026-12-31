package review

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/outputschema"
)

// The live case behind hivecommons/hive#13041: PR #12968, hive-authored,
// parked at stage/085-needs-decision on a swarm requires_human verdict for
// head e653b6d, and a maintainer's `/hive decision` with a three-point code
// change that nothing acted on.
const (
	liveCaseRepo   = "hivecommons/hive"
	liveCaseNumber = 12968
	liveCaseHead   = "e653b6d"
	liveCaseBody   = "/hive decision keep the change but (1) gate it behind the flag, (2) drop the retry loop, (3) add the regression test."
)

func liveCasePR() PullRequest {
	return PullRequest{Repo: liveCaseRepo, Number: liveCaseNumber, Title: "fix: tunnel drain", Author: "kubestellar-hive[bot]", HeadSHA: liveCaseHead, URL: "https://github.com/hivecommons/hive/pull/12968", Lane: "quality", Labels: []string{"stage/085-needs-decision", "author/hive"}}
}

func liveCaseAggregate() Aggregate {
	return Aggregate{
		Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead,
		Verdict: VerdictRequiresHuman, RequiresHuman: true, HiveAuthoredKnown: true, HiveAuthored: true,
		Reasons: []string{"architecture finding is high (threshold high)"},
		Findings: []PerspectiveFinding{{Perspective: PerspectiveCorrectness, Finding: outputschema.Finding{
			Title: "retry loop masks the drain timeout", Severity: outputschema.SeverityHigh, Summary: "The loop retries past the deadline.", ReviewScope: "in-scope",
		}}},
		Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictRequiresHuman},
	}
}

func liveCaseRequest() HumanChangeRequest {
	return HumanChangeRequest{Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead, Source: HumanChangeRequestSourceDecision, SourceID: 4242, Actor: "clubanderson", Body: liveCaseBody, URL: "https://github.com/hivecommons/hive/pull/12968#issuecomment-4242"}
}

func humanRequestOpts() DispatchOptions {
	return DispatchOptions{RequireApproval: true, FanOut: true, ProjectOrg: "hivecommons", Agents: []AgentCapability{reviewer(DefaultFixerAgent)}}
}

func TestHumanChangeRequestsRecordDedupesAndSupersedesHeads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hcr.json")
	store := NewHumanChangeRequests(path)
	first := liveCaseRequest()
	if err := store.Record(first); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(first); err != nil {
		t.Fatal(err)
	}
	if n := store.Len(); n != 1 {
		t.Fatalf("items after duplicate record = %d, want 1", n)
	}
	got, ok := store.For(liveCaseRepo, liveCaseNumber, liveCaseHead)
	if !ok || got.Body != liveCaseBody || got.Actor != "clubanderson" {
		t.Fatalf("For = %+v, %v", got, ok)
	}
	if _, ok := store.For(liveCaseRepo, liveCaseNumber, "newhead"); ok {
		t.Fatal("request matched a head it was not recorded against")
	}

	// A fresh store at the same path sees the persisted entry.
	if _, ok := NewHumanChangeRequests(path).For(liveCaseRepo, liveCaseNumber, liveCaseHead); !ok {
		t.Fatal("persisted request not reloaded")
	}

	// A request on the new head drops the old head's entry.
	second := first
	second.HeadSHA = "newhead"
	second.SourceID = 4343
	if err := store.Record(second); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.For(liveCaseRepo, liveCaseNumber, liveCaseHead); ok {
		t.Fatal("old-head request survived a request on the new head")
	}
	if _, ok := store.For(liveCaseRepo, liveCaseNumber, "newhead"); !ok {
		t.Fatal("new-head request missing")
	}

	if err := store.Record(HumanChangeRequest{Repo: liveCaseRepo}); err == nil {
		t.Fatal("incomplete request accepted")
	}
	var nilStore *HumanChangeRequests
	if _, ok := nilStore.For(liveCaseRepo, 1, "x"); ok {
		t.Fatal("nil store returned a request")
	}
	if HumanChangeRequestFor(nil, liveCaseRepo, 1, "x") != nil {
		t.Fatal("nil store resolved a request")
	}
	if HumanChangeRequestFor(store, liveCaseRepo, liveCaseNumber, "newhead") == nil {
		t.Fatal("HumanChangeRequestFor missed the recorded request")
	}
}

// TestPlanDispatchHumanChangeRequestKicksFixOverRequiresHuman reproduces
// #12968: the swarm said requires_human, the maintainer answered with a code
// change, and the planner must kick the author agent exactly once with that
// answer in the prompt.
func TestPlanDispatchHumanChangeRequestKicksFixOverRequiresHuman(t *testing.T) {
	now := time.Date(2026, 10, 9, 17, 29, 0, 0, time.UTC)
	pr := liveCasePR()
	req := liveCaseRequest()
	pr.HumanChangeRequest = &req
	state := DispatchState{Human: []HumanReviewHold{{Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead, Reason: "reviewer verdict requires_human"}}}
	opts := humanRequestOpts()
	opts.Now = now

	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, state, opts)

	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Kind != "fix" || plan.FixKicks[0].HeadSHA != liveCaseHead {
		t.Fatalf("fix kicks = %+v, want one fix kick for %s", plan.FixKicks, liveCaseHead)
	}
	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("review kicks = %+v, want none on a head the maintainer already answered", plan.ReviewKicks)
	}
	if len(plan.State.Human) != 0 {
		t.Fatalf("human holds = %+v, want the superseded hold cleared", plan.State.Human)
	}
	msg := plan.FixKicks[0].Message
	for _, want := range []string{
		"Maintainer instruction (@clubanderson via /hive decision, https://github.com/hivecommons/hive/pull/12968#issuecomment-4242)",
		"> " + liveCaseBody,
		"retry loop masks the drain timeout",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("fix prompt missing %q:\n%s", want, msg)
		}
	}

	// Second sweep, same head: the pending fix dedupes the kick.
	again := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, plan.State, opts)
	if len(again.FixKicks) != 0 {
		t.Fatalf("second plan fix kicks = %+v, want none", again.FixKicks)
	}
	if len(again.FixExclusions) != 1 || again.FixExclusions[0].Reason != FixDispatchExcludedPending {
		t.Fatalf("second plan exclusions = %+v, want %s", again.FixExclusions, FixDispatchExcludedPending)
	}

	// The agent pushed: the request no longer matches the head, so the new
	// head goes through the normal review path.
	moved := pr
	moved.HeadSHA = "f00dfeed"
	third := PlanDispatch([]PullRequest{moved}, Artifact{}, again.State, opts)
	if len(third.FixKicks) != 0 {
		t.Fatalf("new head fix kicks = %+v, want none", third.FixKicks)
	}
	if len(third.ReviewKicks) == 0 {
		t.Fatal("new head was not re-reviewed")
	}
}

func TestPlanDispatchHumanChangeRequestWithoutSwarmVerdictStillKicks(t *testing.T) {
	pr := liveCasePR()
	req := liveCaseRequest()
	req.Source = HumanChangeRequestSourceReview
	req.URL = ""
	pr.HumanChangeRequest = &req

	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, humanRequestOpts())

	if len(plan.FixKicks) != 1 {
		t.Fatalf("fix kicks = %+v, want one", plan.FixKicks)
	}
	msg := plan.FixKicks[0].Message
	for _, want := range []string{"via changes-requested review)", "> " + liveCaseBody, "maintainer instruction above is the whole scope"} {
		if !strings.Contains(msg, want) {
			t.Errorf("fix prompt missing %q:\n%s", want, msg)
		}
	}
}

func TestPlanDispatchHumanChangeRequestOnHumanPRIsWithheld(t *testing.T) {
	pr := liveCasePR()
	pr.Author = "alice"
	pr.Labels = nil
	req := liveCaseRequest()
	pr.HumanChangeRequest = &req

	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, humanRequestOpts())

	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kicks = %+v, want none on a PR the hive did not open", plan.FixKicks)
	}
	if len(plan.State.Withheld) != 1 {
		t.Fatalf("withheld = %+v, want one entry", plan.State.Withheld)
	}
}

func TestBuildFixPromptQuotesMaintainerInstructionVerbatim(t *testing.T) {
	pr := liveCasePR()
	req := liveCaseRequest()
	req.Body = "line one\n\n- bullet `with code`\nline three"
	pr.HumanChangeRequest = &req

	got := BuildFixPrompt(pr, liveCaseAggregate(), 1, 6)

	want := "> line one\n> \n> - bullet `with code`\n> line three\n"
	if !strings.Contains(got, want) {
		t.Fatalf("prompt does not quote the body verbatim:\n%s", got)
	}
	if !strings.Contains(got, "primary instruction") || !strings.Contains(got, "Aggregated review findings:") {
		t.Fatalf("prompt lacks the instruction framing or the swarm findings:\n%s", got)
	}
}

// TestPlanDispatchPendingFixExpires covers #14604: a pending fix whose head
// never moved is replaced by the next bounded attempt after PendingFixTTL.
func TestPlanDispatchPendingFixExpires(t *testing.T) {
	dispatched := time.Date(2026, 10, 9, 17, 29, 0, 0, time.UTC)
	pr := liveCasePR()
	req := liveCaseRequest()
	pr.HumanChangeRequest = &req
	opts := humanRequestOpts()
	for _, tc := range []struct {
		name      string
		age       time.Duration
		ttl       time.Duration
		attempts  int
		wantKicks int
		wantExcl  string
	}{
		{name: "fresh", age: time.Hour, attempts: 1, wantExcl: FixDispatchExcludedPending},
		{name: "expired", age: 3 * time.Hour, attempts: 1, wantKicks: 1},
		{name: "custom ttl", age: 10 * time.Minute, ttl: 5 * time.Minute, attempts: 1, wantKicks: 1},
		{name: "expiry disabled", age: 48 * time.Hour, ttl: -1, attempts: 1, wantExcl: FixDispatchExcludedPending},
		{name: "expired at cap", age: 3 * time.Hour, attempts: escalation.MaxReEngagements, wantExcl: FixDispatchExcludedAttemptsExhausted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := opts
			o.Now = dispatched.Add(tc.age)
			o.PendingFixTTL = tc.ttl
			state := DispatchState{Fixes: []PendingFix{{Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead, Agent: "scanner", Attempts: tc.attempts, Dispatched: dispatched}}}
			plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, state, o)
			if len(plan.FixKicks) != tc.wantKicks {
				t.Fatalf("fix kicks = %+v, want %d", plan.FixKicks, tc.wantKicks)
			}
			if tc.wantExcl != "" && (len(plan.FixExclusions) != 1 || plan.FixExclusions[0].Reason != tc.wantExcl) {
				t.Fatalf("exclusions = %+v, want %s", plan.FixExclusions, tc.wantExcl)
			}
			if tc.wantKicks == 1 && plan.State.Fixes[len(plan.State.Fixes)-1].Attempts != tc.attempts+1 {
				t.Fatalf("pending fixes = %+v, want attempts %d", plan.State.Fixes, tc.attempts+1)
			}
		})
	}
}

// hivecommons/hive#23538: a direction recorded on a head whose fix budget is
// spent earns that head one fix carrying the direction, and only one: once
// the granted fix is kicked the head reads exhausted again.
func TestPlanDispatchDirectionAfterExhaustionGrantsOneFix(t *testing.T) {
	lastFix := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	exhausted := DispatchState{FixAttempts: []FixAttempt{{Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead, Agent: "scanner", Attempts: escalation.MaxReEngagements, Dispatched: lastFix}}}
	pr := liveCasePR()
	req := liveCaseRequest()
	req.Source, req.SourceID = HumanChangeRequestSourceDecision, 0
	req.Body = "drop the retry loop and keep the timeout"
	req.RecordedAt = lastFix.Add(2 * time.Hour)
	pr.HumanChangeRequest = &req
	opts := humanRequestOpts()
	opts.Now = req.RecordedAt.Add(time.Minute)

	if got := FixDispatchStatusFor(exhausted, liveCaseRepo, liveCaseNumber, liveCaseHead); !got.Exhausted() || !DirectionGrantOpen(req, liveCaseHead, got.LastDispatched) {
		t.Fatalf("status = %+v, want exhausted with the direction's grant open", got)
	}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, exhausted, opts)
	if len(plan.FixKicks) != 1 || !strings.Contains(plan.FixKicks[0].Message, req.Body) {
		t.Fatalf("fix kicks = %+v exclusions = %+v, want one kick quoting the direction", plan.FixKicks, plan.FixExclusions)
	}
	for _, e := range plan.FixExclusions {
		if e.Reason == FixDispatchExcludedAttemptsExhausted {
			t.Fatalf("direction still excluded as exhausted: %+v", plan.FixExclusions)
		}
	}

	// The granted fix was delivered and its time ran out with the head
	// unchanged: the grant is spent, so the head is exhausted again.
	spent := exhausted
	spent.FixAttempts = append(append([]FixAttempt(nil), exhausted.FixAttempts...), FixAttempt{Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead, Agent: "scanner", Attempts: escalation.MaxReEngagements + 1, Dispatched: opts.Now})
	if DirectionGrantOpen(req, liveCaseHead, FixDispatchStatusFor(spent, liveCaseRepo, liveCaseNumber, liveCaseHead).LastDispatched) {
		t.Fatal("grant still open after the granted fix was kicked")
	}
	again := opts
	again.Now = opts.Now.Add(4 * time.Hour)
	plan = PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, spent, again)
	if len(plan.FixKicks) != 0 || len(plan.FixExclusions) != 1 || plan.FixExclusions[0].Reason != FixDispatchExcludedAttemptsExhausted {
		t.Fatalf("after the grant: kicks = %+v exclusions = %+v, want exhausted", plan.FixKicks, plan.FixExclusions)
	}

	// A direction recorded before the fixer gave up earns nothing.
	early := req
	early.RecordedAt = lastFix.Add(-time.Hour)
	pr.HumanChangeRequest = &early
	plan = PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, exhausted, opts)
	if len(plan.FixKicks) != 0 {
		t.Fatalf("a direction older than the last fix kicked one: %+v", plan.FixKicks)
	}
}

// hivecommons/hive#14679: a bare `/hive decision approve` is recorded against
// the head so the lanes stop asking for a decision, but it is not a change
// request — the planner must not kick a fix whose instruction is "approve".
func TestHumanChangeRequestApprovalKindIsNotAFixRequest(t *testing.T) {
	store := NewHumanChangeRequests(filepath.Join(t.TempDir(), HumanChangeRequestsFile))
	approve := liveCaseRequest()
	approve.Body, approve.Kind = "approve", HumanChangeRequestKindApprove
	approve.RecordedAt = time.Date(2026, 10, 27, 18, 35, 0, 0, time.UTC)
	if err := store.Record(approve); err != nil {
		t.Fatal(err)
	}
	if got := HumanChangeRequestFor(store, liveCaseRepo, liveCaseNumber, liveCaseHead); got != nil {
		t.Fatalf("HumanChangeRequestFor returned an approval: %+v", got)
	}
	if got := HumanApprovalFor(store, liveCaseRepo, liveCaseNumber, liveCaseHead); got == nil || !got.IsApproval() || got.Actor != "clubanderson" {
		t.Fatalf("HumanApprovalFor = %+v", got)
	}
	if got := HumanApprovalFor(store, liveCaseRepo, liveCaseNumber, "0ther"); got != nil {
		t.Fatalf("approval leaked to another head: %+v", got)
	}
	pr := liveCasePR()
	pr.HumanChangeRequest = HumanChangeRequestFor(store, pr.Repo, pr.Number, pr.HeadSHA)
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, humanRequestOpts())
	if len(plan.FixKicks) != 0 {
		t.Fatalf("a bare approval kicked a fix: %+v", plan.FixKicks)
	}

	// A later instruction on the same head supersedes the approval, and the
	// record survives a reload with its kind.
	changes := liveCaseRequest()
	changes.SourceID, changes.RecordedAt = 4343, approve.RecordedAt.Add(time.Minute)
	if err := store.Record(changes); err != nil {
		t.Fatal(err)
	}
	reloaded := NewHumanChangeRequests(store.path)
	if got := HumanChangeRequestFor(reloaded, liveCaseRepo, liveCaseNumber, liveCaseHead); got == nil || got.SourceID != 4343 || !strings.Contains(got.Body, "gate it behind the flag") {
		t.Fatalf("reloaded request = %+v", got)
	}
	if got := HumanApprovalFor(reloaded, liveCaseRepo, liveCaseNumber, liveCaseHead); got != nil {
		t.Fatalf("superseded approval still standing: %+v", got)
	}
}

// A ledger written before the Delegated field existed loads every record as
// a person's own decision, and a delegated record survives a reload marked.
func TestHumanChangeRequestDelegatedFieldIsBackwardCompatible(t *testing.T) {
	path := filepath.Join(t.TempDir(), HumanChangeRequestsFile)
	old := `[{"repo":"hivecommons/hive","number":12968,"head_sha":"e653b6d","source":"decision","source_id":0,"actor":"clubanderson","body":"update the PR body","recorded_at":"2026-10-27T18:30:00Z"}]`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewHumanChangeRequests(path)
	got, ok := store.For(liveCaseRepo, liveCaseNumber, liveCaseHead)
	if !ok || got.Delegated || got.Body != "update the PR body" {
		t.Fatalf("old record = %+v ok=%v, want a person's decision", got, ok)
	}
	delegated := liveCaseRequest()
	delegated.SourceID, delegated.Delegated = 0, true
	delegated.RecordedAt = time.Date(2026, 10, 27, 19, 0, 0, 0, time.UTC)
	if err := store.Record(delegated); err != nil {
		t.Fatal(err)
	}
	if got, ok := NewHumanChangeRequests(path).For(liveCaseRepo, liveCaseNumber, liveCaseHead); !ok || !got.Delegated {
		t.Fatalf("reloaded delegated record = %+v ok=%v", got, ok)
	}
}

// The fix kick carries every line of the decision, not just the first:
// the numbered instructions under `/hive decision approve` on hive#14628
// are the whole scope of the fix (hivecommons/hive#14679).
func TestHumanChangeRequestPromptSectionCarriesEveryDecisionLine(t *testing.T) {
	req := liveCaseRequest()
	req.Source, req.Body = HumanChangeRequestSourceDecision, "approve\n1. Change `Closes #14605` to `Refs #14605`.\n2. Keep #14605 open.\n3. Merge on green."
	got := humanChangeRequestPromptSection(req)
	for _, want := range []string{"> approve\n", "> 1. Change `Closes #14605` to `Refs #14605`.\n", "> 2. Keep #14605 open.\n", "> 3. Merge on green.\n", "via /hive decision"} {
		if !strings.Contains(got, want) {
			t.Fatalf("prompt section missing %q:\n%s", want, got)
		}
	}
	if req.Directive() != DecisionDirectiveChanges {
		t.Fatalf("directive = %q", req.Directive())
	}
	if _, ok := DecisionAnswerFor(nil, liveCaseRepo, liveCaseNumber, liveCaseHead); ok {
		t.Fatal("nil store answered")
	}
	store := NewHumanChangeRequests("")
	if err := store.Record(req); err != nil {
		t.Fatal(err)
	}
	if got, ok := DecisionAnswerFor(store, liveCaseRepo, liveCaseNumber, liveCaseHead); !ok || got.Actor != req.Actor || got.Directive() != DecisionDirectiveChanges {
		t.Fatalf("DecisionAnswerFor = %+v ok=%v", got, ok)
	}
	if _, ok := DecisionAnswerFor(store, liveCaseRepo, liveCaseNumber, "0ther"); ok {
		t.Fatal("answer leaked onto another head")
	}
}

// Danathar/dns-failover#155: on a hive without review.require_approval the
// planner returned before reading any answer, so a `/hive decision
// <instruction>` moved the PR to 070-fixing and no agent was told. With
// AnsweredHeadsOnly the answered head gets its fix kick exactly as the full
// planner would give it, nothing else is planned, and every other PR's state
// is left as loaded.
func TestPlanDispatchAnsweredHeadsOnlyWhileReviewIsOff(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 33, 0, 0, time.UTC)
	answered := liveCasePR()
	req := liveCaseRequest()
	answered.HumanChangeRequest = &req
	unanswered := liveCasePR()
	unanswered.Number, unanswered.HeadSHA = liveCaseNumber+1, "0ther"
	other := PendingReview{Repo: liveCaseRepo, Number: 9001, HeadSHA: "abc", Perspective: PerspectiveSecurity, Agent: DefaultFixerAgent, Dispatched: now.Add(-time.Hour)}
	otherHold := HumanReviewHold{Repo: liveCaseRepo, Number: 9002, HeadSHA: "def", Reason: "review fix cap reached (6/6)"}
	state := DispatchState{
		Pending: []PendingReview{other},
		Human:   []HumanReviewHold{otherHold, {Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead, Reason: "reviewer verdict requires_human"}},
	}
	for _, off := range []DispatchOptions{{RequireApproval: false, FanOut: true}, {RequireApproval: true, FanOut: false}} {
		opts := humanRequestOpts()
		opts.RequireApproval, opts.FanOut, opts.Now = off.RequireApproval, off.FanOut, now

		// Without the mode nothing is planned (the old behaviour).
		if plan := PlanDispatch([]PullRequest{answered, unanswered}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, state, opts); len(plan.FixKicks)+len(plan.ReviewKicks) != 0 {
			t.Fatalf("require_approval=%t fan_out=%t without AnsweredHeadsOnly planned %+v", off.RequireApproval, off.FanOut, plan)
		}

		opts.AnsweredHeadsOnly = true
		plan := PlanDispatch([]PullRequest{answered, unanswered}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, state, opts)
		if len(plan.FixKicks) != 1 || plan.FixKicks[0].Number != liveCaseNumber || plan.FixKicks[0].HeadSHA != liveCaseHead || !strings.Contains(plan.FixKicks[0].Message, "> "+liveCaseBody) {
			t.Fatalf("fix kicks = %+v, want one for the answered head quoting the instruction", plan.FixKicks)
		}
		if len(plan.ReviewKicks) != 0 {
			t.Fatalf("review kicks = %+v, want none while review dispatch is off", plan.ReviewKicks)
		}
		if len(plan.State.Pending) != 1 || !reflect.DeepEqual(plan.State.Pending[0], other) {
			t.Fatalf("pending = %+v, want the other PR's row untouched", plan.State.Pending)
		}
		if len(plan.State.Human) != 1 || plan.State.Human[0] != otherHold {
			t.Fatalf("human holds = %+v, want only the answered head's hold cleared", plan.State.Human)
		}
		if !plan.State.GeneratedAt.Equal(now) {
			t.Fatalf("generated at = %v, want the state stamped so it is persisted", plan.State.GeneratedAt)
		}

		// Next cycle: one kick per head.
		again := PlanDispatch([]PullRequest{answered}, Artifact{Items: []Aggregate{liveCaseAggregate()}}, plan.State, opts)
		if len(again.FixKicks) != 0 || len(again.FixExclusions) != 1 || again.FixExclusions[0].Reason != FixDispatchExcludedPending {
			t.Fatalf("second cycle = kicks %+v exclusions %+v, want the pending fix to dedupe", again.FixKicks, again.FixExclusions)
		}

		// Nothing answered: nothing stamped, so an idle cycle writes nothing.
		idle := PlanDispatch([]PullRequest{unanswered}, Artifact{}, state, opts)
		if !idle.State.GeneratedAt.IsZero() || len(idle.FixKicks) != 0 {
			t.Fatalf("idle plan = %+v, want nothing planned or stamped", idle)
		}
	}
}

// With review dispatch on, AnsweredHeadsOnly changes nothing.
func TestPlanDispatchAnsweredHeadsOnlyIgnoredWhileReviewIsOn(t *testing.T) {
	pr := liveCasePR()
	moved := pr
	moved.Number, moved.HeadSHA = liveCaseNumber+1, "f00dfeed"
	opts := humanRequestOpts()
	opts.AnsweredHeadsOnly = true
	if plan := PlanDispatch([]PullRequest{moved}, Artifact{}, DispatchState{}, opts); len(plan.ReviewKicks) == 0 {
		t.Fatal("an unreviewed head was not reviewed with review dispatch on")
	}
}

// The observer is notified after a record is stored, so a listener can count
// a maintainer's answer as it lands (hivecommons/hive#28820); a record that
// fails to persist notifies nobody.
func TestHumanChangeRequestsObserver(t *testing.T) {
	store := NewHumanChangeRequests(filepath.Join(t.TempDir(), "hcr.json"))
	var seen []HumanChangeRequest
	store.SetObserver(func(req HumanChangeRequest) { seen = append(seen, req) })
	req := liveCaseRequest()
	req.RecordedAt = time.Now().UTC()
	if err := store.Record(req); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].SourceID != req.SourceID || seen[0].Actor != req.Actor {
		t.Fatalf("observer saw %+v", seen)
	}
	store.SetObserver(nil)
	if err := store.Record(req); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatalf("a removed observer was still notified: %+v", seen)
	}
}
