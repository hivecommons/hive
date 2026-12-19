package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The operator asked for a Needs human list that holds only things a person
// must actually decide. These tests pin the reclassifications: work that a
// check, a hive lane or a second trusted account moves is not a person's
// decision; a genuine product decision still is.

// A PR parked on its author whose only named blocker is the head's own CI is
// work: the fix lane (hive-owned branch) or the author's own push moves it.
func TestAuthorStageCIFailingIsNotNeedsHuman(t *testing.T) {
	failing := &StageTrackerActivity{State: "failing", Head: "h1", ChecksFailing: []string{"build"}}
	passing := &StageTrackerActivity{State: "passing", Head: "h1"}

	cases := []struct {
		name string
		it   StageTrackerItem
		want bool
	}{
		{
			name: "072 human author, failing CI",
			it:   StageTrackerItem{Kind: "pr", Stage: 72, Head: "h1", AuthorKind: authorKindHuman, CIActivity: failing},
			want: false,
		},
		{
			name: "071 hive author, failing CI",
			it:   StageTrackerItem{Kind: "pr", Stage: 71, Head: "h1", AuthorKind: authorKindHive, CIActivity: failing},
			want: false,
		},
		{
			name: "072 human author, no verdict on the head",
			it:   StageTrackerItem{Kind: "pr", Stage: 72, Head: "h1", AuthorKind: authorKindHuman, CIActivity: &StageTrackerActivity{State: "unknown", Head: "h1"}},
			want: false,
		},
		{
			name: "071 human author, outstanding rework request: CI is not the only blocker",
			it: StageTrackerItem{Kind: "pr", Stage: 71, Head: "h1", AuthorKind: authorKindHuman,
				CIActivity: &StageTrackerActivity{State: "unknown", Head: "h1"},
				Rework:     &StageTrackerRework{State: reworkStateRequested}},
			want: true,
		},
		{
			name: "071 human author, rework pushed onto the red head: work, not a decision",
			it: StageTrackerItem{Kind: "pr", Stage: 71, Head: "h1", AuthorKind: authorKindHuman,
				CIActivity: failing,
				Rework:     &StageTrackerRework{State: reworkStatePushed, Head: "h1"}},
			want: false,
		},
		{
			name: "072 human author, green CI: still their turn",
			it:   StageTrackerItem{Kind: "pr", Stage: 72, Head: "h1", AuthorKind: authorKindHuman, CIActivity: passing},
			want: true,
		},
		{
			name: "072 human author, red CI under a person's hold stays paused",
			it:   StageTrackerItem{Kind: "pr", Stage: 72, Head: "h1", AuthorKind: authorKindHuman, Modifiers: []string{modHold}, CIActivity: failing},
			want: false,
		},
		{
			name: "045 issue needs decision is a real decision",
			it:   StageTrackerItem{Kind: "issue", Stage: 45},
			want: true,
		},
		{
			name: "072 human author with the needs-human label is a real ask",
			it:   StageTrackerItem{Kind: "pr", Stage: 72, Head: "h1", AuthorKind: authorKindHuman, Modifiers: []string{modNeedsHuman}, CIActivity: failing},
			want: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := stageTrackerNeedsHuman(c.it); got != c.want {
				t.Fatalf("needsHuman = %v, want %v", got, c.want)
			}
		})
	}
}

// A decision the hive already recorded an answer for is not asked again: the
// row leaves the needs-human set and carries no decision. The unanswered head
// keeps its ask, because a genuine question still is one.
func TestAnsweredReviewDecisionClearsTheAsk(t *testing.T) {
	row := func(answered bool) StageTrackerItem {
		return StageTrackerItem{
			Kind: "pr", Stage: 85, Head: "h1", AuthorKind: authorKindHuman,
			reviewAnswered: answered,
			ReviewActivity: &StageTrackerActivity{
				State: "human_decision", Head: "h1",
				Caption: "Waiting on a human approver · reviewer verified, needs sign-off",
			},
			Ownership: &Ownership{WaitingElsewhere: true, ReasonCode: OwnershipReasonReviewSecondApprover},
		}
	}
	answered := row(true)
	if d := stageTrackerDecisionNeededAt(answered, nil, "", ownershipNow11565); d != nil {
		t.Fatalf("answered review question still asks: %+v", d)
	}
	items := []StageTrackerItem{answered}
	if nh, _, _ := stageTrackerHumanCounts(items); nh != 0 {
		t.Fatalf("answered review question counted as needs human (%d)", nh)
	}

	open := row(false)
	if d := stageTrackerDecisionNeededAt(open, nil, "", ownershipNow11565); d == nil {
		t.Fatal("an unanswered review question must still ask")
	}
}

// The delegate's default-approve reads an answered question as answered: the
// recorded question no longer keeps a verified head parked forever.
func TestRequiresHumanDefaultApproveAcceptsAnsweredQuestion(t *testing.T) {
	e := rhEligible()
	e.Verdict.DecisionQuestion = "should this merge ahead of the workflow edit?"
	if ok, why := requiresHumanDefaultApproveEligible(e); ok || !strings.Contains(why, "open question") {
		t.Fatalf("unanswered question must stay human, got ok=%v %q", ok, why)
	}
	e.Answered = true
	if ok, why := requiresHumanDefaultApproveEligible(e); !ok {
		t.Fatalf("answered question must be eligible, got %q", why)
	}
}

// A requires_human hold on a PR its own author cannot release is a second
// account's sign-off, not a person decision; the same hold on a PR anybody
// else authored — answered or not — stays the operator's turn, because the
// person who recorded the answer can also leave the GitHub Approve that
// lifts the hold.
func TestReviewSecondApproverIsNotAPersonDecision(t *testing.T) {
	verdicts := func(pr github.PullRequest) []review.Aggregate {
		return []review.Aggregate{requiresHumanVerdict12329("o/r", pr.Number, pr.HeadSHA)}
	}
	owner := withHead12329(personPR11565(), "h1")
	owner.Author = "owner"

	env := ownershipEnv11565(6)
	env.reviewVerdicts = verdicts(owner)
	env.isOwner = func(login string) bool { return strings.EqualFold(login, "owner") }
	got := decidePROwnership(owner, false, env)
	if got.YourTurn || !got.WaitingElsewhere || got.ReasonCode != OwnershipReasonReviewSecondApprover {
		t.Fatalf("owner-authored requires_human = %+v, want waiting elsewhere %s", got, OwnershipReasonReviewSecondApprover)
	}
	if !strings.Contains(got.Reason, "second trusted account") {
		t.Fatalf("reason = %q, want it to name the second trusted account", got.Reason)
	}

	// Non-owner, unanswered: the real gate is unchanged.
	alice := withHead12329(personPR11565(), "h1")
	env = ownershipEnv11565(6)
	env.reviewVerdicts = verdicts(alice)
	env.isOwner = func(login string) bool { return strings.EqualFold(login, "owner") }
	checkOwnership11565(t, decidePROwnership(alice, false, env), want11565{OwnershipVerbReview, OwnershipReasonReviewRequiresHuman})

	// A recorded approval on a contributor's PR keeps the ask with the person
	// who can still approve it: the row names the recorded answer and stays
	// their turn instead of waiting on a second account.
	env = ownershipEnv11565(6)
	env.reviewVerdicts = verdicts(alice)
	env.reviewSwarm.answer = func(string, int, string) (review.HumanChangeRequest, bool) {
		return review.HumanChangeRequest{
			Repo: "o/r", Number: alice.Number, HeadSHA: alice.HeadSHA,
			Source: review.HumanChangeRequestSourceDecision, Kind: review.HumanChangeRequestKindApprove,
			Actor: "maintainer", RecordedAt: ownershipNow11565.Add(-10 * time.Minute),
		}, true
	}
	got = decidePROwnership(alice, false, env)
	checkOwnership11565(t, got, want11565{OwnershipVerbReview, OwnershipReasonReviewRequiresHuman})
	if !strings.Contains(got.Reason, "@maintainer's /hive decision approve on this head is recorded") {
		t.Fatalf("reason = %q, want it to name the recorded approval", got.Reason)
	}

	// The same recorded approval on the owner's own PR is a second-approver
	// wait: GitHub refuses the owner's Approve on their own pull request.
	env = ownershipEnv11565(6)
	env.reviewVerdicts = verdicts(owner)
	env.isOwner = func(login string) bool { return strings.EqualFold(login, "owner") }
	env.reviewSwarm.answer = func(string, int, string) (review.HumanChangeRequest, bool) {
		return review.HumanChangeRequest{
			Repo: "o/r", Number: owner.Number, HeadSHA: owner.HeadSHA,
			Source: review.HumanChangeRequestSourceDecision, Kind: review.HumanChangeRequestKindApprove,
			Actor: "maintainer", RecordedAt: ownershipNow11565.Add(-10 * time.Minute),
		}, true
	}
	got = decidePROwnership(owner, false, env)
	if got.YourTurn || !got.WaitingElsewhere || got.ReasonCode != OwnershipReasonReviewSecondApprover {
		t.Fatalf("answered owner-authored requires_human = %+v, want waiting elsewhere %s", got, OwnershipReasonReviewSecondApprover)
	}
	if !strings.Contains(got.Reason, "@maintainer's decision is recorded on this head") {
		t.Fatalf("reason = %q, want it to name the recorded approval", got.Reason)
	}
}

// A needs-human labelled fork PR the hive's supersede can now carry waits on
// the hive, not on a person.
func TestForkRehomeTakeoverIsNotAPersonDecision(t *testing.T) {
	pr := withHead12329(personPR11565("needs-human"), "h1")

	before := ownershipEnv11565(6)
	checkOwnership11565(t, decidePROwnership(pr, false, before), want11565{OwnershipVerbReview, OwnershipReasonPersonPRNeedsHuman})

	env := ownershipEnv11565(6)
	env.forkTakeoverInReach = func(github.PullRequest) bool { return true }
	got := decidePROwnership(pr, false, env)
	if got.YourTurn || !got.WaitingElsewhere || got.ReasonCode != OwnershipReasonForkRehomeTakeover {
		t.Fatalf("fork takeover = %+v, want waiting elsewhere %s", got, OwnershipReasonForkRehomeTakeover)
	}
	if strings.Contains(strings.ToLower(got.Reason), "needs human") {
		t.Fatalf("reason = %q, must not read as a person's decision", got.Reason)
	}
}

// forkTakeoverInReachFor honours the same guards the tracker does: a fork
// that refuses maintainer edits, a head with no refusal record, or a
// workflow-path fence keeps the row a person's.
func TestForkTakeoverInReachForGuards(t *testing.T) {
	base := github.PullRequest{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", FromFork: true, MaintainerCanModify: true}
	if got := forkTakeoverInReachFor(nil, "acme"); got != nil {
		t.Fatal("a nil store must not offer the takeover")
	}
	// A store with no record for the head never offers it.
	store := stagelabels.NewStore("", time.Now)
	hook := forkTakeoverInReachFor(store, "acme")
	if hook(base) {
		t.Fatal("a head with no fork-rehome refusal record must stay a person's")
	}

	store = stagelabels.NewStore("", time.Now)
	key := stagelabels.Key("acme/widgets", base.Number)
	store.Observe(key, stagelabels.ReturnedToContributor, "")
	store.MarkForkRehomeRefused(key, base.HeadSHA)
	hook = forkTakeoverInReachFor(store, "acme")
	if !hook(base) {
		t.Fatal("a recorded refusal on an editable fork must be taken over")
	}

	noEdits := base
	noEdits.MaintainerCanModify = false
	if hook(noEdits) {
		t.Fatal("a fork without maintainer edits must stay a person's")
	}
	otherHead := base
	otherHead.HeadSHA = "h2"
	if hook(otherHead) {
		t.Fatal("a refusal recorded on an older head must not count")
	}
}
