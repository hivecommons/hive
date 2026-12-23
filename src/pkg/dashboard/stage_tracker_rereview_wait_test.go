package dashboard

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26470: a PR reworked after a person's change request waits
// on that person, on the REST lane and on the relay lane.

// reReviewServer is hiveReworkTestServer where the hive-authored #26003 (072)
// and the owner-authored #25724 (072) are recorded as sent back by Danathar's
// change request on commit "old", with a green head since. mutate changes both
// PRs before the board is built. Every other row is dropped, so a relay is
// handed one of these two or nothing.
func reReviewServer(t *testing.T, mutate func(*ghpkg.PullRequest)) (*Server, *ContributeWSHub) {
	t.Helper()
	s, hub := hiveReworkTestServer(t, nil)
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	repo := status.Repos[0]
	var prs []any
	for _, raw := range repo.OpenPrs {
		pr, ok := raw.(FrontendPR)
		if !ok || (pr.Number != hiveReworkChanges && pr.Number != oneFixerPR) {
			continue
		}
		pr.CIStatus = "success"
		pr.MergeableState = "blocked"
		pr.Protection = &ghpkg.ProtectionFacts{
			ReviewDecision:            ghpkg.ReviewDecisionChangesRequested,
			ChangesRequestedBy:        []string{"Danathar"},
			ChangesRequestedByWriters: []string{"Danathar"},
			ChangesRequestedCommits:   map[string]string{"Danathar": "old"},
		}
		if mutate != nil {
			mutate(&pr.PullRequest)
		}
		prs = append(prs, pr)
	}
	if len(prs) != 2 {
		t.Fatalf("test board has %d of the two PRs", len(prs))
	}
	repo.OpenPrs = prs
	status.Repos[0] = repo
	for _, n := range []int{hiveReworkChanges, oneFixerPR} {
		s.stageStore.Observe(stagelabels.Key(oneFixerRepo, n), stagelabels.ReturnedToContributor, stagelabels.LaneReasonHumanChangesRequested)
	}
	s.UpdateStatus(status)
	hiveReworkRefreshBoard(s)
	return s, hub
}

func TestReworkedHeadWaitsOnTheReviewerOnBothLanes(t *testing.T) {
	useDecisionAnswers(t)
	s, hub := reReviewServer(t, nil)

	items, withheld, _ := hiveReworkLane(t, s)
	for _, n := range []int{hiveReworkChanges, oneFixerPR} {
		if row, ok := items[n]; ok {
			t.Fatalf("#%d is offered as rework: %+v", n, row)
		}
		if w := withheld[n]; w.Reason != withheldReasonAwaitingReReview || !strings.Contains(w.Detail, "@Danathar") {
			t.Fatalf("withheld[#%d] = %+v, want %s naming @Danathar", n, w, withheldReasonAwaitingReReview)
		}
		if _, admitted, _ := s.claimInAuthorOwnedReworkLane(context.Background(), "scanner", oneFixerRepo, n); admitted {
			t.Fatalf("#%d is admitted at claim time", n)
		}
		if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, n); code == http.StatusOK {
			t.Fatalf("#%d was claimed: %v", n, body)
		}
	}
	if msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate); msg != nil {
		t.Fatalf("a relay was handed #%d (filtered %v)", msg.Number, filtered)
	}

	board, ok := s.contributeTrackerItems(context.Background())
	if !ok {
		t.Fatal("no board")
	}
	seen := 0
	for _, it := range board {
		if it.Number != hiveReworkChanges && it.Number != oneFixerPR {
			continue
		}
		seen++
		if !strings.Contains(it.Caption, "waiting on @Danathar to re-review") {
			t.Errorf("#%d caption = %q, want it to name the reviewer", it.Number, it.Caption)
		}
		if it.StageActor == nil || it.StageActor.Kind != StageActorHuman || it.StageActor.Login != "Danathar" {
			t.Errorf("#%d next mover = %+v, want Danathar", it.Number, it.StageActor)
		}
	}
	if seen != 2 {
		t.Fatalf("board has %d of the two rows", seen)
	}
}

// What puts the row back in the rework lane, and what keeps it there when the
// hive cannot tell.
func TestReworkStillOwedStaysOnBothLanes(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate   func(*ghpkg.PullRequest)
		recorded bool
	}{
		"new request on the head": {mutate: func(pr *ghpkg.PullRequest) { pr.Protection.ChangesRequestedCommits["Danathar"] = pr.HeadSHA }},
		"a second reviewer on the head": {mutate: func(pr *ghpkg.PullRequest) {
			pr.Protection.ChangesRequestedBy = append(pr.Protection.ChangesRequestedBy, "nate")
			pr.Protection.ChangesRequestedCommits["nate"] = pr.HeadSHA
		}},
		"commit not reported":  {mutate: func(pr *ghpkg.PullRequest) { pr.Protection.ChangesRequestedCommits = nil }},
		"failing check":        {mutate: func(pr *ghpkg.PullRequest) { pr.CIStatus, pr.FailingChecks = "failure", []string{"unit"} }},
		"conflict":             {mutate: func(pr *ghpkg.PullRequest) { pr.MergeableState = "dirty" }},
		"recorded on the head": {recorded: true},
	} {
		t.Run(name, func(t *testing.T) {
			var recorded []review.HumanChangeRequest
			if tc.recorded {
				for i, n := range []int{hiveReworkChanges, oneFixerPR} {
					head := map[int]string{hiveReworkChanges: hiveReworkHead(hiveReworkChanges), oneFixerPR: residentFixerHead}[n]
					recorded = append(recorded, review.HumanChangeRequest{Repo: oneFixerRepo, Number: n, HeadSHA: head, Actor: "Danathar",
						Source: review.HumanChangeRequestSourceReview, SourceID: int64(i + 1), Body: "still needed", CarriedFromHead: "old", RecordedAt: laneReworkEntered})
				}
			}
			useDecisionAnswers(t, recorded...)
			s, hub := reReviewServer(t, tc.mutate)
			items, withheld, _ := hiveReworkLane(t, s)
			for _, n := range []int{hiveReworkChanges, oneFixerPR} {
				if _, ok := items[n]; !ok {
					t.Errorf("#%d is not offered (withheld %+v)", n, withheld[n])
				}
			}
			if msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate); msg == nil {
				t.Errorf("a relay was handed nothing (filtered %v)", filtered)
			}
		})
	}
}

// Only a person's change request is waited out: the hive's own verdict on the
// head and a defect the row learnt since keep the row rework.
func TestStageTrackerWaitsOnReReview(t *testing.T) {
	base := StageTrackerItem{Kind: "pr", Head: "abc", Reason: stagelabels.LaneReasonHumanChangesRequested, AwaitingReReviewBy: []string{"Danathar"}}
	for name, tc := range map[string]struct {
		mutate func(*StageTrackerItem)
		want   bool
	}{
		"person's request":    {func(*StageTrackerItem) {}, true},
		"nobody awaited":      {func(it *StageTrackerItem) { it.AwaitingReReviewBy = nil }, false},
		"hive verdict reason": {func(it *StageTrackerItem) { it.Reason = stagelabels.LaneReasonChangesRequested }, false},
		"another reason":      {func(it *StageTrackerItem) { it.Reason = "dco-missing" }, false},
		"hive verdict on the head": {func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{Head: "abc", State: "changes_requested"}
		}, false},
		"check failed since": {func(it *StageTrackerItem) { it.CIActivity = &StageTrackerActivity{Head: "abc", State: "failing"} }, false},
		"needs-rebase since": {func(it *StageTrackerItem) { it.Labels = []string{"needs-rebase"} }, false},
	} {
		it := base
		tc.mutate(&it)
		if got := stageTrackerWaitsOnReReview(it); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A re-request the hive made because the head moved must not make the 085 row
// say every point was addressed.
func TestReReviewReasonOutranksChangesAddressed(t *testing.T) {
	it := StageTrackerItem{Kind: "pr", Number: 320, Stage: stagelabels.NeedsDecision.Number(), Head: "abc1234def",
		Reason: "re-review-requested:Danathar", ChangesAddressedBy: []string{"Danathar"}}
	if d := decisionForPR(it, nil, "", false); d == nil || !strings.Contains(d.Question, "@Danathar requested changes on an older commit") {
		t.Fatalf("decision = %+v", d)
	}
	if why := stageTrackerDecisionWhy(it); !strings.Contains(why, "@Danathar to re-review") {
		t.Fatalf("why = %q", why)
	}
}

func TestAwaitingReReviewWords(t *testing.T) {
	w := AdmissionWithheldItem{Reason: withheldReasonAwaitingReReview}
	if got := withheldFilteredKey(w.Reason); got != filterExcluded {
		t.Errorf("filtered key = %q", got)
	}
	if got := withheldShortPhrase(w); got != "waiting on a re-review" {
		t.Errorf("phrase = %q", got)
	}
	if got := withheldReasonTag(w, config.HubConfig{}); got != "Waiting on a re-review" {
		t.Errorf("tag = %q", got)
	}
}
