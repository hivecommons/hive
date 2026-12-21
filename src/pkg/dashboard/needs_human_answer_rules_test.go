package dashboard

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// useDecisionAnswers swaps the decision ledger for one holding reqs.
func useDecisionAnswers(t *testing.T, reqs ...review.HumanChangeRequest) {
	t.Helper()
	store := review.NewHumanChangeRequests("")
	for _, r := range reqs {
		if err := store.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	previous := ownershipDecisionAnswers
	ownershipDecisionAnswers = func() review.HumanChangeRequestStore { return store }
	t.Cleanup(func() { ownershipDecisionAnswers = previous })
}

// The ownership pass and the tracker row place an answer against the question
// by one time rule: when the person posted it, else when it was recorded. A
// comment older than the question never answers it, even when the sweep
// recorded it later (hivecommons/hive#25460 review).
func TestAnswerTimeRuleSharedByRowAndOwnership(t *testing.T) {
	pr := withHead12329(hivePR11565("stage/070-fixing"), "head-2")
	pr.Author = "Danathar" // the owner answers their own PR (decisionAnswer's actor)
	asked := verdict12377(pr, "head-2", review.VerdictRequiresHuman)
	since := asked.FirstRecorded()
	for _, tc := range []struct {
		name                string
		commented, recorded time.Time
		want                bool
	}{
		{name: "posted before the question, recorded after it", commented: since.Add(-time.Minute), recorded: since.Add(time.Minute)},
		{name: "posted and recorded after the question", commented: since.Add(time.Minute), recorded: since.Add(2 * time.Minute), want: true},
		{name: "no posted time, recorded after the question", recorded: since.Add(time.Minute), want: true},
		{name: "recorded at the question's own time", recorded: since},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := decisionAnswer(pr, "head-2", review.HumanChangeRequestKindApprove, tc.recorded)
			answer.CommentedAt = tc.commented
			useDecisionAnswers(t, answer)
			env := answeredEnv(t, []review.Aggregate{asked}, review.DispatchState{}, answer)
			env.isOwner = func(login string) bool { return login == "Danathar" }

			_, row := recordedReviewAnswer([]string{pr.Repo}, pr.Number, "head-2", &asked)
			owned := decidePROwnership(pr, false, env).ReasonCode == OwnershipReasonReviewSecondApprover
			if row != tc.want || owned != tc.want {
				t.Fatalf("row answered = %v, ownership answered = %v, want both %v", row, owned, tc.want)
			}
		})
	}
	if decisionAnswersSince(review.HumanChangeRequest{}, since) {
		t.Error("an untimed decision must not answer a timed question")
	}
	if !decisionAnswersSince(review.HumanChangeRequest{}, time.Time{}) {
		t.Error("an untimed question is answered by any recorded decision")
	}
}

// A trusted merger who is not an owner can record a decision on their own PR.
// That answer never clears the question for the delegate: it would admit the
// head with no second person involved (hivecommons/hive#25460 review).
func TestRequiresHumanDefaultApproveIgnoresTheAuthorsOwnAnswer(t *testing.T) {
	e := rhEligible()
	e.Verdict.DecisionQuestion = "should this merge ahead of the workflow edit?"
	pr := github.PullRequest{Repo: e.Verdict.Repo, Number: e.Verdict.Number}
	// decisionAnswer records @Danathar's approval.
	useDecisionAnswers(t, decisionAnswer(pr, e.Head, review.HumanChangeRequestKindApprove, e.Now.Add(-time.Hour)))
	for author, want := range map[string]bool{
		"Danathar":        false,
		"danathar":        false,
		"@Danathar":       false,
		"github:Danathar": false,
		"":                false,
		"someone":         true,
		"hive-app[bot]":   true,
	} {
		e.Answered = requiresHumanQuestionAnswered([]string{e.Verdict.Repo}, e.Verdict.Number, e.Head, author, e.Verdict)
		if ok, why := requiresHumanDefaultApproveEligible(e); e.Answered != want || ok != want {
			t.Errorf("author %q: answered = %v, eligible = %v (%s), want both %v", author, e.Answered, ok, why, want)
		}
	}

	// The sweep passes the row's author through: the merger's own answered PR
	// stops at the open question, before any PR read.
	on := true
	cfg := &config.Config{}
	cfg.Dashboard.AuthorizedUsers = []string{"owner"}
	cfg.Decisions.Delegate.RequiresHumanDefaultApprove = &config.RequiresHumanDefaultApproveConfig{Enabled: &on}
	srv := &Server{deps: &Dependencies{Config: cfg}}
	srv.reviewQuestionAuto.path = filepath.Join(t.TempDir(), "markers.json")
	var logs bytes.Buffer
	srv.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cands := []requiresHumanCandidate{{Repo: e.Verdict.Repo, Number: e.Verdict.Number, Head: e.Head, Author: "Danathar", Labels: []string{"role/trusted", "dco"}}}
	lookup := func(string, int, string) (review.Aggregate, bool) { return e.Verdict, true }
	if n := srv.autoApproveRequiresHuman(context.Background(), cands, lookup, rhNow, 3); n != 0 {
		t.Errorf("the author's own answer started %d decisions", n)
	}
	if logged := logs.String(); !strings.Contains(logged, "the review ends in an open question") || strings.Contains(logged, "PR read failed") {
		t.Errorf("the open question must be what keeps the head, log = %q", logged)
	}
}

// The tracker's own fork-takeover predicate, read for rows without an
// ownership decision: only a recorded fork-rehome refusal the hive can now
// supersede leaves the Needs human set.
func TestTrackerForkTakeoverInReach(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		want bool
	}{
		{name: "refused, now editable", edit: func(*StageTrackerItem) {}, want: true},
		{name: "no adoption record", edit: func(it *StageTrackerItem) { it.Adoption = nil }},
		{name: "blocked for another reason", edit: func(it *StageTrackerItem) { it.Adoption.BlockedBy = stagelabels.AdoptBlockedAuthorPerson }},
		{name: "fork refuses maintainer edits", edit: func(it *StageTrackerItem) { it.MaintainerCanModify = false }},
		{name: "edits workflow files", edit: func(it *StageTrackerItem) { it.WorkflowPath = true }},
		{name: "sentinel alert", edit: func(it *StageTrackerItem) { it.SentinelAlert = true }},
		{name: "adoption off", edit: func(it *StageTrackerItem) { it.adoptionOff = true }},
		{name: "fork-guard park", edit: func(it *StageTrackerItem) { it.Reason = "fork-guard:publish" }},
		{name: "review hands the head to a person", edit: func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{State: "human_decision", Head: "h1"}
		}},
		{name: "review handed an older head to a person", edit: func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{State: "human_decision", Head: "h0"}
		}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := StageTrackerItem{Kind: "pr", Stage: 72, Head: "h1", AuthorKind: authorKindHuman,
				FromFork: true, MaintainerCanModify: true,
				CIActivity: &StageTrackerActivity{State: "passing", Head: "h1"},
				Adoption:   &StageTrackerAdoption{BlockedBy: stagelabels.AdoptBlockedForkRehomeRefused}}
			tc.edit(&it)
			if got := stageTrackerForkTakeoverInReach(it); got != tc.want {
				t.Fatalf("in reach = %v, want %v", got, tc.want)
			}
			if got := stageTrackerNeedsHuman(it); got == tc.want {
				t.Fatalf("needs human = %v, want %v", got, !tc.want)
			}
		})
	}
}

// Both new waits land where the Overview card says they do, and a fork the
// hive supersedes counts as the hive's work, not as somebody's claim.
func TestReclassifiedWaitsCardPlacement(t *testing.T) {
	for code, want := range map[string]string{
		OwnershipReasonReviewSecondApprover: cardBandWaitingOnItem,
		OwnershipReasonForkRehomeTakeover:   cardBandWorking,
	} {
		o := waitingElsewhereCode(code, "why")
		band := cardPRWaitingBand(cardPRRow{}, &o)
		if band.Key != want || band.ReasonCode != "wait:"+code {
			t.Errorf("%s: band %+v, want %s", code, band, want)
		}
	}
	got := cardWorkingWait(cardPRRow{}, OverviewCardBand{ReasonCode: "wait:" + OwnershipReasonForkRehomeTakeover})
	if got != cardWaitFixing {
		t.Errorf("fork takeover sub-row = %q, want %q", got, cardWaitFixing)
	}
}
