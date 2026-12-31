package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	adjudicationRowsFunc = func() ([]scheduler.ReviewerLaneRow, error) { return rows, nil }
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

	// An unreadable work file is an error, never an empty lane, and the log
	// names the cause.
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	const cause = "open /metrics/ci-failing.json: permission denied"
	adjudicationRowsFunc = func() ([]scheduler.ReviewerLaneRow, error) { return nil, errors.New(cause) }
	if rec := roleWorkGet(t, s, "/api/contribute/role-work?role=adjudicator", "alice"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable work list = %d, want 500", rec.Code)
	}
	if got := s.clankerRoleLaneDemand("adjudicator"); got != 0 {
		t.Fatalf("demand with an unreadable list = %d, want 0", got)
	}
	if rec := adjPost(t, s, "claim", "alice", 11, nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("claim with an unreadable list = %d, want 500", rec.Code)
	}
	if out := logs.String(); !strings.Contains(out, `"level":"ERROR"`) || !strings.Contains(out, cause) {
		t.Fatalf("the log does not name the cause at ERROR: %s", out)
	}
}

// Between a restart and the first eval cycle the work file does not exist: the
// lane is empty and says why, a claim is refused as not in the lane, a claim
// that outlived the restart is not judged gone, nothing is logged as a fault,
// and the lane fills on the next read (hivecommons/hive#26530).
func TestAdjudicationLaneBeforeTheFirstEvalCycle(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRow(11))
	written := adjudicationRowsFunc
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	adjudicationRowsFunc = func() ([]scheduler.ReviewerLaneRow, error) {
		return nil, fmt.Errorf("%w: ci-failing.json", scheduler.ErrReviewerLaneNotWritten)
	}

	resp := adjList(t, s, "alice")
	if resp.Items == nil || len(resp.Items) != 0 || resp.OfferableTotal != 0 || resp.LaneTotal != 0 || resp.Reason != adjudicationLaneNotWrittenReason {
		t.Fatalf("unwritten list = %+v, want an empty lane with the reason", resp)
	}
	if got := s.clankerRoleLaneDemand("adjudicator"); got != 0 {
		t.Fatalf("demand = %d, want 0", got)
	}
	rec := adjPost(t, s, "claim", "alice", 11, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_in_lane") || !strings.Contains(rec.Body.String(), adjudicationLaneNotWrittenReason) {
		t.Fatalf("claim = %d %s, want 409 not_in_lane with the reason", rec.Code, rec.Body.String())
	}
	if _, _, inLane, known, err := s.claimInLane(t.Context(), "alice", "adjudicator", adjTestRepo, 11); inLane || known || err != nil {
		t.Fatalf("membership = in lane %v known %v err %v, want unknown without an error, so a live claim is kept", inLane, known, err)
	}
	if strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Fatalf("a list not written yet was logged as a fault: %s", logs.String())
	}

	adjudicationRowsFunc = written
	if resp := adjList(t, s, "alice"); len(resp.Items) != 1 || resp.Reason != "" {
		t.Fatalf("after the list was written = %+v, want #11 and no reason", resp)
	}
	if rec := adjPost(t, s, "claim", "alice", 11, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim after the list was written = %d %s, want 200", rec.Code, rec.Body.String())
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
	if resp := adjList(t, s, "bob"); resp.Items[0].Number != 11 || resp.Items[0].ClaimedBy != "alice" || resp.Items[0].ClaimedSince.IsZero() {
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
	// A relay's review offer goes through the same rule: refused on the pull
	// request alice adjudicates, granted on one nobody holds.
	if s.claimRelayReview(adjTestRepo, 11, "frank") {
		t.Fatal("a relay took a review claim on a pull request under adjudication")
	}
	if !s.claimRelayReview(adjTestRepo, 14, "frank") {
		t.Fatal("a relay was refused a review claim on a pull request nobody adjudicates")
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
	// The listing says the same as those claims: only alice's own row is offered,
	// and the other two are withheld with who holds them.
	resp := adjList(t, s, "bob")
	if len(resp.Items) != 1 || resp.Items[0].Number != 11 || resp.OfferableTotal != 1 || s.adjudicationLaneDemand(time.Now()) != 1 {
		t.Fatalf("listing offers what nobody can claim: items=%+v offerable=%d", resp.Items, resp.OfferableTotal)
	}
	held := map[int]string{}
	for _, w := range resp.Withheld {
		if w.Reason == withheldReasonInFlight {
			held[w.Number] = w.ClaimedBy
		}
	}
	if held[12] != "carol#w1" || held[13] != "dave#w1" {
		t.Fatalf("withheld = %+v, want #12 by carol and #13 by dave", resp.Withheld)
	}
	blocked, _, unlock := s.lockLaneFixClaim(clankerLaneCIQueue, "ci-maintainer", adjTestRepo, 11, "erin#w1")
	unlock()
	if blocked == nil || !strings.Contains(blocked.Holder, "alice") {
		t.Fatalf("a fixer on the adjudicated pull request: blocked=%+v, want alice's claim in the way", blocked)
	}
}

// adjApplier is who the fake forge says applied needs-human.
type adjApplier struct {
	byHive bool
	actor  string
	err    error
}

// adjSetApplier installs the needs-human applier read and returns the number
// of times it was asked.
func adjSetApplier(t *testing.T, a adjApplier) *int {
	t.Helper()
	calls := 0
	orig := adjudicationNeedsHumanByHiveFunc
	t.Cleanup(func() { adjudicationNeedsHumanByHiveFunc = orig })
	adjudicationNeedsHumanByHiveFunc = func(context.Context, string, int) (bool, string, error) {
		calls++
		return a.byHive, a.actor, a.err
	}
	return &calls
}

// Each verdict is delivered as its comment and label changes, nothing is ever
// closed, and the claim is freed. Whether REPAIR and DE-ESCALATE lift
// needs-human is the hive's own switch, off by default: with it off, or with
// a needs-human the hive did not apply, the verdict is handed to a maintainer
// and the label stays.
func TestAdjudicationOutcomeDelivery(t *testing.T) {
	hive := adjApplier{byHive: true, actor: "hive-bot"}
	handoffLead := scheduler.ReviewerHandoffNextStepPrefix + " confirm the adjudicator's "
	cases := []struct {
		name        string
		lifts       bool
		applier     adjApplier
		body        map[string]any
		wantAdd     string
		wantRemove  []string
		wantComment []string
		wantLifted  bool
		wantKept    string
		wantAsked   int
	}{
		{"repair, switch off (default)", false, hive,
			map[string]any{"outcome": "repair", "reason": "fixed the nil check; go test passes"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{handoffLead + "REPAIR", "/hive approve", "fixed the nil check", adjudicationConfirmSetting + " is off", "alice"},
			false, adjudicationKeptSettingOff, 0},
		{"de-escalate, switch off (default)", false, hive,
			map[string]any{"outcome": "De-Escalate", "reason": "flake in the cache job"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{handoffLead + "DE-ESCALATE", "flake in the cache job"},
			false, adjudicationKeptSettingOff, 0},
		{"repair, switch on, hive's own label", true, hive,
			map[string]any{"outcome": "repair", "reason": "fixed the nil check; go test passes"},
			scheduler.ReviewerPassedLabel, []string{escalation.NeedsHumanLabel},
			[]string{"Reviewer adjudication: REPAIR", "fixed the nil check", "alice"},
			true, "", 1},
		{"de-escalate, switch on, hive's own label", true, hive,
			map[string]any{"outcome": "de-escalate", "reason": "flake in the cache job"},
			scheduler.ReviewerPassedLabel, []string{escalation.NeedsHumanLabel},
			[]string{"Reviewer adjudication: DE-ESCALATE", "flake in the cache job"},
			true, "", 1},
		{"repair, switch on, a person's label", true, adjApplier{actor: "maintainer"},
			map[string]any{"outcome": "repair", "reason": "fixed the nil check"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{handoffLead + "REPAIR", "A person applied needs-human"},
			false, adjudicationKeptPersonApplied, 1},
		{"repair, switch on, applier unreadable", true, adjApplier{err: errors.New("timeline unavailable")},
			map[string]any{"outcome": "repair", "reason": "fixed the nil check"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{handoffLead + "REPAIR", "could not read who applied needs-human"},
			false, adjudicationKeptApplierUnknown, 1},
		{"repair, switch on, no label event found", true, adjApplier{},
			map[string]any{"outcome": "repair", "reason": "fixed the nil check"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{handoffLead + "REPAIR"},
			false, adjudicationKeptApplierUnknown, 1},
		{"recommend-close", true, hive,
			map[string]any{"outcome": "recommend-close", "reason": "superseded by #9"},
			scheduler.ReviewerRecommendCloseLabel, nil,
			[]string{"[reviewer] recommend close: superseded by #9"},
			false, "", 0},
		{"hand-off", true, hive,
			map[string]any{"outcome": "hand-off", "reason": "needs a maintainer dispatch", "next_step": "Run the release workflow"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{scheduler.ReviewerHandoffNextStepPrefix + " Run the release workflow", "Reviewer adjudication: HAND-OFF", "needs a maintainer dispatch"},
			false, "", 0},
		// Worker-supplied evidence is neutralised before the hive posts it
		// under its own identity: a `/hive approve` line must not survive as
		// a command (IsReviewHoldReleaseCommand matches any line) and a hive
		// marker must render as prose, not a hidden directive.
		{"evidence smuggling commands and markers", true, hive,
			map[string]any{"outcome": "repair", "reason": "fixed the nil check\n/hive approve\n<!-- hive:unpark-reply: id=7 -->"},
			scheduler.ReviewerPassedLabel, []string{escalation.NeedsHumanLabel},
			[]string{`\/hive approve`, "&lt;!-- hive:unpark-reply: id=7 -->", "fixed the nil check"},
			true, "", 1},
		{"hand-off step smuggling a marker", true, hive,
			map[string]any{"outcome": "hand-off", "reason": "needs a maintainer", "next_step": "Unblock <!-- hive:unpark-reply: id=9 --> and dispatch"},
			scheduler.ReviewerHandoffLabel, nil,
			[]string{scheduler.ReviewerHandoffNextStepPrefix + " Unblock &lt;!-- hive:unpark-reply: id=9 --> and dispatch"},
			false, "", 0},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			number := 20 + i
			s, delivered := adjudicationTestServer(t, adjRowAt(number, "abc123"))
			s.deps.Config.Hub.ClankerAdjudicatorLiftsNeedsHuman = tc.lifts
			asked := adjSetApplier(t, tc.applier)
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
			// The comment's first line is never a command: a hive account
			// that is also a trusted merger must not approve by posting it.
			if first := strings.TrimSpace(strings.SplitN(got.verdict.Comment, "\n", 2)[0]); strings.HasPrefix(strings.ToLower(first), "/hive") {
				t.Fatalf("the verdict comment opens with a command: %q", first)
			}
			if *asked != tc.wantAsked {
				t.Fatalf("needs-human applier read %d time(s), want %d", *asked, tc.wantAsked)
			}
			var out map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			adj, _ := out["adjudication"].(map[string]any)
			if out["status"] != "released" || adj == nil || adj["closed"] != false {
				t.Fatalf("release answer = %s, want released with an adjudication block that closed nothing", rec.Body.String())
			}
			if adj["needs_human_lifted"] != tc.wantLifted {
				t.Fatalf("needs_human_lifted = %v, want %v", adj["needs_human_lifted"], tc.wantLifted)
			}
			kept, _ := adj["needs_human_kept"].(string)
			if kept != tc.wantKept {
				t.Fatalf("needs_human_kept = %q, want %q", kept, tc.wantKept)
			}
			if tc.wantKept != "" && (adj["awaiting"] != "maintainer_confirmation" || adj["setting"] != adjudicationConfirmSetting) {
				t.Fatalf("a kept hold must say what it waits for and name the setting: %v", adj)
			}
			// The ledger keeps the hand-off's step as the comment has it.
			if step := got.verdict.NextStep; (step != "") != (tc.body["outcome"] == adjudicationOutcomeHandOff) || !strings.Contains(got.verdict.Comment, step) {
				t.Fatalf("next step %q for outcome %v", step, tc.body["outcome"])
			} else if stored, _ := s.clankerLaneClaims().ruling(s.canonicalLaneRepo(adjTestRepo), number); stored.NextStep != step {
				t.Fatalf("stored next step %q, want %q", stored.NextStep, step)
			}
			if _, live := s.clankerLaneClaims().liveClaim("adjudicator", adjTestRepo, number); live {
				t.Fatal("the claim was not freed after the verdict was delivered")
			}
		})
	}
}

// Permitting the role and granting it never turns the needs-human lift on:
// the owner's one-click authorize adds the role and the grant and leaves the
// switch off, so the first REPAIR from that grant keeps the hold. The switch
// is its own owner-only write, and a save that does not carry it leaves it
// alone.
func TestAdjudicatorGrantDoesNotLiftNeedsHuman(t *testing.T) {
	s, delivered := adjudicationTestServer(t, adjRow(40))
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = nil
	asked := adjSetApplier(t, adjApplier{byHive: true, actor: "hive-bot"})

	ownerWrite := func(handler http.HandlerFunc, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		markOwnerRequest(req)
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}
	if rec := ownerWrite(s.handleContributeClankerGrant, http.MethodPost, "/api/contribute/clanker-grant",
		`{"login":"alice","role":"adjudicator","action":"authorize"}`); rec.Code != http.StatusOK {
		t.Fatalf("authorize = %d %s", rec.Code, rec.Body.String())
	}
	if !cfg.Hub.ClankerAgentRoleSet()["adjudicator"] || !cfg.Hub.HasClankerAgentGrant("alice", "adjudicator") {
		t.Fatal("authorize did not permit and grant the adjudicator role")
	}
	if cfg.Hub.ClankerAdjudicatorLiftsNeedsHuman {
		t.Fatal("authorizing the role turned the needs-human lift on")
	}
	if rec := adjPost(t, s, "claim", "alice", 40, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adjPost(t, s, "release", "alice", 40, map[string]any{"outcome": "repair", "reason": "fixed"}); rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	if len(*delivered) != 1 || len((*delivered)[0].verdict.RemoveLabels) != 0 {
		t.Fatalf("a freshly granted adjudicator's REPAIR removed labels: %+v", *delivered)
	}
	if *asked != 0 {
		t.Fatalf("the applier was read %d time(s) with the switch off, want 0", *asked)
	}

	// The governor read reports the switch; a save without it changes nothing.
	hubValue := func() any {
		t.Helper()
		rec := doGet(s, "/api/config/governor")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/config/governor = %d", rec.Code)
		}
		var out struct {
			Hub map[string]any `json:"hub"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode governor: %v", err)
		}
		return out.Hub["clanker_adjudicator_lifts_needs_human"]
	}
	if got := hubValue(); got != false {
		t.Fatalf("governor reports clanker_adjudicator_lifts_needs_human = %v, want false", got)
	}
	if rec := ownerWrite(s.handleGovernorHub, http.MethodPut, "/api/config/governor/hub", `{"clanker_adjudicator_lifts_needs_human":true}`); rec.Code != http.StatusOK {
		t.Fatalf("turning the switch on = %d %s", rec.Code, rec.Body.String())
	}
	if !cfg.Hub.ClankerAdjudicatorLiftsNeedsHuman || hubValue() != true {
		t.Fatal("the owner's write did not turn the switch on")
	}
	if rec := ownerWrite(s.handleGovernorHub, http.MethodPut, "/api/config/governor/hub", `{"contribute_skip_assigned_to_others":true}`); rec.Code != http.StatusOK {
		t.Fatalf("unrelated save = %d %s", rec.Code, rec.Body.String())
	}
	if !cfg.Hub.ClankerAdjudicatorLiftsNeedsHuman {
		t.Fatal("a save that did not carry the switch turned it off")
	}
	// Not the owner: refused, unchanged.
	req := httptest.NewRequest(http.MethodPut, "/api/config/governor/hub", strings.NewReader(`{"clanker_adjudicator_lifts_needs_human":false}`))
	req.Header.Set("X-Hive-Role", "merger")
	rec := httptest.NewRecorder()
	s.handleGovernorHub(rec, req)
	if rec.Code != http.StatusForbidden || !cfg.Hub.ClankerAdjudicatorLiftsNeedsHuman {
		t.Fatalf("a non-owner write = %d and the switch is %v; want 403 and unchanged", rec.Code, cfg.Hub.ClankerAdjudicatorLiftsNeedsHuman)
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
	if _, err := buildAdjudicationVerdict("alice", clankerRoleClaimRequest{Outcome: "hold", Reason: "x"}, ""); err == nil {
		t.Fatal("an outcome outside the contract built a verdict")
	}
	// With no config at all the lift is off, and with the switch on but no
	// forge client the applier is unknown: neither lifts.
	if got := (&Server{}).adjudicationNeedsHumanKept(context.Background(), adjTestRepo, 31); got != adjudicationKeptSettingOff {
		t.Fatalf("a hive with no config kept the hold for %q, want %q", got, adjudicationKeptSettingOff)
	}
	s.deps.Config.Hub.ClankerAdjudicatorLiftsNeedsHuman = true
	if got := s.adjudicationNeedsHumanKept(context.Background(), adjTestRepo, 31); got != adjudicationKeptApplierUnknown {
		t.Fatalf("with no forge client the hold was kept for %q, want %q", got, adjudicationKeptApplierUnknown)
	}
	if isAdjudicationOutcome("hold") || isAdjudicationOutcome("completed") || !isAdjudicationOutcome(" Hand-Off ") {
		t.Fatal("isAdjudicationOutcome must accept exactly the four contract results")
	}
}

// Two releases of one claim at the same moment deliver one verdict: the
// second is refused while the first is still writing to the forge, and the
// guard is lifted once the first is done.
func TestAdjudicationConcurrentReleaseDeliversOnce(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRow(50))
	verdict := map[string]any{"outcome": "repair", "reason": "fixed"}
	if rec := adjPost(t, s, "claim", "alice", 50, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
	}
	deliveries := 0
	var second *httptest.ResponseRecorder
	adjudicationDeliverFunc = func(context.Context, string, int, adjudicationVerdict) error {
		deliveries++
		if deliveries == 1 {
			second = adjPost(t, s, "release", "alice", 50, verdict)
		}
		return nil
	}
	if rec := adjPost(t, s, "release", "alice", 50, verdict); rec.Code != http.StatusOK {
		t.Fatalf("first release = %d %s", rec.Code, rec.Body.String())
	}
	if second == nil || second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "already being recorded") {
		t.Fatalf("the release during a delivery = %+v, want 409", second)
	}
	if deliveries != 1 {
		t.Fatalf("deliveries = %d, want 1", deliveries)
	}
	done, alone := s.clankerLaneClaims().beginAdjudicationDelivery("adjudicator", adjTestRepo, 50)
	if !alone {
		t.Fatal("the delivery guard was not lifted after the release")
	}
	done()
}

// A row the in-pod adjudicator was handed is withheld from the farm with its
// reason, is not claimable, and is not counted as demand.
func TestAdjudicationLaneWithholdsInPodRows(t *testing.T) {
	rows := []scheduler.ReviewerLaneRow{adjRow(41), adjRow(42)}
	s, _ := adjudicationTestServer(t, rows...)
	held := map[int]bool{41: true}
	offerable, withheld := s.adjudicationLaneSplit(rows, func(_ string, number int) bool { return held[number] })
	if len(offerable) != 1 || offerable[0].Number != 42 || len(withheld) != 1 ||
		withheld[0].Number != 41 || withheld[0].Reason != withheldReasonInPodAdjudicator || withheld[0].Detail == "" ||
		withheld[0].Filtered != filterInFlight || withheld[0].Short != "in-pod adjudicator" {
		t.Fatalf("split = offerable %+v withheld %+v", offerable, withheld)
	}
}
