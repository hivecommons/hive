package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A not_writable report speaks for the worker that made it. Observed
// 2026-12-29 on hivecommons/hive#27983 (hive v6): another login's lane worker
// reported that it would not push to the author's branch, and the hive took the
// pull request from every worker and asked the owner, while the author's relays
// were connected and could push it (hivecommons/hive#27988).
func TestNotWritableReportBindsOnlyItsReporter(t *testing.T) {
	for _, tc := range []struct {
		name, holder, outcome string
		want                  fixTake
	}{
		{"another login could not push", "farm#w1", clankerLaneOutcomeNotWritable, fixTakeLent},
		{"this login could not push", "reader#w1", clankerLaneOutcomeNotWritable, fixTakeNo},
		{"another login says superseded", "farm#w1", clankerLaneOutcomeSuperseded, fixTakeNo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLentPushHub(t, config.FixLentPushAlways)
			it := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)}
			if !lp.srv.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{Outcome: tc.outcome, Holder: tc.holder, HeadSHA: it.HeadSHA}) {
				t.Fatal("not recorded")
			}
			if got := lp.hub.takeableFixes(lp.reader, []fixqueue.Item{it})[it.Key()]; got != tc.want {
				t.Fatalf("take = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("the owner is not asked while the author's relay is connected", func(t *testing.T) {
		hub, s, _ := reworkHub(t)
		it := findingPR()
		it.Author = "alice"
		claims := s.clankerLaneClaims()
		if !claims.recordNoWork(it.Repo, it.Number, clankerLaneNoWork{Outcome: clankerLaneOutcomeNotWritable, Holder: "farm#w1", HeadSHA: it.Head}) {
			t.Fatal("not recorded")
		}
		if got := s.simplePRFinding(it, claims); got == "" {
			t.Fatal("with the author away the owner must be asked")
		}
		fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
		if got := s.simplePRFinding(it, claims); got != "" {
			t.Fatalf("with the author's relay connected: finding = %q, want none", got)
		}
	})
}

// Observed 2026-12-29 on hivecommons/quorum#462 (hive v6): while the author's
// relay was connected, the login that had reported it could not push was granted
// the same head again and again, and the five-turn limit never held
// (hivecommons/hive#28233). Every other worker is still offered it.
func TestNotWritableReporterIsNotHandedTheHeadAgain(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	simpleMode(s, true)
	claims := s.clankerLaneClaims()
	if !claims.recordNoWork(oneFixerRepo, oneFixerPR, clankerLaneNoWork{Outcome: clankerLaneOutcomeNotWritable,
		Holder: laneClaimHolder(oneFixerFarm, oneFixerWorker), HeadSHA: "aaa"}) {
		t.Fatal("not recorded")
	}
	author := laneReworkScanner(hub, laneReworkAuthor)
	// The fixture's other rows stay out of the author's hand-out.
	s.deps.Config.Hub.ContributeQueueHold = []string{
		"hivecommons/hive#25460", "hivecommons/hive#25500", "hivecommons/hive#25600", "hivecommons/hive#25813",
	}

	var page struct {
		Items    []clankerRoleWorkItem     `json:"items"`
		Withheld []clankerRoleWorkWithheld `json:"withheld"`
	}
	listing := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", oneFixerFarm)
	if err := json.Unmarshal(listing.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode listing: %v (body %s)", err, listing.Body.String())
	}
	isHead := func(n int) bool { return n == oneFixerPR }
	if slices.ContainsFunc(page.Items, func(i clankerRoleWorkItem) bool { return isHead(i.Number) }) ||
		!slices.ContainsFunc(page.Withheld, func(w clankerRoleWorkWithheld) bool {
			return isHead(w.Number) && w.Filtered == filterReworkCannotPush
		}) {
		t.Fatalf("reporter's page = %+v, want #%d withheld as %s", page, oneFixerPR, filterReworkCannotPush)
	}
	if _, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); body["status"] != "not_in_lane" || body["withheld_reason"] != filterReworkCannotPush {
		t.Fatalf("reporter's claim = %v, want not_in_lane/%s", body, filterReworkCannotPush)
	}
	if got := s.simplePRFinding(simplePR(func(it *StageTrackerItem) { it.Author = laneReworkAuthor }), claims); got != "" {
		t.Fatalf("finding = %q, want the owner not asked while another worker may take it", got)
	}
	if msg, filtered := hub.selectLaneReworkTask(author, laneReworkLate); msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("author's relay got %+v (filtered %v), want #%d", msg, filtered, oneFixerPR)
	}
}

// Another login that never reported is granted the head its reporter is refused
// (hivecommons/hive#28233).
func TestNotWritableHeadGoesToAnotherWorker(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	simpleMode(s, true)
	if !s.clankerLaneClaims().recordNoWork(oneFixerRepo, oneFixerPR, clankerLaneNoWork{Outcome: clankerLaneOutcomeNotWritable,
		Holder: laneClaimHolder(oneFixerFarm, oneFixerWorker), HeadSHA: "aaa"}) {
		t.Fatal("not recorded")
	}
	laneReworkScanner(hub, laneReworkAuthor) // connected, so nobody is asked
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", laneReworkOther,
		map[string]any{"role": "scanner", "repo": oneFixerRepo, "number": oneFixerPR, "instance": "other-w1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("another login's claim = %d %s, want it granted", rec.Code, rec.Body.String())
	}
}

// The board keeps the lane's no-progress line in the simple workflow.
func TestNoProgressLineStaysInTheSimpleWorkflow(t *testing.T) {
	s := noProgressFixtureServer(t)
	simpleMode(s, true)
	claims := s.clankerLaneClaims()
	noProgressTurn(t, claims, "clubanderson#farm-1", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	noProgressTurn(t, claims, "clubanderson#farm-2", noProgressFixtureHead, clankerLaneOutcomeCompleted, "")
	row := noProgressFixtureRow(true)
	row.Adoption = &StageTrackerAdoption{Text: "author-owned"}
	s.stageTrackerApplyLaneNoProgress(&row)
	if row.Adoption.LaneNoProgress == "" {
		t.Fatal("the row lost its no-progress line")
	}
}

// A parked pull request is offered for its conflict: once its turns are spent a
// "may not push" report binds every login, although the count starts over
// (hivecommons/hive#28233).
func TestNotWritableHeadWithSpentTurnsIsOfferedToNobody(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	simpleMode(s, true)
	claims := s.clankerLaneClaims()
	if !claims.recordNoWork(oneFixerRepo, oneFixerPR, clankerLaneNoWork{Outcome: clankerLaneOutcomeNotWritable,
		Holder: laneClaimHolder(oneFixerFarm, oneFixerWorker), HeadSHA: "aaa"}) {
		t.Fatal("not recorded")
	}
	laneReworkScanner(hub, laneReworkAuthor)
	it := simplePR(func(it *StageTrackerItem) {
		it.Stage, it.Modifiers = stagelabels.NeedsDecision.Number(), []string{modNeedsHuman}
		it.Labels, it.ConflictsWithBase = []string{config.DefaultNeedsHumanLabel}, true
	})
	if got := s.simplePRFinding(it, claims); got != "" {
		t.Fatalf("before the limit: finding = %q, want none", got)
	}
	key := stagelabels.Key(oneFixerRepo, oneFixerPR)
	s.stageStore.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, At: time.Now(),
		Count: config.SimpleWorkflowMaxUnmovedTurns, PushChecked: true})
	s.simpleParkUnmoved(t.Context(), it, s.stageStore, time.Now())
	if rec, _ := s.stageStore.Get(key); rec.ReworkRequeue.Count != 0 {
		t.Fatalf("turn count = %d, want it started over", rec.ReworkRequeue.Count)
	}
	if got := s.simplePRFinding(it, claims); got == "" {
		t.Fatal("after the limit the head is offered again")
	}
}

// A second login's report does not forget the first.
func TestNotWritableReportsAccumulate(t *testing.T) {
	_, s, _ := reworkHub(t)
	claims := s.clankerLaneClaims()
	for _, rec := range []clankerLaneNoWork{
		{Outcome: clankerLaneOutcomeNotWritable, Holder: "farm#w1"},
		{Outcome: clankerLaneOutcomeNoWorkNeeded, Holder: "third#w1"}, // a different report in between
		{Outcome: clankerLaneOutcomeNotWritable, Holder: "other#w1"},
	} {
		rec.HeadSHA = "abc"
		if !claims.recordNoWork("org/r", 7, rec) {
			t.Fatal("not recorded")
		}
	}
	rec, _ := claims.noWorkAtHead("org/r", 7, "abc")
	for login, want := range map[string]bool{"farm": false, "other": false, "third": true} {
		if got := notWritableByAnother(rec, login); got != want {
			t.Errorf("notWritableByAnother(%s) = %v, want %v", login, got, want)
		}
	}
}
