package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// answeredEnv is an ownership env whose decision ledger holds reqs.
func answeredEnv(t *testing.T, verdicts []review.Aggregate, dispatch review.DispatchState, reqs ...review.HumanChangeRequest) ownershipEnv {
	t.Helper()
	store := review.NewHumanChangeRequests("")
	for _, r := range reqs {
		if err := store.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	env := ownershipEnv11565(6)
	env.reviewVerdicts = verdicts
	env.reviewSwarm.dispatch = dispatch
	env.reviewSwarm.answer = func(repo string, number int, head string) (review.HumanChangeRequest, bool) {
		return review.DecisionAnswerFor(store, repo, number, head)
	}
	return env
}

func decisionAnswer(pr github.PullRequest, head, kind string, at time.Time) review.HumanChangeRequest {
	return review.HumanChangeRequest{Repo: pr.Repo, Number: pr.Number, HeadSHA: head, Source: review.HumanChangeRequestSourceDecision,
		SourceID: 6657994532, Actor: "Danathar", Body: "Fix the symlink case before merge.", Kind: kind, RecordedAt: at}
}

// Danathar/dns-failover#155: the swarm returned requires_human on 8bb4580,
// the owner answered `/hive decision <instruction>` and the hive moved the PR
// to 070-fixing, yet the row stayed "Hive's review needs a human decision".
// An answered head waits on the hive until a new head or a new question.
func TestAnsweredRequiresHumanLeavesYourTurn(t *testing.T) {
	pr := withHead12329(hivePR11565("stage/070-fixing"), "head-2")
	asked := verdict12377(pr, "head-2", review.VerdictRequiresHuman) // recorded now-2h
	answered := ownershipNow11565.Add(-time.Hour)
	fixCap := dispatchHold12377(pr, "head-2", "review fix cap reached (6/6)")
	rejected := verdict12377(pr, "head-2", review.VerdictReject)
	capped := verdict12377(pr, "head-2", review.VerdictChangesRequested)
	capped.FixAttempts, capped.MaxFixAttempts = 3, 3
	askedAgain := verdict12377(pr, "head-2", review.VerdictRequiresHuman)
	askedAgain.RecordedAt = ownershipNow11565.Add(-30 * time.Minute)

	for _, tc := range []struct {
		name     string
		verdicts []review.Aggregate
		dispatch review.DispatchState
		reqs     []review.HumanChangeRequest
		owner    bool   // the PR's author holds the owner role
		code     string // "" = waiting on the hive
		waiting  string // a waiting-elsewhere code (never your turn)
	}{
		{name: "instruction on the current head", verdicts: []review.Aggregate{asked},
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, answered)}},
		{name: "a changes-requested review answers it too", verdicts: []review.Aggregate{asked},
			reqs: []review.HumanChangeRequest{func() review.HumanChangeRequest {
				r := decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, answered)
				r.Source = review.HumanChangeRequestSourceReview
				return r
			}()}},
		{name: "a rejected head answered", verdicts: []review.Aggregate{rejected},
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, answered)}},
		{name: "no answer", verdicts: []review.Aggregate{asked}, code: OwnershipReasonReviewRequiresHuman},
		{name: "answer on another head", verdicts: []review.Aggregate{asked},
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-1", review.HumanChangeRequestKindChanges, answered)}, code: OwnershipReasonReviewRequiresHuman},
		{name: "a bare approval is left to the release rules", verdicts: []review.Aggregate{asked},
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-2", review.HumanChangeRequestKindApprove, answered)}, code: OwnershipReasonReviewRequiresHuman},
		{name: "an owner-authored bare approval waits on a second account", verdicts: []review.Aggregate{asked}, owner: true,
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-2", review.HumanChangeRequestKindApprove, answered)}, waiting: OwnershipReasonReviewSecondApprover},
		{name: "the swarm asked again after the answer", verdicts: []review.Aggregate{askedAgain},
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, answered)}, code: OwnershipReasonReviewRequiresHuman},
		{name: "a dispatcher hold is still the owner's", verdicts: []review.Aggregate{asked}, dispatch: fixCap,
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, answered)}, code: OwnershipReasonReviewDispatchHold},
		{name: "the loop cap is still the owner's", verdicts: []review.Aggregate{capped},
			reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, answered)}, code: OwnershipReasonReviewLoopCap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := answeredEnv(t, tc.verdicts, tc.dispatch, tc.reqs...)
			row := pr
			if tc.owner {
				// The owner authored this PR: GitHub refuses their own Approve
				// review on it, so the answer cannot lift the hold.
				row.Author = "Danathar"
				env.isOwner = func(login string) bool { return login == "Danathar" }
			}
			got := decidePROwnership(row, false, env)
			if tc.waiting != "" {
				if got.YourTurn || !got.WaitingElsewhere || got.ReasonCode != tc.waiting {
					t.Fatalf("got %+v, want waiting elsewhere %s", got, tc.waiting)
				}
				return
			}
			if tc.code != "" {
				checkOwnership11565(t, got, want11565{OwnershipVerbReview, tc.code})
				return
			}
			if got.YourTurn || !got.WaitingElsewhere || !strings.Contains(got.Reason, "@Danathar answered Hive's review on this head") || !strings.Contains(got.Reason, "the hive is fixing it") {
				t.Fatalf("got %+v, want waiting on the hive's fix", got)
			}
		})
	}
}

// Snapshot rows can carry the bare repository name ("dns-failover" in
// /api/overview/prs.json); the ledger records owner/repo. The env built from
// configuration reads it under the project org.
func TestAnsweredReviewHoldLookupUsesProjectOrg(t *testing.T) {
	store := review.NewHumanChangeRequests("")
	pr := github.PullRequest{Repo: "Danathar/dns-failover", Number: 155}
	if err := store.Record(decisionAnswer(pr, "8bb4580", review.HumanChangeRequestKindChanges, ownershipNow11565)); err != nil {
		t.Fatal(err)
	}
	prev := ownershipDecisionAnswers
	ownershipDecisionAnswers = func() review.HumanChangeRequestStore { return store }
	t.Cleanup(func() { ownershipDecisionAnswers = prev })

	cfg := &config.Config{}
	cfg.Project.Org = "Danathar"
	env := newOwnershipEnv(cfg, nil, "", ownershipNow11565, nil)
	for _, repo := range []string{"dns-failover", "Danathar/dns-failover"} {
		if _, ok := env.reviewSwarm.answer(repo, 155, "8bb4580"); !ok {
			t.Fatalf("answer for %q not found", repo)
		}
	}
	if _, ok := env.reviewSwarm.answer("dns-failover", 155, "other-head"); ok {
		t.Fatal("an answer on another head must not count")
	}
}

// projectbluefin/testsuite#1037: the decision answered the review on
// 9c0ec3d for the hive's fixer, and the row read "the hive is fixing it" for
// days while every push was refused. An answer the hive cannot carry out on
// its branch stays with the person who gave it, with the reason.
func TestAnsweredReviewOnUnpushableAdoptedBranchStaysYourTurn(t *testing.T) {
	pr := withHead12329(hivePR11565("stage/074-adopted-by-hive"), "head-2")
	asked := verdict12377(pr, "head-2", review.VerdictRequiresHuman)
	answer := decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, ownershipNow11565.Add(-time.Hour))
	for _, tc := range []struct {
		name    string
		refusal string
	}{
		{name: "pushable: waits on the hive"},
		{name: "fork-rehome-refused: your turn", refusal: "the hive recorded that it cannot finish this fork PR on the fork's own branch (fork-rehome-refused)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := answeredEnv(t, []review.Aggregate{asked}, review.DispatchState{}, answer)
			env.adoptedPushRefused = func(github.PullRequest) string { return tc.refusal }
			got := decidePROwnership(pr, false, env)
			if tc.refusal == "" {
				if got.YourTurn || !strings.Contains(got.Reason, "the hive is fixing it") {
					t.Fatalf("got %+v, want waiting on the hive", got)
				}
				return
			}
			checkOwnership11565(t, got, want11565{OwnershipVerbDecide, OwnershipReasonAdoptedPushRefused})
			if strings.Contains(got.Reason, "the hive is fixing it") || !strings.Contains(got.Reason, "fork-rehome-refused") || !strings.Contains(got.Reason, "@Danathar answered") {
				t.Fatalf("reason %q", got.Reason)
			}
		})
	}
}

// A `/hive decision approve` comment recorded on the head answers the
// review's question, but the board lifts the hold only by the release rules
// (#12962), which do not read the comment. When an owner answers on their own
// PR the row waits on the second trusted account whose Approve lifts the
// hold; on anybody else's PR the person who answered can also leave that
// Approve, so the row keeps their turn and names the recorded answer.
func TestRecordedDecisionApprovalNamedOnTheReviewHold(t *testing.T) {
	pr := withHead12329(hivePR11565("stage/070-fixing"), "head-2")
	asked := verdict12377(pr, "head-2", review.VerdictRequiresHuman) // recorded now-2h
	askedAgain := verdict12377(pr, "head-2", review.VerdictRequiresHuman)
	askedAgain.RecordedAt = ownershipNow11565.Add(-30 * time.Minute)
	approval := decisionAnswer(pr, "head-2", review.HumanChangeRequestKindApprove, ownershipNow11565.Add(-time.Hour))
	reviewApproval := approval
	reviewApproval.Source = review.HumanChangeRequestSourceReview
	// An answered hold old enough to outlive reviewSecondApproverWaitWindow:
	// the verdict asked four days ago and the approval landed an hour later.
	askedLongAgo := verdict12377(pr, "head-2", review.VerdictRequiresHuman)
	askedLongAgo.RecordedAt = ownershipNow11565.Add(-4 * 24 * time.Hour)
	lapsedApproval := decisionAnswer(pr, "head-2", review.HumanChangeRequestKindApprove, ownershipNow11565.Add(-4*24*time.Hour+time.Hour))
	withinApproval := decisionAnswer(pr, "head-2", review.HumanChangeRequestKindApprove, ownershipNow11565.Add(-2*24*time.Hour))

	for _, tc := range []struct {
		name     string
		verdicts []review.Aggregate
		reqs     []review.HumanChangeRequest
		owner    bool // the owner who answered also authored the PR
		other    bool // another owner authored the PR
		waiting  bool // a second-approver wait rather than the owner's turn
		lapsed   bool // the bounded wait returned the row to a person
		named    bool // the reason names the recorded approval
	}{
		{name: "approval recorded after the question", verdicts: []review.Aggregate{asked}, reqs: []review.HumanChangeRequest{approval}, named: true},
		{name: "no answer", verdicts: []review.Aggregate{asked}},
		{name: "approval recorded on the owner's own head", verdicts: []review.Aggregate{asked}, reqs: []review.HumanChangeRequest{approval}, owner: true, waiting: true},
		{name: "somebody else's approval on an owner's head: they can approve it themselves", verdicts: []review.Aggregate{asked}, reqs: []review.HumanChangeRequest{approval}, other: true, named: true},
		{name: "no answer on the owner's own head", verdicts: []review.Aggregate{asked}, owner: true},
		{name: "the swarm asked again after the approval", verdicts: []review.Aggregate{askedAgain}, reqs: []review.HumanChangeRequest{approval}, owner: true},
		{name: "a review-backed approval is left to the release ledger", verdicts: []review.Aggregate{asked}, reqs: []review.HumanChangeRequest{reviewApproval}},
		{name: "approval on another head of the owner's own PR", verdicts: []review.Aggregate{asked}, reqs: []review.HumanChangeRequest{decisionAnswer(pr, "head-1", review.HumanChangeRequestKindApprove, ownershipNow11565.Add(-time.Hour))}, owner: true},
		{name: "an owner's approval inside the wait window still waits", verdicts: []review.Aggregate{askedLongAgo}, reqs: []review.HumanChangeRequest{withinApproval}, owner: true, waiting: true},
		{name: "an owner's approval past the wait window returns to a person", verdicts: []review.Aggregate{askedLongAgo}, reqs: []review.HumanChangeRequest{lapsedApproval}, owner: true, lapsed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := answeredEnv(t, tc.verdicts, review.DispatchState{}, tc.reqs...)
			env.isOwner = func(login string) bool { return login == "Danathar" || login == "queen" }
			row := pr
			if tc.owner {
				// The owner authored this PR: GitHub refuses their own Approve
				// review on it, so the recorded answer cannot lift the hold.
				row.Author = "Danathar"
			}
			if tc.other {
				row.Author = "queen"
			}
			got := decidePROwnership(row, false, env)
			// An answered owner-authored wait that outlives
			// reviewSecondApproverWaitWindow comes back to a person's turn,
			// naming the second account to bring.
			if tc.lapsed {
				checkOwnership11565(t, got, want11565{OwnershipVerbReview, OwnershipReasonReviewRequiresHuman})
				if got.WaitingElsewhere || !strings.Contains(got.Reason, "@Danathar's decision is recorded on this head") || !strings.Contains(got.Reason, "ask one to leave a GitHub Approve review") {
					t.Fatalf("reason %q does not return the lapsed wait to a person", got.Reason)
				}
				return
			}
			// The owner-authored row waits on a second trusted account's
			// approval instead of re-parking the decision as a person's to
			// make; anybody else's keeps the owner's turn.
			if tc.waiting {
				if got.YourTurn || !got.WaitingElsewhere || got.ReasonCode != OwnershipReasonReviewSecondApprover {
					t.Fatalf("got %+v, want waiting elsewhere %s", got, OwnershipReasonReviewSecondApprover)
				}
				if !strings.Contains(got.Reason, "Waiting on a second trusted account") || !strings.Contains(got.Reason, "@Danathar's decision is recorded on this head") {
					t.Fatalf("reason %q does not name the recorded approval and second account", got.Reason)
				}
				return
			}
			checkOwnership11565(t, got, want11565{OwnershipVerbReview, OwnershipReasonReviewRequiresHuman})
			if named := strings.Contains(got.Reason, "@Danathar's /hive decision approve on this head is recorded"); named != tc.named {
				t.Fatalf("reason %q names the recorded approval = %v, want %v", got.Reason, named, tc.named)
			}
		})
	}
}

// The bounded second-approver wait must never lapse without a clock and a
// recorded time: it would claim a person's turn nobody asked for. The
// comment time stands in for the record time when the ledger left it empty.
func TestSecondApproverWaitLapsedNeedsAClockAndATime(t *testing.T) {
	env := ownershipEnv11565(6)
	old := review.HumanChangeRequest{RecordedAt: ownershipNow11565.Add(-4 * 24 * time.Hour)}
	if !env.secondApproverWaitLapsed(old) {
		t.Fatal("an answer older than the wait window must lapse")
	}
	env.now = time.Time{}
	if env.secondApproverWaitLapsed(old) {
		t.Fatal("a missing clock must not lapse the wait")
	}
	env.now = ownershipNow11565
	edge := ownershipNow11565.Add(-reviewSecondApproverWaitWindow)
	if !env.secondApproverWaitLapsed(review.HumanChangeRequest{RecordedAt: edge}) || env.secondApproverWaitLapsed(review.HumanChangeRequest{RecordedAt: edge.Add(time.Second)}) {
		t.Fatal("the wait must lapse exactly at the window, not before")
	}
	if env.secondApproverWaitLapsed(review.HumanChangeRequest{}) {
		t.Fatal("an untimed answer must not lapse the wait")
	}
	if !env.secondApproverWaitLapsed(review.HumanChangeRequest{CommentedAt: ownershipNow11565.Add(-4 * 24 * time.Hour)}) {
		t.Fatal("the comment time must stand in for a missing record time")
	}
	if r := secondApproverLapsedReason(review.HumanChangeRequest{}); !strings.Contains(r, "Your decision is recorded on this head") {
		t.Fatalf("reason %q does not name an anonymous answer", r)
	}
}

// projectbluefin/common#1855: the fix cycle cap made the head's verdict
// requires_human (fixer-exhausted:6), and a maintainer's changes-requested
// review on that head read "the hive is fixing it" for hours while no fix
// kick was ever sent. An answer the fixer will not be kicked for stays with
// the owner, with the ways out.
func TestAnsweredReviewOnFixCapHeadStaysYourTurn(t *testing.T) {
	pr := withHead12329(hivePR11565("stage/085-needs-decision"), "head-2")
	answered := ownershipNow11565.Add(-time.Hour)
	review6 := decisionAnswer(pr, "head-2", review.HumanChangeRequestKindChanges, answered)
	review6.Source = review.HumanChangeRequestSourceReview
	byCount := verdict12377(pr, "head-2", review.VerdictRequiresHuman)
	byCount.FixAttempts, byCount.MaxFixAttempts = 6, 6
	byReason := verdict12377(pr, "head-2", review.VerdictRequiresHuman)
	byReason.Reasons = []string{"fix cycle cap reached (6/6)"}

	for _, tc := range []struct {
		name    string
		verdict review.Aggregate
	}{
		{name: "attempts at the cap", verdict: byCount},
		{name: "cap named in the verdict reasons", verdict: byReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePROwnership(pr, false, answeredEnv(t, []review.Aggregate{tc.verdict}, review.DispatchState{}, review6))
			checkOwnership11565(t, got, want11565{OwnershipVerbReview, OwnershipReasonReviewLoopCap})
			if got.WaitingElsewhere || strings.Contains(got.Reason, "the hive is fixing it") {
				t.Fatalf("got %+v, want the owner's turn", got)
			}
			for _, want := range []string{"@Danathar answered Hive's review on this head", "fix cycle cap", "/hive decision approve"} {
				if !strings.Contains(got.Reason, want) {
					t.Fatalf("reason %q lacks %q", got.Reason, want)
				}
			}
		})
	}
}
