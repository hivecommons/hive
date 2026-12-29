package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// reviewerFleetTestServer is the admission test server (one reviewable head for
// admissionReviewer: #1; #6 has no evidence of running checks and is offered
// too) with the same contributor also granted scanner and running n scanner
// workers. No count is set anywhere.
func reviewerFleetTestServer(t *testing.T, scanners int) *Server {
	t.Helper()
	s := reviewerLaneAdmissionTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "scanner")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: admissionReviewer, Role: "scanner"})
	for i := 0; i < scanners; i++ {
		s.workerPresence().Announce(admissionReviewer, "scanner", fmt.Sprintf("worker-%d", i), nil, true, time.Hour)
	}
	return s
}

// askFleet lets every scanner worker ask once per cycle for n cycles and
// returns how many were asked to review in the last one.
func askFleet(s *Server, login string, workers, cycles int, now *time.Time) int {
	got := 0
	for c := 0; c < cycles; c++ {
		*now = now.Add(config.DefaultReviewerFleetCheckEvery)
		got = 0
		for i := 0; i < workers; i++ {
			if a := s.reviewerFleetAssignment("scanner", login, fmt.Sprintf("host-worker-%d", i), 0, *now); a != nil && a.Role == "reviewer" {
				got++
			}
		}
	}
	return got
}

func TestReviewerFleetIdleScannersReviewWithDefaultSettings(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	if waiting, ok := s.reviewsWaitingFor(admissionReviewer); !ok || waiting != 2 {
		t.Fatalf("reviews waiting = %d (%v), want the two offerable heads only", waiting, ok)
	}
	if got := askFleet(s, admissionReviewer, 6, config.DefaultReviewerAutoscaleScaleUpCycles, &now); got != 1 {
		t.Fatalf("%d scanners asked to review for 2 waiting, want 1", got)
	}
	status := s.reviewerFleetStatus(now)
	if len(status) != 1 || status[0].Target != 1 || status[0].Lent != 1 || status[0].LastDecision.Reason == "" ||
		status[0].Roles[0].Demand != 2 || status[0].Roles[1].Serving != 6 {
		t.Fatalf("status = %+v", status)
	}
	// The backlog clears: the worker goes back to scanning.
	s.lastActionableForPRModels().PRs.Items = nil
	cycles := int(config.DefaultReviewerAutoscaleCooldown/config.DefaultReviewerFleetCheckEvery) + config.DefaultReviewerAutoscaleScaleDownCycles
	if got := askFleet(s, admissionReviewer, 6, cycles, &now); got != 0 {
		t.Fatalf("%d scanners still asked to review with nothing waiting", got)
	}
}

func TestReviewerFleetNeverAsksWithoutTheReviewerGrant(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: admissionReviewer, Role: "scanner"}}
	if got := askFleet(s, admissionReviewer, 6, 5, &now); got != 0 {
		t.Fatalf("%d scanners without a reviewer grant were asked to review", got)
	}
}

func TestReviewerFleetOwnAndUngrantedPullRequestsAreNoDemand(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	actionable := s.lastActionableForPRModels()
	kept := actionable.PRs.Items[:0]
	for _, pr := range actionable.PRs.Items {
		if pr.Number == admissionPROwn || pr.Number == admissionPROtherRepo {
			kept = append(kept, pr)
		}
	}
	actionable.PRs.Items = kept
	if len(kept) != 2 {
		t.Fatalf("fixture changed: %d heads kept", len(kept))
	}
	if got := askFleet(s, admissionReviewer, 6, 5, &now); got != 0 {
		t.Fatalf("%d scanners asked to review their owner's own PR or an ungranted repository", got)
	}
}

func TestReviewerFleetHeadsWithRunningChecksAreNoDemand(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	for i := range s.lastActionableForPRModels().PRs.Items {
		s.lastActionableForPRModels().PRs.Items[i].CIChecksRunning = true
	}
	if got := askFleet(s, admissionReviewer, 6, 5, &now); got != 0 {
		t.Fatalf("%d scanners asked to review heads whose checks run", got)
	}
}

func TestReviewerFleetOff(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	if rec := doPut(s, "/api/config/review", map[string]any{"reviewer_fleet": map[string]any{"enabled": false, "max_share_percent": 25}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if got := askFleet(s, admissionReviewer, 6, 5, &now); got != 0 {
		t.Fatalf("%d scanners asked to review with the setting off", got)
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"reviewer_fleet": map[string]any{"max_share_percent": 101}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("max_share_percent 101 = %d, want 400", rec.Code)
	}
	if f := s.deps.Config.Review.Reviewers.Fleet; f.On() || f.MaxSharePercent != 25 {
		t.Fatalf("stored = %+v", f)
	}
}

// Only a worker that asks gets an answer: an older worker's listing is
// unchanged.
func TestReviewerFleetAnswersOnTheScannerLane(t *testing.T) {
	s := reviewerFleetTestServer(t, 6)
	s.deps.Config.Review.Reviewers.Autoscale.ScaleUpCycles = 1
	s.statusMu.Lock()
	s.status = &StatusPayload{}
	s.statusMu.Unlock()
	for _, tc := range []struct {
		query string
		want  bool
	}{{"", false}, {"&review_loan=host-worker-1", true}} {
		rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner"+tc.query, admissionReviewer)
		if rec.Code != http.StatusOK {
			t.Fatalf("lane = %d: %s", rec.Code, rec.Body.String())
		}
		var resp clankerRoleWorkResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if got := resp.Assignment != nil; got != tc.want {
			t.Fatalf("query %q: assignment = %+v, want present=%v", tc.query, resp.Assignment, tc.want)
		}
	}
}
