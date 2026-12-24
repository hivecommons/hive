package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// hivecommons/hive#26540: the lane's work file lags the forge by minutes, so a
// ruled-on or merged pull request stayed on offer and collected a verdict
// comment from every worker that took it.

func adjRowAt(number int, head string) scheduler.ReviewerLaneRow {
	row := adjRow(number)
	row.HeadSHA = head
	return row
}

// adjForge is the fake forge's answer about the pull request.
type adjForge struct {
	open bool
	head string
	err  error
}

func adjSetForge(t *testing.T, head string) *adjForge {
	t.Helper()
	f := &adjForge{open: true, head: head}
	orig := adjudicationPullStateFunc
	t.Cleanup(func() { adjudicationPullStateFunc = orig })
	adjudicationPullStateFunc = func(context.Context, string, int) (bool, string, error) { return f.open, f.head, f.err }
	return f
}

func adjBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func adjClaim(t *testing.T, s *Server, number int) {
	t.Helper()
	if rec := adjPost(t, s, "claim", "alice", number, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

func adjRule(t *testing.T, s *Server, number int) {
	t.Helper()
	adjClaim(t, s, number)
	if rec := adjPost(t, s, "release", "alice", number, adjVerdict); rec.Code != http.StatusOK {
		t.Fatalf("verdict = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

func adjWantRefusedClaim(t *testing.T, s *Server, number int, withheld string) {
	t.Helper()
	rec := adjPost(t, s, "claim", "alice", number, nil)
	if out := adjBody(t, rec); rec.Code != http.StatusConflict || out["status"] != "not_in_lane" || out["withheld_reason"] != withheld {
		t.Fatalf("claim = %d %v, want 409 not_in_lane %s", rec.Code, out, withheld)
	}
}

func adjWantWithheld(t *testing.T, s *Server, number int) {
	t.Helper()
	resp := adjList(t, s, "alice")
	if len(resp.Items) != 0 || resp.OfferableTotal != 0 || len(resp.Withheld) != 1 ||
		resp.Withheld[0].Number != number || resp.Withheld[0].Reason != withheldReasonAdjudicated ||
		resp.Withheld[0].Short != "already adjudicated" {
		t.Fatalf("lane = items %+v withheld %+v, want #%d withheld as adjudicated", resp.Items, resp.Withheld, number)
	}
}

var adjVerdict = map[string]any{"outcome": "de-escalate", "reason": "flake in the cache job"}

// With the work file unchanged, a verdict takes the head out of the lane at
// once, for the farm and the in-pod adjudicator, and a restarted hive agrees.
// A new head is offered again.
func TestAdjudicationOneRulingPerHead(t *testing.T) {
	row := adjRowAt(60, "aaa")
	s, delivered := adjudicationTestServer(t, row)
	forge := adjSetForge(t, "aaa")
	if s.adjudicationFarmClaimed(adjTestRepo, 60) {
		t.Fatal("an unruled pull request is hidden from the in-pod adjudicator")
	}
	adjRule(t, s, 60)
	adjWantWithheld(t, s, 60)
	adjWantRefusedClaim(t, s, 60, withheldReasonAdjudicated)
	if !s.adjudicationFarmClaimed(adjTestRepo, 60) {
		t.Fatal("a ruled-on head is still handed to the in-pod adjudicator")
	}

	restarted, _ := adjudicationTestServer(t, row)
	adjWantWithheld(t, restarted, 60)
	adjWantRefusedClaim(t, restarted, 60, withheldReasonAdjudicated)
	if len(*delivered) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(*delivered))
	}

	forge.head = "bbb"
	s, delivered = adjudicationTestServer(t, adjRowAt(60, "bbb"))
	if resp := adjList(t, s, "alice"); len(resp.Items) != 1 {
		t.Fatalf("a new head is not offered: %+v", resp)
	}
	adjRule(t, s, 60)
	if len(*delivered) != 1 {
		t.Fatalf("deliveries on the new head = %d, want 1", len(*delivered))
	}
}

// A repair moves the head before its verdict arrives. The work file still
// names the head from before the push; that is not a new head.
func TestAdjudicationRepairedHeadStaysRuled(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRowAt(61, "aaa"))
	forge := adjSetForge(t, "aaa")
	adjClaim(t, s, 61)
	forge.head = "bbb"
	if rec := adjPost(t, s, "release", "alice", 61, map[string]any{"outcome": "repair", "reason": "fixed"}); rec.Code != http.StatusOK {
		t.Fatalf("verdict = %d %s", rec.Code, rec.Body.String())
	}
	adjWantWithheld(t, s, 61)
	adjWantRefusedClaim(t, s, 61, withheldReasonAdjudicated)
	forge.head = "ccc"
	if _, ruled := s.adjudicationRuled(adjTestRepo, 61, "ccc"); ruled {
		t.Fatal("a push after the repair is still covered by the ruling")
	}
}

// A needs-human recorded after the verdict reopens the head, but only once
// the work file has been written since.
func TestAdjudicationFreshEscalationReopensTheHead(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRowAt(62, "aaa"))
	adjSetForge(t, "aaa")
	adjRule(t, s, 62)

	origLedger, origListed := ownershipEscalationLedgerPath, adjudicationListedAtFunc
	t.Cleanup(func() { ownershipEscalationLedgerPath, adjudicationListedAtFunc = origLedger, origListed })
	ownershipEscalationLedgerPath = filepath.Join(t.TempDir(), "ledger.json")
	setEscalated := func(at time.Time) {
		t.Helper()
		data := fmt.Sprintf(`{"%s#62":{"red_shas":[],"escalated":true,"label_applied":true,"label_applied_at":%q}}`, adjTestRepo, at.Format(time.RFC3339Nano))
		if err := os.WriteFile(ownershipEscalationLedgerPath, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	listed := now.Add(3 * time.Hour)
	adjudicationListedAtFunc = func() time.Time { return listed }

	setEscalated(now.Add(-time.Hour))
	adjWantWithheld(t, s, 62)
	setEscalated(now.Add(time.Hour))
	listed = now.Add(time.Minute)
	adjWantWithheld(t, s, 62)
	listed = now.Add(3 * time.Hour)
	if resp := adjList(t, s, "alice"); len(resp.Items) != 1 {
		t.Fatalf("a freshly escalated head is not offered: %+v", resp)
	}
}

// A closed pull request is not listed when the hive knows, is refused on a
// claim when only the forge knows, and gets no verdict when it closed during
// the turn.
func TestAdjudicationClosedPullRequest(t *testing.T) {
	s, delivered := adjudicationTestServer(t, adjRowAt(63, "aaa"))
	forge := adjSetForge(t, "aaa")

	s.contributeHub.prOpenFn = func(string, int) (bool, bool) { return false, true }
	if resp := adjList(t, s, "alice"); len(resp.Items) != 0 || resp.LaneTotal != 0 {
		t.Fatalf("a closed pull request is listed: %+v", resp)
	}
	adjWantRefusedClaim(t, s, 63, adjudicationRefusalClosed)
	if !s.adjudicationFarmClaimed(adjTestRepo, 63) {
		t.Fatal("a closed pull request is still handed to the in-pod adjudicator")
	}
	s.contributeHub.prOpenFn = func(string, int) (bool, bool) { return false, false }

	adjClaim(t, s, 63)
	forge.open = false
	rec := adjPost(t, s, "release", "alice", 63, adjVerdict)
	if out := adjBody(t, rec); rec.Code != http.StatusConflict || out["reason_code"] != adjudicationRefusalClosed || out["status"] != clankerLaneStatusItemGone {
		t.Fatalf("verdict on a merged pull request = %d %v, want 409 %s", rec.Code, out, adjudicationRefusalClosed)
	}
	if len(*delivered) != 0 {
		t.Fatalf("a merged pull request got a verdict: %+v", *delivered)
	}
	if _, live := s.clankerLaneClaims().liveClaim("adjudicator", adjTestRepo, 63); live {
		t.Fatal("the refused verdict kept a claim nobody can use")
	}
	// The forge read is remembered, so the next listing drops the row.
	if resp := adjList(t, s, "alice"); len(resp.Items) != 0 {
		t.Fatalf("listed after the forge said closed: %+v", resp)
	}
	claims := s.clankerLaneClaims()
	if claims.adjudicationClosedNoted(adjTestRepo, 63, time.Now().Add(adjudicationClosedWindow)) {
		t.Fatal("the closed note outlived its window")
	}
	adjWantRefusedClaim(t, s, 63, adjudicationRefusalClosed)
	if resp := adjList(t, s, "alice"); len(resp.Items) != 0 {
		t.Fatalf("listed after a refused claim: %+v", resp)
	}
}

// A pull request that cannot be read is neither claimed nor ruled on.
func TestAdjudicationUnreadablePullRequest(t *testing.T) {
	s, delivered := adjudicationTestServer(t, adjRowAt(64, "aaa"))
	forge := adjSetForge(t, "aaa")
	forge.err = errors.New("forge is down")
	rec := adjPost(t, s, "claim", "alice", 64, nil)
	if out := adjBody(t, rec); rec.Code != http.StatusServiceUnavailable || out["reason_code"] != workerRouteReasonPullRequestUnreadable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("claim = %d %v, want 503 %s with Retry-After", rec.Code, out, workerRouteReasonPullRequestUnreadable)
	}
	forge.err = nil
	adjClaim(t, s, 64)
	forge.err = errors.New("forge is down")
	rec = adjPost(t, s, "release", "alice", 64, adjVerdict)
	if out := adjBody(t, rec); rec.Code != http.StatusBadGateway || out["reason_code"] != workerRouteReasonPullRequestUnreadable {
		t.Fatalf("verdict = %d %v, want 502 %s", rec.Code, out, workerRouteReasonPullRequestUnreadable)
	}
	if _, live := s.clankerLaneClaims().liveClaim("adjudicator", adjTestRepo, 64); !live || len(*delivered) != 0 {
		t.Fatalf("live=%v deliveries=%d, want the claim kept and nothing written", live, len(*delivered))
	}
}

// A second verdict on a ruled head is refused before anything is written,
// from a worker still holding a claim and from one whose claim is gone.
func TestAdjudicationSecondVerdictRefused(t *testing.T) {
	s, delivered := adjudicationTestServer(t, adjRowAt(65, "aaa"))
	adjSetForge(t, "aaa")
	adjClaim(t, s, 65)
	if !s.clankerLaneClaims().recordRuling(adjTestRepo, 65, clankerLaneRuling{HeadSHA: "aaa", Outcome: "repair", Holder: "bob"}) {
		t.Fatal("the ruling was not recorded")
	}
	for _, who := range []string{"a live claim", "no claim"} {
		rec := adjPost(t, s, "release", "alice", 65, adjVerdict)
		out := adjBody(t, rec)
		if rec.Code != http.StatusConflict || out["reason_code"] != withheldReasonAdjudicated || out["status"] != adjudicationStatusRuled {
			t.Fatalf("second verdict with %s = %d %v, want 409 %s", who, rec.Code, out, withheldReasonAdjudicated)
		}
		if _, live := s.clankerLaneClaims().liveClaim("adjudicator", adjTestRepo, 65); live {
			t.Fatalf("with %s: the claim outlived the refusal", who)
		}
	}
	if len(*delivered) != 0 {
		t.Fatalf("a refused verdict was written: %+v", *delivered)
	}
	if s.clankerLaneClaims().recordRuling(adjTestRepo, 66, clankerLaneRuling{Outcome: "repair"}) {
		t.Fatal("a ruling with no head was recorded; it could never lift")
	}
}

// When only the labels fail, the retry writes the labels of the first verdict
// and no second comment.
func TestAdjudicationLabelRetryPostsNoSecondComment(t *testing.T) {
	s, delivered := adjudicationTestServer(t, adjRowAt(67, "aaa"))
	adjSetForge(t, "aaa")
	record := adjudicationDeliverFunc
	adjudicationDeliverFunc = func(ctx context.Context, repo string, number int, v adjudicationVerdict) error {
		_ = record(ctx, repo, number, v)
		if len(*delivered) == 1 {
			return fmt.Errorf("%w: adding a label: refused", errAdjudicationLabelsFailed)
		}
		return nil
	}
	adjClaim(t, s, 67)
	if rec := adjPost(t, s, "release", "alice", 67, adjVerdict); rec.Code != http.StatusBadGateway {
		t.Fatalf("failed labels = %d %s, want 502", rec.Code, rec.Body.String())
	}
	if resp := adjList(t, s, "alice"); len(resp.Items) != 1 {
		t.Fatalf("an unfinished verdict left the lane: %+v", resp)
	}
	rec := adjPost(t, s, "release", "alice", 67, map[string]any{"outcome": "recommend-close", "reason": "changed my mind"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "finished_earlier_verdict") {
		t.Fatalf("retry = %d %s, want 200 finishing the first verdict", rec.Code, rec.Body.String())
	}
	first, second := (*delivered)[0].verdict, (*delivered)[1].verdict
	if second.Comment != "" || second.Outcome != first.Outcome || !slices.Equal(second.AddLabels, first.AddLabels) {
		t.Fatalf("retry wrote %+v, want only the labels of %+v", second, first)
	}
	adjWantWithheld(t, s, 67)
}

// hivecommons/hive#26348: a de-escalation that lifts needs-human is final for
// the reasons on record at that head. One that leaves the label changes
// nothing.
func TestAdjudicationDeEscalationHoldsAgainstTheStallFallback(t *testing.T) {
	const reason = "check-failing:native-queue-policy"
	for _, lifts := range []bool{true, false} {
		s, _ := adjudicationTestServer(t, adjRowAt(68, "aaa"))
		s.deps.Config.Hub.ClankerAdjudicatorLiftsNeedsHuman = lifts
		adjSetApplier(t, adjApplier{byHive: true, actor: "hive-bot"})
		adjSetForge(t, "aaa")
		s.stageStore = stagelabels.NewStore("", nil)
		key := stagelabels.Key(adjTestRepo, 68)
		s.stageStore.ObserveHead(key, "aaa", stagelabels.Fixing, reason)
		adjClaim(t, s, 68)
		if rec := adjPost(t, s, "release", "alice", 68, adjVerdict); rec.Code != http.StatusOK {
			t.Fatalf("verdict = %d %s", rec.Code, rec.Body.String())
		}
		rec, _ := s.stageStore.Get(key)
		stall := stallfallback.Evaluate(rec, reason, "aaa")
		if held := string(stall.AppliedAction) == stagelabels.StallActionNeedsHumanLifted; held != lifts {
			t.Errorf("lifts=%v: stall ledger holds the de-escalation = %v", lifts, held)
		}
		if stallfallback.Evaluate(rec, reason, "bbb").Applied {
			t.Errorf("lifts=%v: the de-escalation reaches a new head", lifts)
		}
		// Each round is its own hive: the claim ledger is shared by path.
		if err := os.Remove(clankerLaneClaimsLedgerPath()); err != nil {
			t.Fatal(err)
		}
	}
}
