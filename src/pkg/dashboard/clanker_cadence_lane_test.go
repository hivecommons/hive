package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// The cadence lane (hivecommons/hive#26319 step 5): a producer role with no
// item lane (strategist, redteam) has exactly one unit of work — a turn,
// when the governor's cadence for the role allows one to start — and that
// unit is served by the same role-work listing, claim protocol and scaling
// signal as every other role. The invariants pinned here:
//
//   - the lane resolves for produces-class roles the table marks none and for
//     dedupe, whose table row names it (brainstorm is unclassified: none);
//   - the listing offers ONE item while a turn is due and zero while the
//     cadence holds the role, with the decision carried either way;
//   - the claim IS the turn: it starts the role's turn record (restarting
//     the cadence clock) and its release ends it with the issues filed;
//   - a claim the cadence would refuse is refused with the cadence's own
//     reason, and a live claim keeps its item in the lane (a renewal never
//     reads its own turn as gone);
//   - producer-allowed refuses while a lane worker holds the turn, so the
//     scheduled entry point and a lane worker cannot both run one turn;
//   - a cadence claim is not fix work, and a relay holding the role is
//     handed nothing (its turns are the lane worker's).

// cadenceLaneServer is a role-work server whose strategist (a produces-class
// role the lane table marks none) is granted, with a governor cadence for it
// in every mode: 2h in idle (the fallback mode a test server reads).
func cadenceLaneServer(t *testing.T) *Server {
	t.Helper()
	s := roleWorkTestServer(t)
	cfg := s.deps.Config
	cfg.Governor.Modes = map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{"strategist": "2h"}},
	}
	cfg.CompileModePolicies()
	return s
}

// startCadenceTurn records a strategist turn that began at now minus d, as
// an allowed producer-allowed answer would have.
func startCadenceTurn(t *testing.T, s *Server, d time.Duration) {
	t.Helper()
	rec := s.roleTurns().start("strategist", roleTurnTransportOneShot, "alice", time.Now().UTC().Add(-d))
	if rec.TurnID == "" {
		t.Fatalf("recorded no turn for strategist")
	}
}

func TestCadenceLaneResolvesForTurnShapedRolesOnly(t *testing.T) {
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{}
	for _, role := range []string{"strategist", "redteam", "dedupe", "brainstorm", "supervisor", "quality"} {
		cfg.Agents[role] = config.AgentConfig{Role: role, Enabled: true}
	}
	cfg.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true, LaneKeywords: []string{"test-coverage"}}
	for _, role := range []string{"strategist", "redteam", "dedupe"} {
		if lane := resolveClankerLane(cfg, role); lane.Kind != clankerLaneCadence || strings.TrimSpace(lane.Source) == "" {
			t.Errorf("%s lane = %+v, want the cadence lane with a source", role, lane)
		}
	}
	for _, role := range []string{"brainstorm", "supervisor"} {
		if lane := resolveClankerLane(cfg, role); lane.Kind != clankerLaneNone {
			t.Errorf("%s lane = %+v, want none: its turns are not governor-paced Clanker work", role, lane)
		}
	}
	// A produces-class role with lane filters keeps its issue lane: it has
	// item-shaped work.
	if lane := resolveClankerLane(cfg, "quality"); lane.Kind != clankerLaneIssues {
		t.Errorf("quality lane = %+v, want an issue lane", lane)
	}
	// The class, not the table, decides for a role the table marks none: a
	// brainstorm reclassed as a producer gains the cadence lane.
	bc := cfg.Agents["brainstorm"]
	bc.QueueEffect = config.QueueEffectProduces
	cfg.Agents["brainstorm"] = bc
	if lane := resolveClankerLane(cfg, "brainstorm"); lane.Kind != clankerLaneCadence {
		t.Errorf("produces-reclassed brainstorm lane = %+v, want the cadence lane", lane)
	}
}

// dedupe resolves work, so its class is off governor.clanker_cadence_classes
// by default. Its lane still follows its own governor cadence (the packs set
// 24h), never the one-hour minimum, and Drain mode does not hold it.
func TestCadenceLaneHoldsDedupeToItsOwnCadence(t *testing.T) {
	s := roleWorkTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["dedupe"] = config.AgentConfig{Role: "dedupe", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "dedupe")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "alice", Role: "dedupe"})
	cfg.Governor.Modes = map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{"dedupe": "24h"}},
	}
	cfg.CompileModePolicies()
	setDrain(cfg, drainDeadline(time.Hour))

	list := func() clankerRoleWorkResponse {
		t.Helper()
		var resp clankerRoleWorkResponse
		rec := roleWorkGet(t, s, "/api/contribute/role-work?role=dedupe", "alice")
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("listing: %d %s", rec.Code, rec.Body.String())
		}
		return resp
	}
	if first := list(); first.Lane != clankerLaneCadence || first.OfferableTotal != 1 || len(first.Items) != 1 {
		t.Fatalf("first listing = lane %q offerable %d items %d, want cadence/1/1 during Drain mode", first.Lane, first.OfferableTotal, len(first.Items))
	}

	// Past the lane's one-hour minimum, inside the role's own 24h.
	s.roleTurns().start("dedupe", roleTurnTransportOneShot, "alice", time.Now().UTC().Add(-2*time.Hour))
	if held := list(); held.OfferableTotal != 0 || held.Refusal != refusalGovernorCadence || held.Cadence == nil || held.Cadence.NextAllowedAt == "" {
		t.Fatalf("listing 2h after a turn = offerable %d refusal %q, want 0/%s with a next turn time", held.OfferableTotal, held.Refusal, refusalGovernorCadence)
	}
	// The scheduled entry point is unchanged: its class is not enforced.
	if got := producerAllowed(t, s, "role=dedupe&peek=true", "alice"); !got.Allowed {
		t.Fatalf("scheduled dedupe turn = %+v, want still allowed", got)
	}
	// The status payload shows the lane's hold, and a paused agent as paused.
	assertStatus := func(wait string) {
		t.Helper()
		now := time.Now().UTC()
		rows := []FrontendClankerAgent{{Login: "alice", Role: "dedupe", Transport: "external"}}
		s.stampClankerRoleCadence(rows, now)
		if r := rows[0]; !r.CadenceEnforced || r.CadenceWait != wait {
			t.Fatalf("dedupe row = %+v, want enforced and waiting on %s", r, wait)
		}
		if l := s.clankerRoleCadences(rows, now); len(l) != 1 || !l[0].Enforced || l[0].Refusal != wait {
			t.Fatalf("dedupe status cadence = %+v, want enforced and refused with %s", l, wait)
		}
	}
	assertStatus(refusalGovernorCadence)
	agent := cfg.Agents["dedupe"]
	agent.Paused = true
	cfg.Agents["dedupe"] = agent
	assertStatus(refusalGovernorPaused)
	agent.Paused = false
	cfg.Agents["dedupe"] = agent

	// A day later the claim is the turn.
	s.roleTurns().start("dedupe", roleTurnTransportOneShot, "alice", time.Now().UTC().Add(-25*time.Hour))
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "dedupe", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	if claim.Code != http.StatusOK {
		t.Fatalf("claim a day later = %d %s, want 200", claim.Code, claim.Body.String())
	}
	if rec, _ := s.roleTurns().get("dedupe"); rec.Transport != roleTurnTransportLane {
		t.Fatalf("claim started no lane turn: %+v", rec)
	}
}

func TestCadenceLaneOffersOneTurnItemWhileDue(t *testing.T) {
	s := cadenceLaneServer(t)

	// No turn recorded yet: the cadence has elapsed, so the lane offers the
	// one turn item.
	var first clankerRoleWorkResponse
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("due listing: %d %s", rec.Code, rec.Body.String())
	}
	if first.Lane != clankerLaneCadence || first.OfferableTotal != 1 || len(first.Items) != 1 {
		t.Fatalf("due listing = lane %q offerable %d items %d, want cadence/1/1", first.Lane, first.OfferableTotal, len(first.Items))
	}
	item := first.Items[0]
	if item.Source != clankerLaneSourceTurnDue || !clankerCadenceTurnIs(item.Repo, item.Number) || item.ClaimKey == "" || item.ClaimedBy != "" {
		t.Fatalf("turn item = %+v, want the reserved turn item unclaimed", item)
	}
	if first.Cadence == nil || first.Cadence.Cadence != "2h" || first.Cadence.Mode != config.IdleModeKey || !first.Cadence.Enforced {
		t.Fatalf("cadence block = %+v, want idle 2h enforced", first.Cadence)
	}

	// A turn 10 minutes ago: the 2h cadence holds the role, so the lane
	// offers nothing and says why and until when.
	startCadenceTurn(t, s, 10*time.Minute)
	var held clankerRoleWorkResponse
	rec = roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &held); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("held listing: %d %s", rec.Code, rec.Body.String())
	}
	if held.OfferableTotal != 0 || len(held.Items) != 0 {
		t.Fatalf("held listing offered work: %+v", held)
	}
	if held.Refusal != refusalGovernorCadence || !strings.Contains(held.Reason, "strategist") {
		t.Fatalf("held listing refusal = %q reason = %q, want %q naming the role", held.Refusal, held.Reason, refusalGovernorCadence)
	}
	if held.Cadence == nil || held.Cadence.NextAllowedAt == "" {
		t.Fatalf("held listing carries no next turn time: %+v", held.Cadence)
	}

	// The demand surface reads the same signal: one while due, zero while
	// held.
	if got := s.cadenceLaneOfferable("strategist", time.Now().UTC()); got != 0 {
		t.Errorf("cadenceLaneOfferable while held = %d, want 0", got)
	}
}

func TestCadenceLaneClaimIsTheTurnAndReleaseEndsIt(t *testing.T) {
	s := cadenceLaneServer(t)

	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	var body map[string]any
	if err := json.Unmarshal(claim.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claim.Code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim = %d %v, want 200 claimed", claim.Code, body)
	}
	turnID, _ := body["turn_id"].(string)
	if turnID == "" {
		t.Fatalf("claim answer carries no turn_id: %v", body)
	}
	rec, ok := s.roleTurns().get("strategist")
	if !ok || rec.TurnID != turnID || rec.Transport != roleTurnTransportLane || rec.By != "alice" || !rec.FinishedAt.IsZero() {
		t.Fatalf("claim started no lane turn: %+v (want id %s transport %s by alice, unfinished)", rec, turnID, roleTurnTransportLane)
	}

	// The listing names the holder, the same way every lane does.
	var listing clankerRoleWorkResponse
	if err := json.Unmarshal(roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice").Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if len(listing.Items) != 1 || listing.Items[0].ClaimedBy != "alice#w1" {
		t.Fatalf("listing while claimed = %+v, want the holder named", listing.Items)
	}

	// A second worker of the same login is answered held, by name.
	second := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w2"})
	if second.Code != http.StatusConflict {
		t.Fatalf("second claim = %d %s, want 409 held", second.Code, second.Body.String())
	}

	// Renewal keeps the turn's claim: the item stays in its own lane.
	if _, inLane, known := s.claimInCadenceLane("strategist", clankerCadenceTurnRepo, clankerCadenceTurnNumber); !inLane || !known {
		t.Fatalf("claimInCadenceLane while the claim is live = inLane %v known %v, want true/true (a renewal must not read its own turn as gone)", inLane, known)
	}

	// The release ends the turn with the outcome and the issue counts.
	rel := roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber,
			"instance": "w1", "outcome": "completed", "issues_filed": 2, "issues_verified": 1})
	var relBody map[string]any
	if err := json.Unmarshal(rel.Body.Bytes(), &relBody); err != nil {
		t.Fatalf("decode release: %v", err)
	}
	if rel.Code != http.StatusOK || relBody["status"] != "released" {
		t.Fatalf("release = %d %v, want 200 released", rel.Code, relBody)
	}
	finished, ok := s.roleTurns().get("strategist")
	if !ok || finished.TurnID != turnID || finished.FinishedAt.IsZero() || finished.Status != "completed" ||
		finished.IssuesFiled != 2 || finished.IssuesVerified != 1 {
		t.Fatalf("release ended no turn: %+v", finished)
	}

	// The turn spent the cadence: the lane now offers nothing.
	var after clankerRoleWorkResponse
	if err := json.Unmarshal(roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice").Body.Bytes(), &after); err != nil {
		t.Fatalf("decode after listing: %v", err)
	}
	if after.OfferableTotal != 0 || after.Refusal != refusalGovernorCadence {
		t.Fatalf("listing after the turn = offerable %d refusal %q, want 0/%s", after.OfferableTotal, after.Refusal, refusalGovernorCadence)
	}
}

func TestCadenceLaneClaimRefusedWithTheCadencesOwnReason(t *testing.T) {
	s := cadenceLaneServer(t)
	startCadenceTurn(t, s, 10*time.Minute)

	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	var body map[string]any
	if err := json.Unmarshal(claim.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claim.Code != http.StatusConflict || body["status"] != "not_in_lane" {
		t.Fatalf("claim inside the interval = %d %v, want 409 not_in_lane", claim.Code, body)
	}
	reason, _ := body["reason"].(string)
	if !strings.Contains(reason, "strategist") || !strings.Contains(reason, "2h") {
		t.Fatalf("refusal reason %q does not name the role and its cadence", reason)
	}
	if _, ok := s.roleTurns().get("strategist"); !ok {
		t.Fatalf("a refused claim started a turn")
	}

	// An item that is not the turn item is not in the lane at all.
	other := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": "myorg/repo1", "number": 1})
	if other.Code != http.StatusConflict {
		t.Fatalf("claim of a non-turn item = %d %s, want 409", other.Code, other.Body.String())
	}
}

func TestProducerAllowedRefusesWhileALaneWorkerHoldsTheTurn(t *testing.T) {
	s := cadenceLaneServer(t)

	if got := producerAllowed(t, s, "role=strategist", "alice"); !got.Allowed || got.TurnID == "" {
		t.Fatalf("first ask = %+v, want allowed with a turn id", got)
	}
	// The ask above started a one-shot turn; the lane now sees the cadence
	// holding the role, so a lane worker cannot claim the turn. Backdate the
	// turn to make it due again, then claim it as a lane worker.
	startCadenceTurn(t, s, 3*time.Hour)
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	if claim.Code != http.StatusOK {
		t.Fatalf("lane worker claim = %d %s", claim.Code, claim.Body.String())
	}

	held := producerAllowed(t, s, "role=strategist", "alice")
	if held.Allowed || held.Refusal != producerAllowedRefusalTurnClaimed || !strings.Contains(held.Reason, "alice#w1") {
		t.Fatalf("ask while the lane worker holds the turn = %+v, want refused %q naming the holder", held, producerAllowedRefusalTurnClaimed)
	}

	// The release frees the turn; the next ask may run it again (the cadence
	// clock restarted at the claim, so backdate once more).
	roleWorkPost(t, s, "/api/contribute/role-work/release", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	startCadenceTurn(t, s, 3*time.Hour)
	if got := producerAllowed(t, s, "role=strategist", "alice"); !got.Allowed {
		t.Fatalf("ask after the release = %+v, want allowed again", got)
	}
}

func TestCadenceLaneDuringDrainRefusesTheClaim(t *testing.T) {
	s := cadenceLaneServer(t)
	setDrain(s.deps.Config, drainDeadline(2*time.Hour))

	var listing clankerRoleWorkResponse
	if err := json.Unmarshal(roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice").Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if listing.OfferableTotal != 0 || listing.Refusal != taskUnavailableProducerDrain || listing.Drain == nil || !listing.Drain.Engaged {
		t.Fatalf("drained cadence listing = offerable %d refusal %q drain %+v, want 0/producer_drain/engaged", listing.OfferableTotal, listing.Refusal, listing.Drain)
	}
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	var body map[string]any
	if err := json.Unmarshal(claim.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claim.Code != http.StatusConflict || body["status"] != claimStatusDrained || body["refusal"] != taskUnavailableProducerDrain {
		t.Fatalf("drained claim = %d %v, want 409 drained", claim.Code, body)
	}
	if _, started := s.roleTurns().get("strategist"); started {
		t.Fatalf("a drained claim started a turn")
	}
}

func TestCadenceLaneClaimIsNotFixWorkAndMatchesNoIssue(t *testing.T) {
	claim := clankerLaneClaim{Role: "strategist", Repo: clankerCadenceTurnRepo, Number: clankerCadenceTurnNumber, Source: clankerLaneSourceTurnDue}
	if clankerLaneClaimIsFix(claim) {
		t.Fatalf("a cadence-lane claim must not count as fix work: %+v", claim)
	}
	if clankerClaimKindForSource(clankerLaneSourceTurnDue) != clankerItemKindTurn {
		t.Fatalf("roster kind for a cadence claim = %q, want %q", clankerClaimKindForSource(clankerLaneSourceTurnDue), clankerItemKindTurn)
	}

	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["strategist"] = config.AgentConfig{Role: "strategist", Enabled: true}
	if hub.issueMatchesAgentRole("strategist", "myorg/repo1",
		map[string]any{"number": float64(1), "title": "strategist should plan this", "labels": []any{"stage/010-actionable"}}) {
		t.Fatalf("a cadence-lane role must match no issue, whatever its title says")
	}
}

func TestRelayHoldingACadenceLaneRoleIsHandedNothing(t *testing.T) {
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["strategist"] = config.AgentConfig{Role: "strategist", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "strategist")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "alice", Role: "strategist"})
	c := &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         "strategist",
		clankerAgent: true,
		lastPong:     time.Now(),
	}
	msg := hub.producerNothingDueGate(c)
	if msg == nil {
		t.Fatalf("a relay holding a cadence-lane producer was handed the selection path")
	}
	if !strings.Contains(msg.Message, "/api/contribute/role-work?role=strategist") {
		t.Fatalf("gate message does not name the role's lane: %q", msg.Message)
	}
}

func TestCadenceLaneDemandFollowsTheDueTurn(t *testing.T) {
	s := cadenceLaneServer(t)
	if got := s.clankerRoleLaneDemand("strategist"); got != 1 {
		t.Fatalf("demand while due = %d, want 1", got)
	}
	startCadenceTurn(t, s, 10*time.Minute)
	if got := s.clankerRoleLaneDemand("strategist"); got != 0 {
		t.Fatalf("demand while held = %d, want 0", got)
	}
}

func TestCadenceLaneWorksWithNoCadenceConfigured(t *testing.T) {
	// A hive that sets no governor cadence for the role: the decision is
	// enforced but due (no mode paces the role), so the lane offers the
	// turn — the same answer producer-allowed gives.
	s := roleWorkTestServer(t)
	var listing clankerRoleWorkResponse
	if err := json.Unmarshal(roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice").Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if listing.Lane != clankerLaneCadence || listing.OfferableTotal != 1 || listing.Cadence == nil || !listing.Cadence.Enforced || !listing.Cadence.Due {
		t.Fatalf("listing with no cadence configured = lane %q offerable %d cadence %+v, want cadence/1/enforced and due", listing.Lane, listing.OfferableTotal, listing.Cadence)
	}
}

// The lane's own minimum spacing (cadenceLaneMinTurnInterval): a role the
// governor's cadence paces with nothing would otherwise be offered a new
// turn on every poll the moment the previous one ends (a worker sleeps only
// POLL_SEC between cycles), so the lane holds the next turn until the
// minimum has elapsed since the last turn's START — whichever entry point
// took that turn, because they share the turn ledger.
func TestCadenceLaneSpacesUnpacedTurnsWithItsOwnMinimum(t *testing.T) {
	// No governor cadence for strategist: the decision is enforced but due,
	// the same answer producer-allowed gives.
	s := roleWorkTestServer(t)

	// No turn recorded yet: the first turn is offered.
	var first clankerRoleWorkResponse
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("first listing: %d %s", rec.Code, rec.Body.String())
	}
	if first.OfferableTotal != 1 || len(first.Items) != 1 {
		t.Fatalf("first listing = offerable %d items %d, want 1/1", first.OfferableTotal, len(first.Items))
	}

	// A turn 10 minutes ago: nothing paces the role, so the lane's own
	// minimum holds the next turn. The listing offers nothing and says why
	// and until when.
	startCadenceTurn(t, s, 10*time.Minute)
	var held clankerRoleWorkResponse
	rec = roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &held); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("held listing: %d %s", rec.Code, rec.Body.String())
	}
	if held.OfferableTotal != 0 || len(held.Items) != 0 {
		t.Fatalf("listing inside the lane minimum offered work: %+v", held)
	}
	if held.Refusal != refusalCadenceLaneMinInterval || !strings.Contains(held.Reason, "strategist") || !strings.Contains(held.Reason, cadenceLaneMinTurnInterval.String()) {
		t.Fatalf("held listing refusal = %q reason = %q, want %q naming the role and the minimum", held.Refusal, held.Reason, refusalCadenceLaneMinInterval)
	}
	if held.Cadence == nil || held.Cadence.NextAllowedAt == "" || held.Cadence.Due {
		t.Fatalf("held listing carries no next turn time: %+v", held.Cadence)
	}

	// The demand surface reads the same zero, so an autoscaler scales the
	// role down while the minimum holds it.
	if got := s.clankerRoleLaneDemand("strategist"); got != 0 {
		t.Fatalf("demand inside the lane minimum = %d, want 0", got)
	}

	// The claim is refused with the same sentence and starts no turn: the
	// one-shot turn the minimum is measured from is still the record.
	before, _ := s.roleTurns().get("strategist")
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	var body map[string]any
	if err := json.Unmarshal(claim.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claim.Code != http.StatusConflict || body["status"] != "not_in_lane" {
		t.Fatalf("claim inside the lane minimum = %d %v, want 409 not_in_lane", claim.Code, body)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "strategist") || !strings.Contains(reason, cadenceLaneMinTurnInterval.String()) {
		t.Fatalf("refused claim reason = %q, want the lane minimum's sentence naming the role", reason)
	}
	if after, _ := s.roleTurns().get("strategist"); after.TurnID != before.TurnID || after.Transport != roleTurnTransportOneShot {
		t.Fatalf("a refused claim changed the turn record: %+v (was %+v)", after, before)
	}

	// Past the minimum the lane offers and hands the turn again.
	startCadenceTurn(t, s, cadenceLaneMinTurnInterval+10*time.Minute)
	claim = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	if claim.Code != http.StatusOK {
		t.Fatalf("claim past the lane minimum = %d %s, want 200", claim.Code, claim.Body.String())
	}
}

// Every shape of "the governor paces this role with nothing" gets the lane's
// minimum: no cadence set, an on-demand hive agent (whose cadence the
// governor ignores), a continuous cadence, and a class taken off
// governor.clanker_cadence_classes (whose configured cadence stops counting).
func TestCadenceLaneMinimumHoldsEveryUnpacedRole(t *testing.T) {
	cases := []struct {
		name  string
		setup func(cfg *config.Config)
	}{
		{"no cadence set", func(cfg *config.Config) {}},
		{"on demand", func(cfg *config.Config) {
			cfg.Governor.Modes = map[string]config.ModeConfig{
				"idle": {Cadences: map[string]config.Cadence{"strategist": "2h"}},
			}
			agent := cfg.Agents["strategist"]
			agent.OnDemand = true
			cfg.Agents["strategist"] = agent
		}},
		{"continuous cadence", func(cfg *config.Config) {
			cfg.Governor.Modes = map[string]config.ModeConfig{
				"idle": {Cadences: map[string]config.Cadence{"strategist": "continuous"}},
			}
		}},
		{"class off the cadence list", func(cfg *config.Config) {
			cfg.Governor.Modes = map[string]config.ModeConfig{
				"idle": {Cadences: map[string]config.Cadence{"strategist": "2h"}},
			}
			empty := []string{}
			cfg.Governor.ClankerCadenceClasses = &empty
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := roleWorkTestServer(t)
			tc.setup(s.deps.Config)

			// No turn yet: the first turn is offered whatever paces the
			// role.
			if due, cadence := s.cadenceLaneDecision("strategist", time.Now().UTC()); !due || cadence.Refusal != "" {
				t.Fatalf("decision with no turn = due %v refusal %q, want due with no refusal", due, cadence.Refusal)
			}
			// A turn 10 minutes ago: the lane's minimum holds the next
			// turn, with its own refusal and a next-due time.
			startCadenceTurn(t, s, 10*time.Minute)
			due, cadence := s.cadenceLaneDecision("strategist", time.Now().UTC())
			if due || cadence.Refusal != refusalCadenceLaneMinInterval || cadence.NextAllowedAt == "" {
				t.Fatalf("decision inside the minimum = due %v refusal %q next %q, want held by %q with a next turn time", due, cadence.Refusal, cadence.NextAllowedAt, refusalCadenceLaneMinInterval)
			}
			// The status payload shows that hold too, not a due turn.
			rows := []FrontendClankerAgent{{Login: "alice", Role: "strategist", Transport: "external"}}
			s.stampClankerRoleCadence(rows, time.Now().UTC())
			if r := rows[0]; r.CadenceWait != refusalCadenceLaneMinInterval || r.NextAllowedAt != cadence.NextAllowedAt {
				t.Fatalf("status row inside the minimum = %+v, want the lane's wait and next turn time", r)
			}
		})
	}
}

// The governor's own cadence always wins over the lane's minimum: an
// interval shorter than the floor is honored as written, so the floor never
// holds a turn the operator's cadence has made due.
func TestCadenceLaneMinimumYieldsToTheGovernorsOwnCadence(t *testing.T) {
	s := cadenceLaneServer(t)
	s.deps.Config.Governor.Modes["idle"] = config.ModeConfig{Cadences: map[string]config.Cadence{"strategist": "5m"}}
	s.deps.Config.CompileModePolicies()

	// Past the 5m cadence but inside the 1h floor: the turn is due.
	startCadenceTurn(t, s, 10*time.Minute)
	var listing clankerRoleWorkResponse
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("decode listing: %d %s", rec.Code, rec.Body.String())
	}
	if listing.OfferableTotal != 1 || len(listing.Items) != 1 || listing.Refusal != "" {
		t.Fatalf("listing past the cadence but inside the floor = offerable %d refusal %q, want 1/none", listing.OfferableTotal, listing.Refusal)
	}
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	if claim.Code != http.StatusOK {
		t.Fatalf("claim past the cadence = %d %s, want 200", claim.Code, claim.Body.String())
	}
}

// The governor mode the cadence lane reads is the hive's current mode, so a
// mode change takes effect on the next listing.
func TestCadenceLaneFollowsTheGovernorMode(t *testing.T) {
	s := cadenceLaneServer(t)
	s.deps.Governor.SetMode(governor.ModeBusy)
	s.deps.Config.Governor.Modes["busy"] = config.ModeConfig{Cadences: map[string]config.Cadence{"strategist": "pause"}}
	s.deps.Config.CompileModePolicies()

	var listing clankerRoleWorkResponse
	if err := json.Unmarshal(roleWorkGet(t, s, "/api/contribute/role-work?role=strategist", "alice").Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if listing.OfferableTotal != 0 || listing.Refusal != refusalGovernorPaused {
		t.Fatalf("paused listing = offerable %d refusal %q, want 0/%s", listing.OfferableTotal, listing.Refusal, refusalGovernorPaused)
	}
}

// The turn item a cadence-lane worker announces in presence is addressed by
// the reserved cadence:turn spelling, which is not an owner/name repository
// name; the heartbeat must accept it — the roster row keeps the running turn,
// and the heartbeat-renews-the-claim backstop (#26188) reaches cadence-lane
// claims like any other — while no other colon-bearing repo is accepted.
func TestCadenceLaneTurnItemHeartbeatsInPresence(t *testing.T) {
	s := roleWorkTestServer(t)

	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "strategist", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	if claim.Code != http.StatusOK {
		t.Fatalf("lane worker claim = %d %s, want 200", claim.Code, claim.Body.String())
	}

	beat := roleWorkPost(t, s, "/api/contribute/worker-presence", "alice", map[string]any{
		"role": "strategist", "instance": "w1",
		"items": []map[string]any{{"repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "kind": "turn", "state": "working"}},
	})
	if beat.Code != http.StatusOK {
		t.Fatalf("heartbeat naming the turn item = %d %s, want 200", beat.Code, beat.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(beat.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode heartbeat: %v", err)
	}
	if n, _ := out["claims_renewed"].(float64); n != 1 {
		t.Fatalf("heartbeat renewed %v claims, want 1: the renewal backstop must reach a cadence-lane claim", n)
	}

	// The roster row keeps the turn while it runs.
	rows := decodePresenceAgentRows(t, s, time.Now().UTC())
	found := false
	for _, row := range rows {
		if row.Role != "strategist" || row.Transport != "external" || row.Instance != "w1" {
			continue
		}
		for _, item := range row.Items {
			if item.Repo == clankerCadenceTurnRepo && item.Number == clankerCadenceTurnNumber && item.Kind == "turn" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no strategist roster row carries the turn item: %+v", rows)
	}

	// The reserved spelling is the only colon-bearing repo a heartbeat
	// accepts: nothing else a worker can claim has a colon in it.
	bad := roleWorkPost(t, s, "/api/contribute/worker-presence", "alice", map[string]any{
		"role": "strategist", "instance": "w1",
		"items": []map[string]any{{"repo": "cadence:evil", "number": 1, "kind": "turn"}},
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("heartbeat naming a non-reserved colon repo = %d %s, want 400", bad.Code, bad.Body.String())
	}
}
