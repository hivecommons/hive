package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// hivecommons/hive#28818: the hive's own adjudicator records recommendations
// through a request file, like its reviews. Its identity is the file's owner,
// never the text, and the record goes through the same fact check and the same
// store the worker route uses.

func inPodRecommendationRequest(number int, p github.RecommendationRequest) github.ReviewRequest {
	return github.ReviewRequest{Repo: adjTestRepo, Number: number, Event: github.ReviewEventRecommendation,
		Agent: "adjudicator", Recommendation: &p}
}

func TestInPodRecommendationRecordedFromFileOwner(t *testing.T) {
	s, _ := recServer(t)
	receipt, err := s.recordInPodRecommendation(context.Background(), "adjudicator", inPodRecommendationRequest(70,
		github.RecommendationRequest{Type: "change", Recommendation: "approve", Reason: "Green on this head and the review approved it.",
			Checked: []string{"all checks on the commit", "the review"}, Revision: recHead}))
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if !receipt.Recorded || receipt.Recommendation != string(adjudication.Approve) {
		t.Fatalf("receipt = %+v, want a recorded approval", receipt)
	}
	rec, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), recID)
	if !ok {
		t.Fatal("no recommendation was stored")
	}
	// The identity is the file's owner — the agent the relay authenticated —
	// and no verified login stands behind it, so the record never says a
	// person recommended.
	if rec.By != "adjudicator" || rec.Login != "" || rec.Instance != "" {
		t.Fatalf("by/login/instance = %q/%q/%q, want the in-pod adjudicator with no login", rec.By, rec.Login, rec.Instance)
	}
	if rec.Recommendation != adjudication.Approve || rec.Revision != recHead || len(rec.Checked) != 2 {
		t.Fatalf("stored %+v, want the approval as given", rec)
	}
}

// The same fact check runs, from the same function: an approval the facts
// refuse is stored as needs-owner with every fact named, and the receipt tells
// the adjudicator so.
func TestInPodRecommendationRunsTheSameFactCheck(t *testing.T) {
	s, f := recServer(t)
	f.change.Checks = []adjudication.CheckResult{{Name: "test", State: adjudication.CheckFailed}}
	receipt, err := s.recordInPodRecommendation(context.Background(), "adjudicator", inPodRecommendationRequest(70,
		github.RecommendationRequest{Type: "change", Recommendation: "approve", Reason: "Looks green to me.", Revision: recHead}))
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if !receipt.Recorded {
		t.Fatalf("receipt = %+v, want the refused approval recorded as needs-owner", receipt)
	}
	if receipt.Recommendation != string(adjudication.NeedsOwner) || !strings.Contains(receipt.Note, "failed") {
		t.Fatalf("receipt = %+v, want needs-owner with the failing check named", receipt)
	}
	rec, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), recID)
	if !ok {
		t.Fatal("no recommendation was stored")
	}
	recWantRefused(t, rec, adjudication.FactCheckFailed)
}

func TestInPodRecommendationRefusals(t *testing.T) {
	s, f := recServer(t)
	// Only an adjudicator records one: the agent the file names must work the
	// adjudication lane.
	receipt, err := s.recordInPodRecommendation(context.Background(), "ci-maintainer", inPodRecommendationRequest(70,
		github.RecommendationRequest{Type: "change", Recommendation: "approve", Reason: "x", Revision: recHead}))
	if err != nil || receipt.Recorded || !strings.Contains(receipt.Note, "adjudication lane") {
		t.Fatalf("ci-maintainer receipt = %+v err = %v, want a final refusal naming the lane", receipt, err)
	}
	// An item that does not ask a person has nothing to recommend.
	f.rowFound = false
	receipt, err = s.recordInPodRecommendation(context.Background(), "adjudicator", inPodRecommendationRequest(70,
		github.RecommendationRequest{Type: "change", Recommendation: "approve", Reason: "x", Revision: recHead}))
	if err != nil || receipt.Recorded || !strings.Contains(receipt.Note, "does not ask") {
		t.Fatalf("not-asking receipt = %+v err = %v, want a final refusal", receipt, err)
	}
	// A record that does not validate is refused with its reason.
	f.rowFound = true
	receipt, err = s.recordInPodRecommendation(context.Background(), "adjudicator", inPodRecommendationRequest(70,
		github.RecommendationRequest{Type: "change", Recommendation: "send-back", Reason: "x", Revision: recHead}))
	if err != nil || receipt.Recorded || !strings.Contains(receipt.Note, "note") {
		t.Fatalf("send-back without a note receipt = %+v err = %v, want a final refusal naming the note", receipt, err)
	}
	if _, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), recID); ok {
		t.Fatal("a refused recommendation must store nothing")
	}
}

// The kick's items come from the same board build the external lane serves,
// minus the items a farm worker holds a claim on, and a delivered kick withholds
// its items from the workers: one adjudicator at a time, wherever it runs.
func TestInPodYourTurnItemsAndHold(t *testing.T) {
	s, _ := recServer(t)
	// A distinctive number: the in-pod hold the kick takes below outlives this
	// test by its hold window, so it must not name an item another test lists.
	ytBoard(s, ytItem(991, "issue", "digest-1", true))

	items := s.inPodYourTurnItems()
	if len(items) != 1 || items[0].Number != 991 || items[0].Revision != "digest-1" || items[0].Ask == "" || items[0].Type != adjudication.TypeIssue {
		t.Fatalf("in-pod items = %+v, want the board's asking row", items)
	}
	// A farm worker's live claim keeps the item off the in-pod kick.
	claims := s.clankerLaneClaims()
	if _, status, _ := claims.Claim("adjudicator", adjTestRepo, 991, string(clankerLaneYourTurn), "sam#w1"); status != "claimed" {
		t.Fatalf("claim status = %q, want claimed", status)
	}
	if items = s.inPodYourTurnItems(); len(items) != 0 {
		t.Fatalf("in-pod items = %+v, want none while a farm worker holds the claim", items)
	}

	// A delivered kick withholds its item from the workers: the your-turn
	// lane answers the in-pod hold, as the escalated half does.
	scheduler.SetReviewerLaneYourTurn(func() []scheduler.ReviewerLaneYourTurnItem {
		return []scheduler.ReviewerLaneYourTurnItem{{Repo: adjTestRepo, Number: 991, ID: "991", Type: adjudication.TypeIssue, Revision: "digest-1"}}
	})
	t.Cleanup(func() {
		scheduler.SetReviewerLaneYourTurn(nil)
		scheduler.SetReviewerLaneYourTurnHandOut(nil)
	})
	// BuildKickMessages is the governor's kick build, not a seam the dashboard
	// serves, so it is not on SchedulerControl: reach the concrete scheduler
	// localClankerTestServer installs.
	sched, ok := s.deps.Scheduler.(*scheduler.Scheduler)
	if !ok {
		t.Fatalf("scheduler is %T, want the *scheduler.Scheduler the test server installs", s.deps.Scheduler)
	}
	msgs := sched.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"})
	if len(msgs) != 1 || msgs[0].Agent != "adjudicator" {
		t.Fatalf("kicks = %d, want one adjudicator kick", len(msgs))
	}
	scheduler.RecordReviewerLaneKick(msgs[0], time.Now())
	row := yourTurnRow{Repo: adjTestRepo, ID: "991", Number: 991, Type: adjudication.TypeIssue, Revision: "digest-1"}
	if why := s.yourTurnWithheld(row); why != withheldReasonInPodAdjudicator {
		t.Fatalf("withheld reason = %q, want %q", why, withheldReasonInPodAdjudicator)
	}
}

// A client adopted after an App credential rebuild must carry the relay: the
// review-request watcher that calls it runs on that same client, and a client
// without it denies every recommendation fail-closed (#9614,
// hivecommons/hive#28818). The dashboard here booted without a GitHub client
// at all, the case where registration itself could not install the relay.
func TestUpdateGitHubClientReinstallsInPodRecommendationRelay(t *testing.T) {
	t.Cleanup(func() {
		scheduler.SetReviewerLaneYourTurn(nil)
		scheduler.SetReviewerLaneYourTurnHandOut(nil)
	})
	deps := testDeps(t)
	s := covStateServer()
	s.RegisterAPI(deps)
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()
	adopted := github.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, deps.Logger)
	s.UpdateGitHubClient(adopted, nil)
	if !adopted.RecommendationRelayInstalledForTest() {
		t.Fatal("UpdateGitHubClient did not reinstall the in-pod adjudicator's recommendation relay on the adopted client")
	}
}
