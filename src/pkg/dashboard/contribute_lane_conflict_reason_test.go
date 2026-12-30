package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// livePR makes the hub read every pull request as mergeable_state state.
func livePR(hub *ContributeWSHub, state string, err error) {
	hub.fixPRReadHook = func(_ context.Context, _ string, number int) (*gh.PullRequest, error) {
		if err != nil {
			return nil, err
		}
		return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr(hiveReworkHead(number))}, MergeableState: gh.Ptr(state)}, nil
	}
}

// editListedPR changes one listed pull request of the test server.
func editListedPR(t *testing.T, s *Server, number int, edit func(*ghpkg.PullRequest)) {
	t.Helper()
	s.statusMu.RLock()
	next := *s.status
	s.statusMu.RUnlock()
	next.Repos = append([]FrontendRepo{}, next.Repos...)
	prs, found := append([]any{}, next.Repos[0].OpenPrs...), false
	for i := range prs {
		if fp, ok := prs[i].(FrontendPR); ok && fp.Number == number {
			edit(&fp.PullRequest)
			prs[i], found = fp, true
		}
	}
	if !found {
		t.Fatalf("setup: #%d is not listed", number)
	}
	next.Repos[0].OpenPrs = prs
	s.statusMu.Lock()
	s.status = &next
	s.statusMu.Unlock()
	hiveReworkRefreshBoard(s)
}

// hivecommons/hive#28105: the relay path dropped a pull request whose conflict
// was gone, and a scanner worker was handed the same one seconds later.
func TestLaneClaimIsRefusedOnceItsOnlyConflictCleared(t *testing.T) {
	red := func(pr *ghpkg.PullRequest) { pr.CIStatus, pr.FailingChecks = "failure", []string{"unit"} }
	changes := func(pr *ghpkg.PullRequest) {
		pr.Protection = &ghpkg.ProtectionFacts{ChangesRequestedBy: []string{"owner"}}
	}
	for _, tc := range []struct {
		name    string
		number  int
		state   string
		err     error
		edit    func(*ghpkg.PullRequest)
		refused bool
	}{
		{name: "conflict cleared", number: hiveReworkConflict, state: "clean", refused: true},
		{name: "conflict cleared, checks still pending", number: hiveReworkConflict, state: "blocked", refused: true},
		{name: "still conflicts", number: hiveReworkConflict, state: "dirty"},
		{name: "GitHub is still computing", number: hiveReworkConflict, state: "unknown"},
		{name: "GitHub cannot be read", number: hiveReworkConflict, err: errors.New("boom")},
		{name: "a check is red too", number: hiveReworkConflict, state: "clean", edit: red},
		{name: "changes are requested too", number: hiveReworkConflict, state: "clean", edit: changes},
		{name: "never was a conflict", number: hiveReworkRedCheck, state: "clean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := hiveReworkTestServer(t, nil)
			simpleMode(s, true)
			if tc.edit != nil {
				editListedPR(t, s, tc.number, tc.edit)
			}
			livePR(hub, tc.state, tc.err)
			code, body := oneFixerLaneClaim(t, s, oneFixerWorker, tc.number)
			if !tc.refused {
				if code != http.StatusOK || body["status"] != "claimed" {
					t.Fatalf("claim = %d %v, want it handed out", code, body)
				}
				return
			}
			if code != http.StatusConflict || body["status"] != "not_in_lane" || body["withheld_reason"] != laneRefusalConflictCleared || body["reason"] == "" {
				t.Fatalf("claim = %d %v, want it refused with %s", code, body, laneRefusalConflictCleared)
			}
			if _, held := s.clankerLaneClaims().claimRecord("scanner", oneFixerRepo, tc.number); held {
				t.Fatal("the refused claim is held")
			}
		})
	}
}

// The worker that already holds the pull request renews: it may have resolved
// the conflict itself.
func TestLaneRenewalIsNotRefusedWhenTheConflictClears(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	livePR(hub, "dirty", nil)
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkConflict); code != http.StatusOK {
		t.Fatalf("claim = %d %v", code, body)
	}
	livePR(hub, "clean", nil)
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkConflict); code != http.StatusOK || body["status"] != "renewed" {
		t.Fatalf("renewal = %d %v, want renewed", code, body)
	}
}

// A row another worker holds is refused as held, whatever its conflict: nothing
// is handed out, so the claim does not read GitHub.
func TestLaneClaimOnAHeldRowDoesNotRecheckTheConflict(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	livePR(hub, "dirty", nil)
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkConflict); code != http.StatusOK {
		t.Fatalf("claim = %d %v", code, body)
	}
	livePR(hub, "clean", nil)
	if code, body := oneFixerLaneClaim(t, s, "farm-w2", hiveReworkConflict); code != http.StatusConflict || body["status"] != "held" {
		t.Fatalf("second worker's claim = %d %v, want held", code, body)
	}
}

// A conflict that clears during the turn leaves the worker nothing to do. Its
// report is no finding about the pull request, so nobody is asked about it.
func TestNothingToChangeIsNoFindingOnceTheConflictCleared(t *testing.T) {
	for _, tc := range []struct {
		name, after string
		edit        func(*ghpkg.PullRequest)
		recorded    bool
	}{
		{name: "conflict cleared", after: "clean"},
		{name: "still conflicts", after: "dirty", recorded: true},
		{name: "a check went red", after: "unstable", recorded: true, edit: func(pr *ghpkg.PullRequest) {
			pr.CIStatus, pr.FailingChecks = "failure", []string{"unit"}
		}},
		{name: "a check was cut off", after: "clean", recorded: true, edit: func(pr *ghpkg.PullRequest) {
			pr.CIActivity = &ghpkg.PRCIActivity{Head: pr.HeadSHA, Checks: []ghpkg.PRActivityCheck{
				{Name: "unit", State: "completed", Conclusion: "cancelled"},
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := hiveReworkTestServer(t, nil)
			simpleMode(s, true)
			livePR(hub, "unknown", nil)
			if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkConflict); code != http.StatusOK {
				t.Fatalf("claim = %d %v", code, body)
			}
			livePR(hub, tc.after, nil)
			if tc.edit != nil {
				editListedPR(t, s, hiveReworkConflict, tc.edit)
			}
			rec := roleWorkPost(t, s, "/api/contribute/role-work/release", oneFixerFarm, map[string]any{
				"role": "scanner", "repo": oneFixerRepo, "number": hiveReworkConflict, "instance": oneFixerWorker,
				"outcome": clankerLaneOutcomeNoWorkNeeded, "reason": "the conflict was already resolved",
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
			}
			if _, got := s.clankerLaneClaims().noWorkAtHead(oneFixerRepo, hiveReworkConflict, hiveReworkHead(hiveReworkConflict)); got != tc.recorded {
				t.Fatalf("finding recorded = %v, want %v", got, tc.recorded)
			}
			if tc.recorded {
				return
			}
			var body struct {
				NoWork map[string]any `json:"no_work"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode release answer: %v", err)
			}
			if got := body.NoWork; got["resolution"] != laneRefusalConflictCleared || got["withheld"] != false || got["head_sha"] != hiveReworkHead(hiveReworkConflict) {
				t.Fatalf("no_work = %v, want %s at the head read, not withheld", got, laneRefusalConflictCleared)
			}
		})
	}
}

// The same report from a relay, which is handed a pull request while GitHub is
// still computing whether it can merge.
func TestRelayNothingToChangeIsNoFindingOnceTheConflictCleared(t *testing.T) {
	for state, recorded := range map[string]bool{"clean": false, "dirty": true} {
		t.Run(state, func(t *testing.T) {
			s, hub := laneReworkTestServer(t, nil)
			hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return fixPushNone, true }
			livePR(hub, state, nil)
			relay := laneReworkScanner(hub, laneReworkAuthor)
			relay.mu.Lock()
			relay.fixTasks = map[string]*WSTaskAssign{"fix-test": {TaskID: "fix-test", FixPRs: []WSFixPR{{
				Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: "aaa", Reason: reworkReasonNeedsRebaseLabel,
			}}}}
			relay.mu.Unlock()
			hub.completeFixTaskFrame(relay, WSMessage{TaskID: "fix-test", Verdict: completionVerdictNoWorkNeeded, VerdictReason: "already rebased"})
			hub.fixPushChecks.Wait()
			if _, got := s.clankerLaneClaims().noWorkAtHead(oneFixerRepo, oneFixerPR, ""); got != recorded {
				t.Fatalf("finding recorded = %v, want %v", got, recorded)
			}
		})
	}
}
