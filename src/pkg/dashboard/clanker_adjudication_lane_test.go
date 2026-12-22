package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/scheduler"
)

const (
	adjTestRepo  = "myorg/repo1"
	adjTestLevel = scheduler.ReviewerLaneMinACMMLevel
)

type adjDelivery struct {
	repo    string
	number  int
	verdict adjudicationVerdict
}

// adjudicationTestServer is a hive at the lane's minimum level with the
// shipped adjudicator (role reviewer), a reviewer and a ci-maintainer, alice
// granted adjudicator, and the lane's rows and verdict delivery replaced by
// the returned seams.
func adjudicationTestServer(t *testing.T, rows ...scheduler.ReviewerLaneRow) (*Server, *[]adjDelivery) {
	t.Helper()
	s := localClankerTestServer(t)
	cfg := s.deps.Config
	level := adjTestLevel
	cfg.ACMMLevel = &level
	cfg.Agents["adjudicator"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Agents["ci-maintainer"] = config.AgentConfig{Role: "ci-maintainer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"adjudicator", "reviewer", "ci-maintainer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "adjudicator"}}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"})
	orig := adjudicationRowsFunc
	t.Cleanup(func() { adjudicationRowsFunc = orig })
	adjudicationRowsFunc = func() ([]scheduler.ReviewerLaneRow, bool) { return rows, true }
	delivered := &[]adjDelivery{}
	origDeliver := adjudicationDeliverFunc
	t.Cleanup(func() { adjudicationDeliverFunc = origDeliver })
	adjudicationDeliverFunc = func(_ context.Context, repo string, number int, v adjudicationVerdict) error {
		*delivered = append(*delivered, adjDelivery{repo, number, v})
		return nil
	}
	return s, delivered
}

func adjRow(number int) scheduler.ReviewerLaneRow {
	return scheduler.ReviewerLaneRow{Repo: adjTestRepo, Number: number, Title: "escalated", Labels: []string{escalation.NeedsHumanLabel}, FailingChecks: []string{"test"}}
}

func adjList(t *testing.T, s *Server, user string) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=adjudicator", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	return resp
}

func adjPost(t *testing.T, s *Server, route, user string, number int, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"role": "adjudicator", "repo": adjTestRepo, "number": number}
	for k, v := range extra {
		body[k] = v
	}
	return roleWorkPost(t, s, "/api/contribute/role-work/"+route, user, body)
}

// The adjudicator resolves to its own lane, not the review queue its role
// name would give it, while the reviewer keeps the review queue. A renamed
// adjudicator is recognised by its class; a reviewer-role agent that gates
// is not.
func TestAdjudicatorResolvesToAdjudicationLane(t *testing.T) {
	s, _ := adjudicationTestServer(t)
	cfg := s.deps.Config
	if got := resolveClankerLane(cfg, "adjudicator"); got.Kind != clankerLaneAdjudication || got.Source == "" {
		t.Fatalf("adjudicator lane = %+v, want %s with a source", got, clankerLaneAdjudication)
	}
	if got := resolveClankerLane(cfg, "reviewer"); got.Kind != clankerLaneReviewQueue {
		t.Fatalf("reviewer lane = %+v, want the review queue", got)
	}
	cfg.Agents["arbiter"] = config.AgentConfig{Role: "reviewer", Enabled: true, QueueEffect: config.QueueEffectResolves}
	if got := resolveClankerLane(cfg, "arbiter"); got.Kind != clankerLaneAdjudication {
		t.Fatalf("a reviewer-role agent classed resolves = %+v, want the adjudication lane", got)
	}
	cfg.Agents["second-reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	if got := resolveClankerLane(cfg, "second-reviewer"); got.Kind != clankerLaneReviewQueue {
		t.Fatalf("a reviewer-role agent with the default class = %+v, want the review queue", got)
	}
	// The websocket selector never hands an adjudicator issues by keyword.
	hub := &ContributeWSHub{server: s}
	if hub.issueMatchesAgentRole("adjudicator", adjTestRepo, map[string]any{"title": "adjudicator reviewer", "lane": "adjudicator"}) {
		t.Fatal("an issue was matched to the adjudicator role; its work is pull requests on role-work")
	}
}

// The lane lists the adjudicable rows oldest first, reports the count an
// autoscaler sizes on, and sits behind the same default-deny gate as every
// other lane.
func TestAdjudicationLaneListingAndDemand(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRow(11), adjRow(12), adjRow(13))

	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=adjudicator", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", rec.Code)
	}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "carol", ContributorID: "c-carol", TrustTier: "trusted"})
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=adjudicator", "carol"); rec.Code != http.StatusForbidden {
		t.Fatalf("no adjudicator grant = %d, want 403", rec.Code)
	}
	if rec := adjPost(t, s, "claim", "carol", 11, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("claim without the grant = %d, want 403", rec.Code)
	}
	if rec := adjPost(t, s, "release", "carol", 11, map[string]any{"outcome": adjudicationOutcomeRepair, "reason": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("verdict without the grant = %d, want 403", rec.Code)
	}

	resp := adjList(t, s, "alice")
	if resp.Lane != clankerLaneAdjudication || resp.OfferableTotal != 3 || resp.LaneTotal != 3 || resp.Total != 3 {
		t.Fatalf("lane = %s totals offerable=%d lane=%d total=%d, want adjudication_queue 3/3/3", resp.Lane, resp.OfferableTotal, resp.LaneTotal, resp.Total)
	}
	if len(resp.Items) != 3 || resp.Items[0].Number != 11 || resp.Items[2].Number != 13 {
		t.Fatalf("items = %+v, want #11, #12, #13 in the lane's order", resp.Items)
	}
	first := resp.Items[0]
	if first.Source != string(clankerLaneAdjudication) || first.Role != "adjudicator" || first.Repo != adjTestRepo ||
		first.ClaimKey == "" || len(first.FailingChecks) != 1 || len(first.Labels) != 1 || first.ClaimedBy != "" {
		t.Fatalf("item shape = %+v", first)
	}
	if got := s.clankerRoleLaneDemand("adjudicator"); got != 3 {
		t.Fatalf("demand = %d, want 3", got)
	}
	// The page limit trims the page, not the count.
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=adjudicator&limit=1", "alice")
	var page clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.OfferableTotal != 3 {
		t.Fatalf("limit=1 page: err=%v items=%d offerable=%d, want 1 item and offerable 3", err, len(page.Items), page.OfferableTotal)
	}

	// An unreadable work file is an error, never an empty lane.
	adjudicationRowsFunc = func() ([]scheduler.ReviewerLaneRow, bool) { return nil, false }
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=adjudicator", "alice"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable work list = %d, want 500", rec.Code)
	}
	if got := s.clankerRoleLaneDemand("adjudicator"); got != 0 {
		t.Fatalf("demand with an unreadable list = %d, want 0", got)
	}
	if rec := adjPost(t, s, "claim", "alice", 11, nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("claim with an unreadable list = %d, want 500", rec.Code)
	}
}

// Below the lane's level nothing is listed, claimed or delivered, and the
// answer says why.
func TestAdjudicationLaneDormantBelowLevel(t *testing.T) {
	s, delivered := adjudicationTestServer(t, adjRow(11))
	low := scheduler.ReviewerLaneMinACMMLevel - 1
	s.deps.Config.ACMMLevel = &low

	resp := adjList(t, s, "alice")
	if len(resp.Items) != 0 || resp.OfferableTotal != 0 || !strings.Contains(resp.Reason, "dormant") {
		t.Fatalf("dormant lane = items %d offerable %d reason %q, want empty with a dormant reason", len(resp.Items), resp.OfferableTotal, resp.Reason)
	}
	if got := s.clankerRoleLaneDemand("adjudicator"); got != 0 {
		t.Fatalf("dormant demand = %d, want 0", got)
	}
	if rec := adjPost(t, s, "claim", "alice", 11, nil); rec.Code == http.StatusOK {
		t.Fatalf("claim on a dormant lane succeeded: %s", rec.Body.String())
	}
	// A claim taken before the level dropped cannot deliver either.
	s.clankerLaneClaims().Claim("adjudicator", adjTestRepo, 11, string(clankerLaneAdjudication), laneClaimHolder("alice", ""))
	rec := adjPost(t, s, "release", "alice", 11, map[string]any{"outcome": adjudicationOutcomeRepair, "reason": "fixed"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "dormant") || len(*delivered) != 0 {
		t.Fatalf("verdict on a dormant lane = %d %s (delivered %d), want 409 dormant and nothing delivered", rec.Code, rec.Body.String(), len(*delivered))
	}
	if (&Server{}).adjudicationLaneDormantReason() == "" {
		t.Fatal("a server with no config must be dormant")
	}
}

// One pull request, one worker: a second adjudicator is refused by name, a
// row the in-pod adjudicator was handed is withheld, and the lane is
// exclusive with reviewer workers and with every fixing lane, both ways.
func TestAdjudicationClaimExclusivity(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRow(11), adjRow(12), adjRow(13))
	cfg := s.deps.Config
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted"})
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "bob", Role: "adjudicator"})
	claims := s.clankerLaneClaims()

	// Another adjudicator.
	if rec := adjPost(t, s, "claim", "alice", 11, nil); rec.Code != http.StatusOK {
		t.Fatalf("alice claim = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adjPost(t, s, "claim", "bob", 11, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("bob claim = %d %s, want 409 naming alice", rec.Code, rec.Body.String())
	}
	if resp := adjList(t, s, "bob"); resp.Items[0].Number != 11 || resp.Items[0].ClaimedBy != "alice" {
		t.Fatalf("held item not marked for another worker: %+v", resp.Items[0])
	}
	// The scheduler's in-pod lane is told the farm holds #11 and no other row.
	if !s.adjudicationFarmClaimed(adjTestRepo, 11) || s.adjudicationFarmClaimed(adjTestRepo, 12) {
		t.Fatal("the in-pod lane's farm-claim predicate must be true for #11 only")
	}
	// An item that is not in the lane cannot be claimed.
	if rec := adjPost(t, s, "claim", "alice", 99, nil); rec.Code == http.StatusOK {
		t.Fatalf("claim of an item outside the lane succeeded: %s", rec.Body.String())
	}

	// A reviewer worker holds #12: the adjudicator is refused.
	claims.Claim("reviewer", adjTestRepo, 12, string(clankerLaneReviewQueue), "carol#w1")
	if rec := adjPost(t, s, "claim", "alice", 12, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "reviewer is reviewing") {
		t.Fatalf("claim under a live review = %d %s, want 409 naming the review", rec.Code, rec.Body.String())
	}
	// And the reverse: a reviewer claim on the pull request alice adjudicates.
	if blocker, why := s.reviewAdjudicationConflict(clankerLaneReviewQueue, adjTestRepo, 11); blocker == nil || !strings.Contains(why, "adjudicator is working") || !strings.Contains(blocker.Holder, "alice") {
		t.Fatalf("review claim under adjudication: blocker=%+v why=%q, want alice's adjudication claim", blocker, why)
	}
	if blocker, _ := s.reviewAdjudicationConflict(clankerLaneReviewQueue, adjTestRepo, 13); blocker != nil {
		t.Fatalf("a pull request nobody adjudicates blocked a review claim: %+v", blocker)
	}
	if blocker, _ := s.reviewAdjudicationConflict(clankerLaneIssues, adjTestRepo, 11); blocker != nil {
		t.Fatalf("the review/adjudication rule applied to another lane: %+v", blocker)
	}

	// A fixing lane holds #13 (a ci-maintainer): the adjudicator is refused,
	// and a fixer is refused on the pull request alice adjudicates.
	claims.Claim("ci-maintainer", adjTestRepo, 13, string(clankerLaneCIQueue), "dave#w1")
	if rec := adjPost(t, s, "claim", "alice", 13, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "dave") {
		t.Fatalf("claim under a live fix = %d %s, want 409 naming dave", rec.Code, rec.Body.String())
	}
	blocked, _, unlock := s.lockLaneFixClaim(clankerLaneCIQueue, "ci-maintainer", adjTestRepo, 11, "erin#w1")
	unlock()
	if blocked == nil || !strings.Contains(blocked.Holder, "alice") {
		t.Fatalf("a fixer on the adjudicated pull request: blocked=%+v, want alice's claim in the way", blocked)
	}
}

// Each of the four contract results is delivered through the release: the
// comment and the label changes the contract prescribes, by the hive, before
// the claim is freed. Only repair and de-escalate lift needs-human; nothing
// is ever closed.
func TestAdjudicationOutcomeDelivery(t *testing.T) {
	cases := []struct {
		name        string
		body        map[string]any
		wantAdd     string
		wantRemove  []string
		wantComment []string
	}{
		{"repair", map[string]any{"outcome": "repair", "reason": "fixed the nil check; go test passes"},
			scheduler.ReviewerPassedLabel, []string{escalation.NeedsHumanLabel},
			[]string{"Reviewer adjudication: REPAIR", "fixed the nil check", "alice"}},
		{"de-escalate", map[string]any{"outcome": "De-Escalate", "reason": "flake in the cache job"},
			scheduler.ReviewerPassedLabel, []string{escalation.NeedsHumanLabel},
			[]string{"Reviewer adjudication: DE-ESCALATE", "flake in the cache job"}},
		{"recommend-close", map[string]any{"outcome": "recommend-close", "reason": "superseded by #9"},
			scheduler.ReviewerRecommendCloseLabel, nil,
			[]string{"[reviewer] recommend close: superseded by #9"}},
		{"hand-off", map[string]any{"outcome": "hand-off", "reason": "needs a maintainer dispatch", "next_step": "Run the release workflow"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{scheduler.ReviewerHandoffNextStepPrefix + " Run the release workflow", "Reviewer adjudication: HAND-OFF", "needs a maintainer dispatch"}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			number := 20 + i
			s, delivered := adjudicationTestServer(t, adjRow(number))
			if rec := adjPost(t, s, "claim", "alice", number, nil); rec.Code != http.StatusOK {
				t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
			}
			rec := adjPost(t, s, "release", "alice", number, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
			}
			if len(*delivered) != 1 {
				t.Fatalf("deliveries = %d, want 1", len(*delivered))
			}
			got := (*delivered)[0]
			if got.repo != adjTestRepo || got.number != number {
				t.Fatalf("delivered to %s#%d, want %s#%d", got.repo, got.number, adjTestRepo, number)
			}
			if len(got.verdict.AddLabels) != 1 || got.verdict.AddLabels[0] != tc.wantAdd {
				t.Fatalf("labels added = %v, want [%s]", got.verdict.AddLabels, tc.wantAdd)
			}
			if strings.Join(got.verdict.RemoveLabels, ",") != strings.Join(tc.wantRemove, ",") {
				t.Fatalf("labels removed = %v, want %v", got.verdict.RemoveLabels, tc.wantRemove)
			}
			for _, want := range tc.wantComment {
				if !strings.Contains(got.verdict.Comment, want) {
					t.Fatalf("comment %q does not contain %q", got.verdict.Comment, want)
				}
			}
			var out map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			adj, _ := out["adjudication"].(map[string]any)
			if out["status"] != "released" || adj == nil || adj["closed"] != false {
				t.Fatalf("release answer = %s, want released with an adjudication block that closed nothing", rec.Body.String())
			}
			if _, live := s.clankerLaneClaims().liveClaim("adjudicator", adjTestRepo, number); live {
				t.Fatal("the claim was not freed after the verdict was delivered")
			}
		})
	}
}

// A verdict is refused, and nothing is written, when it is incomplete, when
// the caller does not hold the claim, or when the forge write fails; in the
// last case the claim is kept so the worker can retry. A release with no
// verdict frees the claim and writes nothing.
func TestAdjudicationOutcomeRefusals(t *testing.T) {
	s, delivered := adjudicationTestServer(t, adjRow(30), adjRow(31))
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted"})
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "bob", Role: "adjudicator"})
	verdict := map[string]any{"outcome": "repair", "reason": "fixed"}

	// No claim at all.
	if rec := adjPost(t, s, "release", "alice", 30, verdict); rec.Code != http.StatusConflict {
		t.Fatalf("verdict with no claim = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if rec := adjPost(t, s, "claim", "alice", 30, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	// Someone else's claim.
	if rec := adjPost(t, s, "release", "bob", 30, verdict); rec.Code != http.StatusConflict {
		t.Fatalf("verdict on another worker's claim = %d %s, want 409", rec.Code, rec.Body.String())
	}
	// Incomplete verdicts.
	for name, body := range map[string]map[string]any{
		"no evidence":            {"outcome": "repair"},
		"hand-off no next step":  {"outcome": "hand-off", "reason": "needs a maintainer"},
		"hand-off two-line step": {"outcome": "hand-off", "reason": "needs a maintainer", "next_step": "do this\nand that"},
	} {
		if rec := adjPost(t, s, "release", "alice", 30, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if len(*delivered) != 0 {
		t.Fatalf("refused verdicts were delivered: %+v", *delivered)
	}
	if _, live := s.clankerLaneClaims().liveClaim("adjudicator", adjTestRepo, 30); !live {
		t.Fatal("a refused verdict freed the claim")
	}
	// The forge write fails: 502, claim kept.
	adjudicationDeliverFunc = func(context.Context, string, int, adjudicationVerdict) error { return errors.New("forge said no") }
	rec := adjPost(t, s, "release", "alice", 30, verdict)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "forge said no") {
		t.Fatalf("failed delivery = %d %s, want 502 naming the cause", rec.Code, rec.Body.String())
	}
	if _, live := s.clankerLaneClaims().liveClaim("adjudicator", adjTestRepo, 30); !live {
		t.Fatal("a verdict that was not recorded freed the claim")
	}
	// A plain release (the turn reached no verdict) frees it and writes nothing.
	calls := 0
	adjudicationDeliverFunc = func(context.Context, string, int, adjudicationVerdict) error { calls++; return nil }
	if rec := adjPost(t, s, "release", "alice", 30, map[string]any{"outcome": "completed"}); rec.Code != http.StatusOK {
		t.Fatalf("plain release = %d %s", rec.Code, rec.Body.String())
	}
	if calls != 0 {
		t.Fatal("a release with no verdict wrote to the pull request")
	}
	// No forge client and no seam: the verdict cannot be recorded.
	adjudicationDeliverFunc = nil
	s.deps.GHClient = nil
	if err := s.deliverAdjudicationVerdict(context.Background(), adjTestRepo, 31, adjudicationVerdict{}); err == nil {
		t.Fatal("delivery with no forge client reported success")
	}
	if _, err := buildAdjudicationVerdict("alice", clankerRoleClaimRequest{Outcome: "hold", Reason: "x"}); err == nil {
		t.Fatal("an outcome outside the contract built a verdict")
	}
	if isAdjudicationOutcome("hold") || isAdjudicationOutcome("completed") || !isAdjudicationOutcome(" Hand-Off ") {
		t.Fatal("isAdjudicationOutcome must accept exactly the four contract results")
	}
}

// A row the in-pod adjudicator was handed is withheld from the farm with its
// reason, is not claimable, and is not counted as demand.
func TestAdjudicationLaneWithholdsInPodRows(t *testing.T) {
	rows := []scheduler.ReviewerLaneRow{adjRow(41), adjRow(42)}
	s, _ := adjudicationTestServer(t, rows...)
	held := map[int]bool{41: true}
	offerable, withheld, ok := s.adjudicationLaneSplit(rows, func(_ string, number int) bool { return held[number] })
	if !ok || len(offerable) != 1 || offerable[0].Number != 42 || len(withheld) != 1 ||
		withheld[0].Number != 41 || withheld[0].Reason != withheldReasonInPodAdjudicator || withheld[0].Detail == "" {
		t.Fatalf("split = offerable %+v withheld %+v", offerable, withheld)
	}
}
