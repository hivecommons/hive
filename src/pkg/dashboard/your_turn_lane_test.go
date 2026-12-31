package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
)

func ytDecode(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
}

func ytItem(number int, kind, revision string, asks bool, labels ...string) StageTrackerItem {
	it := StageTrackerItem{Repo: adjTestRepo, Number: number, Kind: kind, Title: "t", Author: "anybody", Labels: labels,
		Simple: &StageTrackerSimple{NeedsDecision: asks, Why: "Approve this?"}}
	if kind == "pr" {
		it.Head = revision
	} else {
		it.bodyDigest = revision
	}
	return it
}

// ytBoard hands the lane a finished board.
func ytBoard(s *Server, items ...StageTrackerItem) {
	s.observeYourTurn(&StageTrackerResponse{Items: items}, time.Now())
}

func ytList(t *testing.T, s *Server, query string) (numbers []int, resp clankerRoleWorkResponse) {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=adjudicator"+query, "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	ytDecode(t, rec, &resp)
	for _, it := range resp.Items {
		numbers = append(numbers, it.Number)
	}
	return numbers, resp
}

const ytAsk = "&instance=w1&sources=your_turn"

// The lane is the board's own asking set: every kind, every author, with or
// without needs-human, and nothing else.
func TestYourTurnLaneIsTheBoardsAskingSet(t *testing.T) {
	s, _ := recServer(t)
	board := []StageTrackerItem{ytItem(70, "pr", recHead, true), ytItem(71, "issue", "d1", true, "needs-human"),
		ytItem(72, "pr", "h2", false, "needs-human"), ytItem(73, "issue", "d3", true), ytItem(74, "issue", "d4", false)}
	ytBoard(s, board...)
	var want []int
	for _, it := range board {
		if it.Simple.NeedsDecision {
			want = append(want, it.Number)
		}
	}
	got, resp := ytList(t, s, ytAsk)
	slices.Sort(got)
	if !slices.Equal(got, want) || resp.OfferableTotal != len(want) {
		t.Fatalf("lane = %v (total %d), want the asking rows %v", got, resp.OfferableTotal, want)
	}
	for _, it := range resp.Items {
		if it.Source != string(clankerLaneYourTurn) || it.ItemID == "" || it.Revision == "" || it.ItemType == "" || it.Ask == "" {
			t.Fatalf("item lacks what a recommendation must name: %+v", it)
		}
	}
	// A worker that does not name the source keeps the lane it knows.
	if got, resp := ytList(t, s, "&instance=w1&sources=adjudication_queue"); len(got) != 0 || resp.OfferableTotal != 0 {
		t.Fatalf("an older worker was handed %v (total %d)", got, resp.OfferableTotal)
	}
	low := adjTestLevel - 1
	s.deps.Config.ACMMLevel = &low
	if got, _ := ytList(t, s, ytAsk); len(got) != 0 {
		t.Fatalf("a dormant lane lists %v", got)
	}
}

// One recommendation per revision, and a new revision asks again.
func TestYourTurnAskedOncePerRevision(t *testing.T) {
	s, _ := recServer(t)
	ytBoard(s, ytItem(70, "pr", recHead, true))
	if rec := adjPost(t, s, "claim", "alice", 70, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	recStored(t, s, nil)
	if rec := adjPost(t, s, "release", "alice", 70, map[string]any{"outcome": "completed"}); rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	got, resp := ytList(t, s, ytAsk)
	if len(got) != 0 || len(resp.Withheld) != 1 || resp.Withheld[0].Reason != withheldReasonRecommended {
		t.Fatalf("after a recommendation the lane lists %v, withheld %+v", got, resp.Withheld)
	}
	if rec := adjPost(t, s, "claim", "alice", 70, nil); rec.Code == http.StatusOK {
		t.Fatal("the same revision was handed out again")
	}
	ytBoard(s, ytItem(70, "pr", "bbbb", true))
	if got, _ := ytList(t, s, ytAsk); !slices.Equal(got, []int{70}) {
		t.Fatalf("a new revision is not asked about: %v", got)
	}
}

func TestYourTurnWaitsForChecksAndReview(t *testing.T) {
	s, _ := recServer(t)
	running, reviewing := ytItem(70, "pr", recHead, true), ytItem(71, "pr", "h1", true)
	running.CIActivity = &StageTrackerActivity{Head: recHead, ChecksPending: []string{"test"}}
	reviewing.ReviewActivity = &StageTrackerActivity{Head: "h1", Active: true}
	queued := ytItem(72, "pr", "h2", true)
	queued.CIActivity = &StageTrackerActivity{Head: "h2", ChecksPending: []string{"tide"}}
	ytBoard(s, running, reviewing, queued)
	got, resp := ytList(t, s, ytAsk)
	var why []string
	for _, w := range resp.Withheld {
		why = append(why, w.Reason)
	}
	if !slices.Equal(got, []int{72}) || !slices.Equal(why, []string{withheldReasonChecksRunning, withheldReasonReviewRunning}) {
		t.Fatalf("offered %v, withheld %v", got, why)
	}
	for _, w := range resp.Withheld {
		if w.Filtered != filterExcluded || w.Short == "" || w.Short == w.Reason || w.Detail == "" {
			t.Fatalf("withheld row does not speak the shared vocabulary: %+v", w)
		}
	}
}

// TestYourTurnWithheldReasonsAreRegistered pins the lane to the one registered
// withheld vocabulary, the fixing lane's rule: every code the lane can emit has
// its operator sentence, its tag, a short phrase in words and a relay filtered
// key. The completeness rules over withheldReasonLabels cannot see a lane's
// private list, which is how the four once fell through withheldFilteredKey to
// the claimed_by_pr default and carried a full sentence where the wire
// documents a clause.
func TestYourTurnWithheldReasonsAreRegistered(t *testing.T) {
	for _, reason := range yourTurnWithheldReasons {
		// The in-pod adjudicator's hold is the one in-flight-class code the
		// lane emits: the hive's own adjudicator actively holds the item for
		// its hold window, the same class a live claim is, while the other
		// four say the row is not offered at all at this revision.
		want := filterExcluded
		if reason == withheldReasonInPodAdjudicator {
			want = filterInFlight
		}
		if got := withheldFilteredKey(reason); got != want {
			t.Errorf("withheldFilteredKey(%q) = %q, want %q", reason, got, want)
		}
		if short := withheldShortPhrase(AdmissionWithheldItem{Reason: reason}); short == "" || short == reason {
			t.Errorf("reason %q short = %q, want a clause", reason, short)
		}
		if label := withheldReasonLabel(reason); label == "" || label == reason {
			t.Errorf("reason %q has no operator sentence in withheldReasonLabels", reason)
		}
		if tag := withheldReasonTags[reason]; tag == "" {
			t.Errorf("reason %q has no tag in withheldReasonTags", reason)
		}
	}
}

// A turn on such an item holds back no fixer and no reviewer, and no verdict
// is accepted for it.
func TestYourTurnClaimWritesNothing(t *testing.T) {
	s, _ := recServer(t) // fails the test when anything is written to the forge
	ytBoard(s, ytItem(70, "pr", recHead, true))
	if rec := adjPost(t, s, "claim", "alice", 70, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	if fixes := s.clankerLaneClaims().liveFixClaims(); len(fixes) != 0 {
		t.Fatalf("the turn counts as a fix: %+v", fixes)
	}
	if blocker, _ := s.reviewAdjudicationConflict(clankerLaneReviewQueue, adjTestRepo, 70); blocker != nil {
		t.Fatalf("the turn holds a review back: %+v", blocker)
	}
	for _, outcome := range []string{"de-escalate", "repair", "recommend-close"} {
		if rec := adjPost(t, s, "release", "alice", 70, map[string]any{"outcome": outcome, "reason": "x"}); rec.Code != http.StatusConflict {
			t.Fatalf("a %s verdict on it = %d, want 409", outcome, rec.Code)
		}
	}
	recStored(t, s, nil)
}

func TestYourTurnShadowMode(t *testing.T) {
	s, _ := recServer(t)
	recStored(t, s, nil)
	got := recShown(s, recRow(recHead, true))
	if got == nil || !got.Shadow || got.Says != "The adjudicator would recommend: approve." {
		t.Fatalf("in shadow mode the row shows %+v", got)
	}
	off := false
	s.deps.Config.Hub.AdjudicatorShadowMode = &off
	if got := recShown(s, recRow(recHead, true)); got == nil || got.Shadow || got.Says != "The adjudicator recommends: approve." {
		t.Fatalf("out of shadow mode the row shows %+v", got)
	}
}

// What a person then decides is recorded beside the recommendation.
func TestYourTurnTrackRecord(t *testing.T) {
	s, _ := recServer(t)
	ytBoard(s, ytItem(70, "pr", recHead, true))
	recStored(t, s, nil)
	s.adjudicatorNoteDecision(adjTestRepo, 70, OperatorAction{Action: operatorActionWatch, Actor: "sam", At: time.Now(), Outcome: operatorActionOutcomeApplied})
	s.adjudicatorNoteDecision(adjTestRepo, 70, OperatorAction{Action: operatorActionGiveDirection, Actor: "sam", At: time.Now(), Outcome: operatorActionOutcomeFailed})
	s.adjudicatorNoteDecision(adjTestRepo, 70, OperatorAction{Action: operatorActionQueueMerge, Actor: "sam", At: time.Now(), Outcome: operatorActionOutcomeApplied})
	rr := httptest.NewRecorder()
	s.handleAdjudicatorTrackRecord(rr, httptest.NewRequest(http.MethodGet, "/api/adjudicator/track-record?days=1", nil))
	var out adjudicatorTrackRecord
	ytDecode(t, rr, &out)
	if !out.ShadowMode || out.Total.Made != 1 || out.Total.Accepted != 1 || out.Total.Overridden != 0 || out.Lane.TargetWaitSeconds != int64(adjudication.TargetWait/time.Second) {
		t.Fatalf("track record = %+v", out)
	}
}

func TestYourTurnFacts(t *testing.T) {
	s, f := recServer(t)
	f.change.Checks = append(f.change.Checks, adjudication.CheckResult{Name: "coverage", State: adjudication.CheckCancelled})
	get := func(role string) (*httptest.ResponseRecorder, adjudicatorFacts) {
		rec := roleWorkGet(t, s, "/api/contribute/role-work/facts?role="+role+"&repo="+adjTestRepo+"&id="+recID, "alice")
		var out adjudicatorFacts
		if rec.Code == http.StatusOK {
			ytDecode(t, rec, &out)
		}
		return rec, out
	}
	if rec, out := get("adjudicator"); rec.Code != http.StatusOK || len(out.Facts.Checks) != 2 || len(out.Refusals) != 1 || out.Refusals[0].Fact != adjudication.FactCheckCancelled {
		t.Fatalf("facts = %d %+v", rec.Code, out)
	}
	if rec, _ := get("reviewer"); rec.Code != http.StatusForbidden {
		t.Fatalf("a reviewer read the facts: %d", rec.Code)
	}
	f.row.Simple.NeedsDecision = false
	if rec, _ := get("adjudicator"); rec.Code != http.StatusConflict {
		t.Fatalf("facts of an item that asks nobody = %d, want 409", rec.Code)
	}
}

// An empty listing is answered when an item starts asking, not at the next poll.
func TestYourTurnListingWaitsForAnAsk(t *testing.T) {
	s, _ := recServer(t)
	ytBoard(s)
	go func() {
		// A deliberate sequencing wait with no signal to wait on: the ask has
		// to land after the listing starts holding it open, and the handler
		// exposes no hook for "now waiting", so only this delay keeps the
		// hold-open path — not the immediate empty answer — under test.
		time.Sleep(50 * time.Millisecond)
		ytBoard(s, ytItem(70, "pr", recHead, true))
	}()
	start := time.Now()
	got, resp := ytList(t, s, ytAsk+"&wait=20")
	if !slices.Equal(got, []int{70}) || !resp.Waited || time.Since(start) > yourTurnRecheck {
		t.Fatalf("listing = %v, waited %v, after %s", got, resp.Waited, time.Since(start))
	}
}

// A worker that reads an item for a recommendation is no holder of it. The
// board row is the same as with nobody there, at every stage the holder rule
// speaks for, so it keeps asking and "Let hive decide", which answers from the
// row, does what it did before (hivecommons/hive#28793).
func TestYourTurnReaderChangesNothingOnTheRow(t *testing.T) {
	now := time.Now().UTC()
	const repo, number = "hivecommons/hive", 25460
	row := func(stage int, there func(*Server)) string {
		s, store, status := liveHolderFixture(t, now, number, stage, false, there)
		resp := s.buildStageTracker(status, store, now)
		for _, it := range resp.Items {
			if it.Number == number {
				out, err := json.Marshal(it)
				if err != nil {
					t.Fatal(err)
				}
				return string(out)
			}
		}
		t.Fatal("the row is not on the board")
		return ""
	}
	present := func(source, kind string) func(*Server) {
		return func(s *Server) {
			s.clankerLaneClaims().Claim("adjudicator", repo, number, source, "alice#w1")
			s.workerPresence().Announce("alice", "adjudicator", "w1", []externalWorkerPresenceItem{{Repo: repo, Number: number, Kind: kind, State: "working"}}, true, time.Minute)
		}
	}
	for _, stage := range []int{trackerNumberFixing, trackerNumberReturned} {
		nobody := row(stage, func(*Server) {})
		if got := row(stage, present(string(clankerLaneYourTurn), clankerItemKindRecommendation)); got != nobody {
			t.Errorf("stage %d: a reader changed the row\n got %s\nwant %s", stage, got, nobody)
		}
		if got := row(stage, present(string(clankerLaneAdjudication), "adjudication")); got == nobody {
			t.Errorf("stage %d: a worker that may push changed nothing, so this test proves nothing", stage)
		}
	}
}
