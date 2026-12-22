package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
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

	stillYours := row(true)
	stillYours.Ownership = &Ownership{YourTurn: true, ReasonCode: OwnershipReasonReviewRequiresHuman}
	if d := stageTrackerDecisionNeededAt(stillYours, nil, "", ownershipNow11565); d == nil {
		t.Fatal("a recorded answer with an outstanding owner action must still offer a decision")
	}

	open := row(false)
	if d := stageTrackerDecisionNeededAt(open, nil, "", ownershipNow11565); d == nil {
		t.Fatal("an unanswered review question must still ask")
	}
}

// Only a person's approval-kind `/hive decision` answers the ask — the same
// filter the ownership pass applies (answeredApproval). A recorded
// changes_requested directive, or an approval recorded from a review rather
// than a decision, keeps the row asking, and the delegate's Answered flag
// reads the same predicate.
func TestChangesRequestedAnswerStillAsks(t *testing.T) {
	pr := github.PullRequest{Repo: "hivecommons/hive", Number: 25370}
	asked := ownershipNow11565.Add(-2 * time.Hour)
	agg := review.Aggregate{Repo: pr.Repo, Number: pr.Number, HeadSHA: "h1",
		Verdict: review.VerdictRequiresHuman, RecordedAt: asked}
	at := ownershipNow11565.Add(-time.Hour)
	approval := decisionAnswer(pr, "h1", review.HumanChangeRequestKindApprove, at)
	changes := decisionAnswer(pr, "h1", review.HumanChangeRequestKindChanges, at)
	fromReview := approval
	fromReview.Source = review.HumanChangeRequestSourceReview
	for _, tc := range []struct {
		name   string
		answer review.HumanChangeRequest
		want   bool
	}{
		{name: "changes_requested decision", answer: changes},
		{name: "approval recorded from a review, not a decision", answer: fromReview},
		{name: "approval decision", answer: approval, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useDecisionAnswers(t, tc.answer)
			_, answered := recordedReviewAnswer([]string{pr.Repo}, pr.Number, "h1", &agg)
			if answered != tc.want {
				t.Fatalf("recordedReviewAnswer answered = %v, want %v", answered, tc.want)
			}
			if got := requiresHumanQuestionAnswered([]string{pr.Repo}, pr.Number, "h1", "contributor", agg); got != tc.want {
				t.Fatalf("requiresHumanQuestionAnswered = %v, want %v", got, tc.want)
			}
			row := StageTrackerItem{
				Kind: "pr", Stage: 85, Head: "h1", AuthorKind: authorKindHuman,
				reviewAnswered: answered,
				ReviewActivity: &StageTrackerActivity{
					State: "human_decision", Head: "h1",
					Caption: "Waiting on a human approver · reviewer verified, needs sign-off",
				},
				Ownership: &Ownership{WaitingElsewhere: true, ReasonCode: OwnershipReasonReviewSecondApprover},
			}
			d := stageTrackerDecisionNeededAt(row, nil, "", ownershipNow11565)
			if (d != nil) == tc.want {
				t.Fatalf("row asks = %v, want %v (decision %+v)", d != nil, !tc.want, d)
			}
		})
	}
}

// The delegate's default-approve reads an answered question as answered: the
// recorded question no longer keeps a verified head parked forever.
func TestRequiresHumanDefaultApproveAcceptsAnsweredQuestion(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		stale     bool
		otherHead bool
		want      bool
	}{
		{name: "unanswered"},
		{name: "instruction to change the head", kind: review.HumanChangeRequestKindChanges},
		{name: "approval", kind: review.HumanChangeRequestKindApprove, want: true},
		{name: "approval before the question", kind: review.HumanChangeRequestKindApprove, stale: true},
		{name: "approval on another head", kind: review.HumanChangeRequestKindApprove, otherHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := rhEligible()
			e.Verdict.DecisionQuestion = "should this merge ahead of the workflow edit?"
			var answers []review.HumanChangeRequest
			if tc.kind != "" {
				pr := github.PullRequest{Repo: e.Verdict.Repo, Number: e.Verdict.Number}
				head, at := e.Head, e.Now.Add(-time.Hour)
				if tc.stale {
					at = e.Verdict.RecordedAt.Add(-time.Minute)
				}
				if tc.otherHead {
					head = "old-head"
				}
				answers = append(answers, decisionAnswer(pr, head, tc.kind, at))
			}
			useDecisionAnswers(t, answers...)
			e.Answered = requiresHumanQuestionAnswered([]string{e.Verdict.Repo}, e.Verdict.Number, e.Head, "contributor", e.Verdict)
			if e.Answered != tc.want {
				t.Fatalf("Answered = %v, want %v", e.Answered, tc.want)
			}
			if ok, why := requiresHumanDefaultApproveEligible(e); ok != tc.want {
				t.Fatalf("eligible = %v (%s), want %v", ok, why, tc.want)
			}
		})
	}
}

// The owner can still answer a question on their own PR. The named decider
// retains the same answer window as on any other PR.
func TestOwnerAuthoredReviewQuestionKeepsNamedDecider(t *testing.T) {
	pr := withHead12329(personPR11565(), "h1")
	pr.Author = "owner"
	env := ownershipEnv11565(6)
	env.isOwner = func(login string) bool { return strings.EqualFold(login, "owner") }
	env.reviewSwarm.ownerLogins = []string{"owner"}
	verdict := deciderVerdict(pr, pr.HeadSHA, "@carol should decide", time.Hour)
	env.reviewVerdicts = []review.Aggregate{verdict}
	got := decidePROwnership(pr, false, env)
	if got.YourTurn || !reviewDeciderWaiting(&got) {
		t.Fatalf("owner-authored question = %+v, want named decider wait", got)
	}
	verdict.DecisionQuestion = "@owner should decide"
	env.reviewVerdicts = []review.Aggregate{verdict}
	checkOwnership11565(t, decidePROwnership(pr, false, env), want11565{OwnershipVerbReview, OwnershipReasonReviewRequiresHuman})
	verdict.DecisionQuestion = "@carol should decide"
	verdict.FixAttempts, verdict.MaxFixAttempts = 6, 6
	env.reviewVerdicts = []review.Aggregate{verdict}
	checkOwnership11565(t, decidePROwnership(pr, false, env), want11565{OwnershipVerbReview, OwnershipReasonReviewRequiresHuman})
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

// The engine refuses the takeover while the head's verdict hands it to a
// person or only fork-guarded checks are red (forkRehomeSupersedeEligible),
// so the row keeps its person instead of waiting on a supersede that never
// comes. A verdict on another head says nothing about this one.
func TestForkRehomeTakeoverHonoursTheHeadsVerdictAndForkGuard(t *testing.T) {
	base := withHead12329(personPR11565("needs-human"), "h1")
	base.FromFork = true
	guarded := base
	guarded.FailingChecks = []string{"publish"}
	guarded.CIFailureExcerpt = "publish: cannot publish an image from a fork"
	if len(guarded.ForkGuardChecks()) == 0 {
		t.Fatal("the fixture must read as fork-guarded")
	}
	red := base
	red.FailingChecks = []string{"build"}
	red.CIFailureExcerpt = "build: exit status 1"
	asks := verdict12377(base, "h1", review.VerdictChangesRequested)
	asks.DecisionRequested = true
	for _, tc := range []struct {
		name     string
		pr       github.PullRequest
		verdicts []review.Aggregate
		person   bool
	}{
		{name: "no verdict", pr: base},
		{name: "requires_human on the head", pr: base, verdicts: []review.Aggregate{verdict12377(base, "h1", review.VerdictRequiresHuman)}, person: true},
		{name: "decision requested on the head", pr: base, verdicts: []review.Aggregate{asks}, person: true},
		{name: "changes requested on the head", pr: base, verdicts: []review.Aggregate{verdict12377(base, "h1", review.VerdictChangesRequested)}},
		{name: "requires_human on an older head", pr: base, verdicts: []review.Aggregate{verdict12377(base, "h0", review.VerdictRequiresHuman)}},
		{name: "only fork-guarded checks red", pr: guarded, person: true},
		{name: "an ordinary check red", pr: red},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := ownershipEnv11565(6)
			env.reviewVerdicts = tc.verdicts
			env.forkTakeoverInReach = func(github.PullRequest) bool { return true }
			got := decidePROwnership(tc.pr, false, env)
			if tc.person {
				checkOwnership11565(t, got, want11565{OwnershipVerbReview, OwnershipReasonPersonPRNeedsHuman})
				return
			}
			if got.YourTurn || got.ReasonCode != OwnershipReasonForkRehomeTakeover {
				t.Fatalf("got %+v, want waiting elsewhere %s", got, OwnershipReasonForkRehomeTakeover)
			}
		})
	}
}

// forkTakeoverInReachFor honours the same guards the tracker does: a fork
// that refuses maintainer edits, a head with no refusal record, or a
// workflow-path fence keeps the row a person's.
func TestForkTakeoverInReachForGuards(t *testing.T) {
	base := github.PullRequest{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", FromFork: true, MaintainerCanModify: true}
	if got := forkTakeoverInReachFor(nil, "acme", config.DefaultSentinelLabel, nil); got != nil {
		t.Fatal("a nil store must not offer the takeover")
	}
	// A store with no record for the head never offers it.
	store := stagelabels.NewStore("", time.Now)
	hook := forkTakeoverInReachFor(store, "acme", config.DefaultSentinelLabel, nil)
	if hook(base) {
		t.Fatal("a head with no fork-rehome refusal record must stay a person's")
	}

	store = stagelabels.NewStore("", time.Now)
	key := stagelabels.Key("acme/widgets", base.Number)
	store.Observe(key, stagelabels.ReturnedToContributor, "")
	store.MarkForkRehomeRefused(key, base.HeadSHA)
	hook = forkTakeoverInReachFor(store, "acme", config.DefaultSentinelLabel, nil)
	if !hook(base) {
		t.Fatal("a recorded refusal on an editable fork must be taken over")
	}

	off := false
	cfg := &config.Config{}
	cfg.Governor.Labels.Stage.Adoption.Enabled = &off
	if forkTakeoverInReachFor(store, "acme", config.DefaultSentinelLabel, &Server{deps: &Dependencies{Config: cfg}})(base) {
		t.Fatal("a hive with adoption off supersedes nothing: the PR must stay a person's")
	}

	noEdits := base
	noEdits.MaintainerCanModify = false
	if hook(noEdits) {
		t.Fatal("a fork without maintainer edits must stay a person's")
	}
	for _, label := range []string{config.DefaultSentinelLabel, stagelabels.UnauthorizedLabel} {
		flagged := base
		flagged.Labels = []string{label}
		if hook(flagged) {
			t.Fatalf("a fork with %s must stay a person's", label)
		}
	}
	customLabel := "custom-sentinel"
	flagged := base
	flagged.Labels = []string{customLabel}
	if forkTakeoverInReachFor(store, "acme", customLabel, nil)(flagged) {
		t.Fatal("a configured sentinel label must block the takeover")
	}
	otherHead := base
	otherHead.HeadSHA = "h2"
	if hook(otherHead) {
		t.Fatal("a refusal recorded on an older head must not count")
	}
	store.Observe(key, stagelabels.ReturnedToContributor, "unauthorized:approve-workflow-runs")
	if hook(base) {
		t.Fatal("an unauthorized step in the stage reason must block the takeover")
	}
}

// Through the real builder: the row's decision used to be derived before its
// CI was read, so a returned person's PR whose only blocker is a red check
// still asked "waits on @author to push" in its popover and human reason
// (hivecommons/hive#25849 review). The built row asks nothing; a green head
// still waits on its author.
func TestBuiltAuthorRowWithRedCIAsksNoDecision(t *testing.T) {
	dir := t.TempDir()
	origDispatch, origVerdicts := review.ReviewDispatchStatePath, review.ReviewVerdictsPath
	review.ReviewDispatchStatePath = filepath.Join(dir, review.ReviewDispatchStateFile)
	review.ReviewVerdictsPath = filepath.Join(dir, review.ReviewVerdictsFile)
	t.Cleanup(func() { review.ReviewDispatchStatePath, review.ReviewVerdictsPath = origDispatch, origVerdicts })

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	head := "4f1c2e9a0b7d6c5e4f3a2b1c0d9e8f7a6b5c4d3e"
	observed := now.Add(-20 * time.Minute)
	build := func(conclusion string) StageTrackerItem {
		t.Helper()
		s := newTestServer()
		s.deps = &Dependencies{Config: &config.Config{}}
		store := stagelabels.NewStore("", func() time.Time { return now })
		s.stageStore = store
		status := minimalPayload()
		status.HiveID = "hv-test"
		status.Repos = []FrontendRepo{{
			Name: "widgets", Full: "acme/widgets",
			OpenPrs: []any{FrontendPR{PullRequest: github.PullRequest{
				Repo: "acme/widgets", Number: 42, Title: "Fix the redirect", Author: "karibhou", HeadSHA: head,
				Labels: []string{"stage/072-returned-to-contributor", "author/human"},
				// A known required set: without one a red check fails closed to
				// "unknown" CI, never to a red verdict.
				CIActivity: &github.PRCIActivity{Head: head, Source: "check-runs", ObservedAt: &observed,
					RequiredKnown: true, RequiredSource: "protection", Required: []string{"build"},
					RequiredChecks: []github.PRRequiredCheck{{Name: "build", AppKnown: true}},
					Checks: []github.PRActivityCheck{
						{Name: "build", State: "completed", Conclusion: conclusion, Since: &observed, Head: head},
					}},
			}}},
		}}
		s.statusMu.Lock()
		s.status = status
		s.statusMu.Unlock()
		return trackerItem(t, s.buildStageTracker(status, store, now), "pr", 42)
	}

	red := build("failure")
	if red.AuthorKind != authorKindHuman || red.Stage != 72 || stageTrackerHumanGateCIState(red) != gateCIRed {
		t.Fatalf("precondition: author_kind=%q stage=%d ci=%q", red.AuthorKind, red.Stage, stageTrackerHumanGateCIState(red))
	}
	if !stageTrackerAuthorWorkOnly(red) {
		t.Fatal("precondition: the red head is the row's only named blocker")
	}
	if red.DecisionNeeded != nil {
		t.Fatalf("red CI on an author's PR still asks a decision: %+v", red.DecisionNeeded)
	}

	green := build("success")
	if green.DecisionNeeded == nil || !strings.Contains(green.DecisionNeeded.Question, "waits on @karibhou") {
		t.Fatalf("a green head still waits on its author: %+v", green.DecisionNeeded)
	}
}
