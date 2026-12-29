package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const fleetOther = "carol" // pushed every head unless a test says otherwise

// reviewerFleetTestServer is the admission test server (two heads
// admissionReviewer may review: #1 and #6) with the fleet setting on, the same
// contributor also granted scanner, and n scanner workers running.
func reviewerFleetTestServer(t *testing.T, scanners int) *Server {
	t.Helper()
	s := reviewerLaneAdmissionTestServer(t)
	cfg := s.deps.Config
	cfg.Review.Reviewers.Fleet.Enabled = true
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "scanner")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: admissionReviewer, Role: "scanner"})
	for i := 0; i < scanners; i++ {
		s.workerPresence().AnnounceDetail(admissionReviewer, "scanner", fmt.Sprintf("scanner-%d", i), nil, true, time.Hour,
			externalWorkerPresenceDetail{ClaimInstance: fleetInstance(i)})
	}
	fleetPushedBy(t, fleetOther)
	return s
}

func fleetInstance(i int) string { return fmt.Sprintf("host-worker-%d", i) }

// fleetPushedBy makes login the pusher of every head; "" means unreadable.
func fleetPushedBy(t *testing.T, login string) {
	t.Helper()
	prev := reviewerFleetHeadPusher
	t.Cleanup(func() { reviewerFleetHeadPusher = prev })
	reviewerFleetHeadPusher = func(context.Context, *Server, string, string) (string, error) {
		if login == "" {
			return "", errors.New("not readable")
		}
		return login, nil
	}
	headPushers.Lock()
	clear(headPushers.login)
	headPushers.Unlock()
}

// askFleet lets every scanner worker ask once per cycle for n cycles and
// returns the instances asked to review in the last one.
func askFleet(s *Server, workers, cycles int, now *time.Time) []string {
	var got []string
	for c := 0; c < cycles; c++ {
		*now = now.Add(config.DefaultReviewerFleetCheckEvery)
		got = nil
		for i := 0; i < workers; i++ {
			if a := s.reviewerFleetAssignment(context.Background(), "scanner", admissionReviewer, fleetInstance(i), 0, *now); a != nil {
				got = append(got, fleetInstance(i))
			}
		}
	}
	return got
}

func fleetClaim(t *testing.T, s *Server, instance string, number int, lent bool) (int, string) {
	t.Helper()
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": number, "instance": instance, "lent": lent})
	return rec.Code, rec.Body.String()
}

func fleetRelease(t *testing.T, s *Server, instance string, number int, outcome string) {
	t.Helper()
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/release", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": number, "instance": instance, "outcome": outcome}); rec.Code != http.StatusOK {
		t.Fatalf("release = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestReviewerFleetIsOffByDefault(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	s.deps.Config.Review.Reviewers.Fleet = config.ReviewerFleetConfig{}
	if got := askFleet(s, 6, 5, &now); len(got) != 0 {
		t.Fatalf("%v asked to review with the setting unset", got)
	}
	if s.reviewerFleetStatus(now) != nil {
		t.Fatal("status reported with the setting unset")
	}
}

// With the switch on and nothing else set, idle scanners review while reviews
// wait and stop when they do not.
func TestReviewerFleetFollowsTheBacklogWithDefaultCounts(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	if got := askFleet(s, 6, config.DefaultReviewerAutoscaleScaleUpCycles, &now); len(got) != 1 {
		t.Fatalf("%v asked to review for 2 waiting, want one worker", got)
	}
	status := s.reviewerFleetStatus(now)
	if len(status) != 1 || status[0].Target != 1 || status[0].Lent != 1 || status[0].LastDecision.Reason == "" ||
		status[0].Roles[0].Demand != 2 || status[0].Roles[1].Serving != 6 {
		t.Fatalf("status = %+v", status)
	}
	s.lastActionableForPRModels().PRs.Items = nil
	cycles := int(config.DefaultReviewerAutoscaleCooldown/config.DefaultReviewerFleetCheckEvery) + config.DefaultReviewerAutoscaleScaleDownCycles
	if got := askFleet(s, 6, cycles, &now); len(got) != 0 {
		t.Fatalf("%v still asked to review with nothing waiting", got)
	}
}

func TestReviewerFleetNoDemandCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, s *Server)
	}{
		{"no reviewer grant", func(t *testing.T, s *Server) {
			s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: admissionReviewer, Role: "scanner"}}
		}},
		{"checks running", func(t *testing.T, s *Server) {
			items := s.lastActionableForPRModels().PRs.Items
			for i := range items {
				items[i].CIChecksRunning, items[i].HeadSeenAt = true, time.Now()
			}
		}},
		{"own pull requests, hive owner included", func(t *testing.T, s *Server) {
			s.deps.Config.Dashboard.AuthorizedUsers = append(s.deps.Config.Dashboard.AuthorizedUsers, admissionReviewer+":owner")
			items := s.lastActionableForPRModels().PRs.Items
			for i := range items {
				items[i].Author = strings.ToUpper(admissionReviewer)
			}
		}},
		{"heads the login pushed", func(t *testing.T, s *Server) { fleetPushedBy(t, admissionReviewer) }},
		{"pusher not known", func(t *testing.T, s *Server) { fleetPushedBy(t, "") }},
		{"hive at its review limit", func(t *testing.T, s *Server) {
			s.deps.Config.Review.Reviewers.Fleet.MaxConcurrentReviews = 1
			s.clankerLaneClaims().Claim("reviewer", "myorg/repo9", 9, string(clankerLaneReviewQueue), laneClaimHolder("dave", "d1"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now := reviewerFleetTestServer(t, 6), time.Now()
			tc.set(t, s)
			if got := askFleet(s, 6, 5, &now); len(got) != 0 {
				t.Fatalf("%v asked to review", got)
			}
		})
	}
}

// A loan is one claim: it is needed, it is used up, and it does not reach the
// login's own work even though the lane would hand that to an owner.
func TestReviewerFleetLoanRules(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	if code, body := fleetClaim(t, s, fleetInstance(5), admissionPRGreen050, true); code != http.StatusConflict || !strings.Contains(body, "no loan") {
		t.Fatalf("lent claim without a loan = %d: %s", code, body)
	}
	lent := askFleet(s, 6, config.DefaultReviewerAutoscaleScaleUpCycles, &now)
	if len(lent) != 1 {
		t.Fatalf("lent = %v", lent)
	}
	// The pusher rule holds at the claim, also for a worker that does not say
	// it is lent.
	fleetPushedBy(t, admissionReviewer)
	if code, body := fleetClaim(t, s, lent[0], admissionPRGreen050, false); code != http.StatusConflict || !strings.Contains(body, "its own login pushed") {
		t.Fatalf("lent claim on an own push = %d: %s", code, body)
	}
	fleetPushedBy(t, fleetOther)
	if code, body := fleetClaim(t, s, lent[0], admissionPRGreen050, true); code != http.StatusOK {
		t.Fatalf("lent claim = %d: %s", code, body)
	}
	fleetRelease(t, s, lent[0], admissionPRGreen050, "completed")
	if code, _ := fleetClaim(t, s, lent[0], admissionPRPendingNoStage, true); code != http.StatusConflict {
		t.Fatalf("second claim on one loan = %d, want 409", code)
	}
	if code, body := fleetClaim(t, s, "ordinary-1", admissionPRGreen050, false); code != http.StatusOK {
		t.Fatalf("an ordinary reviewer's claim = %d: %s", code, body)
	}
}

func TestReviewerFleetFailedDeliveryStopsLoans(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 1), time.Now()
	s.workerPresence().AnnounceDetail(admissionReviewer, "scanner", "scanner-1", nil, true, time.Hour, externalWorkerPresenceDetail{ClaimInstance: fleetInstance(1)})
	if got := askFleet(s, 1, config.DefaultReviewerAutoscaleScaleUpCycles, &now); len(got) != 1 {
		t.Fatalf("lent = %v, want worker 0", got)
	}
	if code, body := fleetClaim(t, s, fleetInstance(0), admissionPRGreen050, true); code != http.StatusOK {
		t.Fatalf("claim = %d: %s", code, body)
	}
	fleetRelease(t, s, fleetInstance(0), admissionPRGreen050, "not_delivered")
	if got := askFleet(s, 1, 3, &now); len(got) != 0 {
		t.Fatalf("a worker whose review was not recorded was asked again: %v", got)
	}
	if got := askFleet(s, 2, 1, &now); len(got) != 1 || got[0] != fleetInstance(1) {
		t.Fatalf("lent = %v, want the other worker", got)
	}
	if status := s.reviewerFleetStatus(now); len(status) != 1 || !strings.Contains(status[0].Stopped[fleetInstance(0)], "not_delivered") {
		t.Fatalf("status = %+v, want the stopped worker named", status)
	}
}

// A lent worker that has registered as a reviewer and not claimed yet is not
// an ordinary reviewer: it must not lower the target.
func TestReviewerFleetUnclaimedLoanIsNoFreeReviewer(t *testing.T) {
	s, now := reviewerFleetTestServer(t, 6), time.Now()
	loans := map[string]bool{fleetInstance(0): false}
	s.workerPresence().AnnounceDetail(admissionReviewer, "reviewer", "worker-0", nil, true, time.Hour, externalWorkerPresenceDetail{ClaimInstance: fleetInstance(0)})
	read, ok := s.readReviewerFleet(context.Background(), admissionReviewer, loans, 20, now)
	if !ok || read.obs.IdleReviewers != 0 || read.obs.Scanners != 6 {
		t.Fatalf("read = %+v (%v), want no idle reviewer and 6 scanners", read.obs, ok)
	}
}

func TestReviewerFleetSettings(t *testing.T) {
	s := reviewerFleetTestServer(t, 0)
	if rec := doPut(s, "/api/config/review", map[string]any{"reviewer_fleet": map[string]any{"enabled": false, "max_share_percent": 25, "max_concurrent_reviews": 7}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"reviewer_fleet": map[string]any{"max_share_percent": 101}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("max_share_percent 101 = %d, want 400", rec.Code)
	}
	if f := s.deps.Config.Review.Reviewers.Fleet; f.Enabled || f.MaxSharePercent != 25 || f.EffectiveMaxConcurrentReviews() != 7 {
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
