package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/governor"
)

// Drain mode for Clanker producers (hivecommons/hive#26131). The invariant:
// while Drain mode is active every producer is held and says why, every
// drainer and checker keeps working, and the hold ends by its own deadline.

const drainTestReason = "backlog at 400"

// setDrain puts the hive in Drain mode with the given deadline (nil: until
// released), as governor.producer_hold would read after an engage.
func setDrain(cfg *config.Config, until *time.Time) {
	cfg.Governor.ProducerHold = config.ProducerHoldConfig{Engaged: true, Until: until, Reason: drainTestReason, SetBy: "owner"}
}

func drainDeadline(d time.Duration) *time.Time {
	t := time.Now().UTC().Add(d).Truncate(time.Second)
	return &t
}

func drainRelay(role string) *ContributorConnection {
	return &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		role:         role,
		clankerAgent: true,
		lastPong:     time.Now(),
	}
}

// drainRelayHub has one producer lane (quality) and one drainer lane
// (scanner), each with an issue it would be handed.
func drainRelayHub(t *testing.T) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := clankerTestHub(t)
	cfg := s.deps.Config
	cfg.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true, LaneKeywords: []string{"test-coverage"}}
	cfg.Agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"quality", "scanner"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "quality"}, {Login: "alice", Role: "scanner"}}
	setStatusIssues(s,
		map[string]any{"number": float64(3), "title": "test-coverage gap in the parser", "author": "bob", "lane": "quality",
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(4), "title": "ordinary bug", "author": "bob",
			"labels": []any{"stage/010-actionable"}},
	)
	return hub, s
}

func TestDrainHandsProducerRelayNoTaskAndNamesDrain(t *testing.T) {
	hub, s := drainRelayHub(t)
	until := drainDeadline(2 * time.Hour)
	setDrain(s.deps.Config, until)

	msg := hub.selectTask(drainRelay("quality"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableProducerDrain {
		t.Fatalf("producer relay during drain = %+v, want task_unavailable %q", msg, taskUnavailableProducerDrain)
	}
	for _, want := range []string{"Drain mode", "quality", until.Format(time.RFC3339)} {
		if !strings.Contains(msg.Message, want) {
			t.Errorf("refusal %q does not name %q", msg.Message, want)
		}
	}
	// The operator's free-text reason is owner-only (#23234): the refusal a
	// relay sees names the deadline, never the reason.
	if strings.Contains(msg.Message, drainTestReason) {
		t.Errorf("refusal %q leaks the owner-only reason %q", msg.Message, drainTestReason)
	}
	// A fix-only ask and a review ask are new work too.
	if got := hub.selectFixOnlyTask(drainRelay("quality")); got == nil || got.Reason != taskUnavailableProducerDrain {
		t.Errorf("fix-only ask during drain = %+v, want %q", got, taskUnavailableProducerDrain)
	}
}

func TestDrainLeavesDrainerRelayWorking(t *testing.T) {
	hub, s := drainRelayHub(t)
	setDrain(s.deps.Config, drainDeadline(2*time.Hour))

	msg := hub.selectTask(drainRelay("scanner"))
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("drainer relay during drain = %+v, want a task: draining is the point of Drain mode", msg)
	}
	if hub.producerDrainGate(drainRelay("scanner")) != nil {
		t.Error("the drain gate refused a drainer")
	}
	if hub.producerDrainGate(drainRelay("reviewer")) != nil {
		t.Error("the drain gate refused a checker")
	}
	if hub.producerDrainGate(nil) != nil {
		t.Error("the drain gate refused a nil connection")
	}
}

// The gate is the hold, not an empty lane: the same relay is handed the same
// issue before the hold, and again the moment the deadline passes, with no
// status reconcile in between to release it.
func TestDrainExpiryResumesProducerRelayByItself(t *testing.T) {
	hub, s := drainRelayHub(t)
	cfg := s.deps.Config

	setDrain(cfg, drainDeadline(time.Hour))
	if msg := hub.selectTask(drainRelay("quality")); msg == nil || msg.Reason != taskUnavailableProducerDrain {
		t.Fatalf("held producer = %+v", msg)
	}

	// The deadline passes. governor.producer_hold is still engaged on disk
	// until the next reconcile; the gate must not wait for it.
	setDrain(cfg, drainDeadline(-time.Second))
	if !cfg.Governor.ProducerHold.Engaged {
		t.Fatal("test setup: the hold must still read engaged")
	}
	msg := hub.selectTask(drainRelay("quality"))
	if msg == nil || msg.Type != "task_assign" || msg.Number != 3 {
		t.Fatalf("producer relay after the deadline = %+v, want issue #3", msg)
	}
}

func TestDrainWithNoDeadlineHoldsUntilReleased(t *testing.T) {
	hub, s := drainRelayHub(t)
	setDrain(s.deps.Config, nil)
	msg := hub.selectTask(drainRelay("quality"))
	if msg == nil || msg.Reason != taskUnavailableProducerDrain || !strings.Contains(msg.Message, producerDrainUntilReleased) {
		t.Fatalf("unbounded hold = %+v, want a refusal saying %q", msg, producerDrainUntilReleased)
	}
	s.deps.Config.Governor.ProducerHold = config.ProducerHoldConfig{}
	if msg := hub.selectTask(drainRelay("quality")); msg == nil || msg.Type != "task_assign" {
		t.Fatalf("after release = %+v, want a task", msg)
	}
}

// A queue_effect override decides the class, as it does for the hive's own
// agents: the built-in table is not a second, hidden list.
func TestDrainFollowsConfiguredQueueEffect(t *testing.T) {
	_, s := drainRelayHub(t)
	cfg := s.deps.Config
	now := time.Now().UTC()
	setDrain(cfg, drainDeadline(time.Hour))

	if _, held := producerDrainHoldsRole(cfg, "scanner", now); held {
		t.Fatal("scanner (resolves) held by default")
	}
	sc := cfg.Agents["scanner"]
	sc.QueueEffect = config.QueueEffectProduces
	cfg.Agents["scanner"] = sc
	if _, held := producerDrainHoldsRole(cfg, "scanner", now); !held {
		t.Fatal("an agent configured queue_effect: produces is not held")
	}
	q := cfg.Agents["quality"]
	q.QueueEffect = config.QueueEffectResolves
	cfg.Agents["quality"] = q
	if _, held := producerDrainHoldsRole(cfg, "quality", now); held {
		t.Fatal("an agent configured queue_effect: resolves is held")
	}
	if _, held := producerDrainHoldsRole(cfg, "", now); held {
		t.Fatal("an empty role is held")
	}
	if _, held := producerDrainHoldsRole(nil, "quality", now); held {
		t.Fatal("a nil config is held")
	}
}

func drainRoleWorkServer(t *testing.T) *Server {
	t.Helper()
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
			"labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(3), "title": "test-coverage gap", "author": "bob", "lane": "quality",
			"labels": []any{"stage/010-actionable"}},
	)
	cfg := s.deps.Config
	cfg.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true, LaneKeywords: []string{"test-coverage"}}
	cfg.Agents["dedupe"] = config.AgentConfig{Role: "dedupe", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "quality", "dedupe")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "alice", Role: "quality"},
		config.ClankerAgentGrant{Login: "alice", Role: "dedupe"})
	return s
}

func TestDrainRoleWorkOffersProducerNothingAndStillServesDrainer(t *testing.T) {
	s := drainRoleWorkServer(t)
	until := drainDeadline(2 * time.Hour)

	// Control: without the hold the producer lane offers its issue.
	var before clankerRoleWorkResponse
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=quality", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("control listing: %d %s", rec.Code, rec.Body.String())
	}
	if before.OfferableTotal != 1 || before.Refusal != "" || before.Drain != nil {
		t.Fatalf("control listing = %+v, want one offerable item and no drain block", before)
	}

	setDrain(s.deps.Config, until)
	var held clankerRoleWorkResponse
	rec = roleWorkGet(t, s, "/api/contribute/role-work?role=quality", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &held); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("held listing: %d %s", rec.Code, rec.Body.String())
	}
	if len(held.Items) != 0 || held.OfferableTotal != 0 {
		t.Fatalf("held producer lane offered work: %+v", held)
	}
	if held.Refusal != taskUnavailableProducerDrain || !strings.Contains(held.Reason, "Drain mode") {
		t.Fatalf("held listing does not name drain: refusal=%q reason=%q", held.Refusal, held.Reason)
	}
	if held.Drain == nil || !held.Drain.Engaged || held.Drain.Until != until.Format(time.RFC3339) {
		t.Fatalf("drain block = %+v, want engaged until %s", held.Drain, until.Format(time.RFC3339))
	}
	if held.Reason != "" && strings.Contains(held.Reason, drainTestReason) {
		t.Fatalf("held listing reason %q leaks the owner-only reason", held.Reason)
	}

	// A new claim is refused with the same named reason.
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "quality", "repo": "myorg/repo1", "number": 3})
	var claimBody map[string]any
	if err := json.Unmarshal(claim.Body.Bytes(), &claimBody); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if claim.Code != http.StatusConflict || claimBody["ok"] != false || claimBody["status"] != claimStatusDrained ||
		claimBody["refusal"] != taskUnavailableProducerDrain {
		t.Fatalf("producer claim during drain = %d %v", claim.Code, claimBody)
	}

	// The drainer lane is untouched: listed and claimable.
	var drainer clankerRoleWorkResponse
	rec = roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if err := json.Unmarshal(rec.Body.Bytes(), &drainer); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("drainer listing: %d %s", rec.Code, rec.Body.String())
	}
	if len(drainer.Items) == 0 || drainer.Refusal != "" || drainer.Drain != nil {
		t.Fatalf("drainer lane during drain = %+v, want its items and no drain block", drainer)
	}
	claim = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": drainer.Items[0].Number})
	if claim.Code != http.StatusOK {
		t.Fatalf("drainer claim during drain = %d %s", claim.Code, claim.Body.String())
	}
}

func producerAllowed(t *testing.T, s *Server, query, user string) producerAllowedResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/producer-allowed?"+query, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("producer-allowed %s: status %d, want 200 so the caller reads allowed", query, rec.Code)
	}
	var out producerAllowedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func TestProducerAllowedAnswersNotAllowedWithUntilDuringDrain(t *testing.T) {
	s := drainRoleWorkServer(t)
	until := drainDeadline(2 * time.Hour)

	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed || got.Drain != nil || got.Refusal != "" {
		t.Fatalf("without drain = %+v, want allowed and no drain block", got)
	}

	setDrain(s.deps.Config, until)
	got := producerAllowed(t, s, "role=quality", "alice")
	if got.Allowed || got.Refusal != taskUnavailableProducerDrain {
		t.Fatalf("during drain = %+v, want not allowed with refusal %q", got, taskUnavailableProducerDrain)
	}
	if got.Drain == nil || got.Drain.Until != until.Format(time.RFC3339) {
		t.Fatalf("drain block = %+v, want until %s", got.Drain, until.Format(time.RFC3339))
	}
	// #23234: the operator's free-text reason is owner-only, so neither the
	// drain block nor the refusal sentence carries it.
	if strings.Contains(got.Reason, drainTestReason) {
		t.Fatalf("answer leaks the owner-only reason: reason=%q", got.Reason)
	}
	if !strings.Contains(got.Reason, "Drain mode") || !strings.Contains(got.Reason, until.Format(time.RFC3339)) {
		t.Fatalf("reason %q does not name Drain mode and its deadline", got.Reason)
	}
	if got.QueueEffect != config.QueueEffectProduces || got.GitHubUsername != "alice" {
		t.Fatalf("answer = %+v, want queue_effect produces and the caller's login", got)
	}

	// The answer comes from the role's class, not from the fact that a
	// "producer" job asked: dedupe resolves work, so its scheduled turn runs
	// during Drain mode with nothing extra to configure.
	dedupe := producerAllowed(t, s, "role=dedupe", "alice")
	if !dedupe.Allowed || dedupe.Refusal != "" || dedupe.Exemption != "" || dedupe.QueueEffect != config.QueueEffectResolves {
		t.Fatalf("dedupe turn during drain = %+v, want allowed as a resolves role (not as an exemption)", dedupe)
	}
	if dedupe.Drain == nil || !dedupe.Drain.Engaged {
		t.Fatalf("dedupe turn during drain: drain block = %+v, want it present so the caller can see Drain mode is on", dedupe.Drain)
	}
	// A leftover kind parameter from an older entry point changes nothing,
	// in either direction.
	if got := producerAllowed(t, s, "role=quality&kind=drain", "alice"); got.Allowed {
		t.Fatalf("a produces role was let through by a kind parameter: %+v", got)
	}
	if got := producerAllowed(t, s, "role=dedupe&kind=produce", "alice"); !got.Allowed {
		t.Fatalf("a resolves role was refused because of a kind parameter: %+v", got)
	}

	// The deadline passes: allowed again with no reconcile.
	setDrain(s.deps.Config, drainDeadline(-time.Second))
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed || got.Drain != nil {
		t.Fatalf("after the deadline = %+v, want allowed", got)
	}
}

func TestProducerAllowedKeepsTheIdentityAndGrantGate(t *testing.T) {
	s := drainRoleWorkServer(t)
	setDrain(s.deps.Config, drainDeadline(time.Hour))

	anon := producerAllowed(t, s, "role=quality", "")
	if anon.Allowed || anon.Refusal != "identity_unknown" || anon.Drain != nil {
		t.Fatalf("anonymous caller = %+v, want refused with no drain state disclosed", anon)
	}
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "mallory", ContributorID: "c-mallory", TrustTier: "trusted"})
	ungranted := producerAllowed(t, s, "role=quality", "mallory")
	if ungranted.Allowed || ungranted.Refusal != taskUnavailableRoleNotPermitted || ungranted.Drain != nil {
		t.Fatalf("ungranted caller = %+v, want the grant refusal and no drain state", ungranted)
	}
	junk := producerAllowed(t, s, "role=no-such-role", "alice")
	if junk.Allowed || junk.Refusal != taskUnavailableRoleNotPermitted {
		t.Fatalf("unknown role = %+v, want refused", junk)
	}
	if empty := producerAllowed(t, s, "", "alice"); empty.Allowed {
		t.Fatalf("no role = %+v, want refused", empty)
	}
}

// drainAgentRow is a running producer row as the builder leaves it.
func drainAgentRow(name, effect string) FrontendAgent {
	return FrontendAgent{Name: name, Effect: effect, Enabled: true}
}

func TestStatusMarksOnlyProducersTheHoldPaused(t *testing.T) {
	until := drainDeadline(time.Hour)
	cfg := &config.Config{}
	cfg.Governor.ProducerHold = config.ProducerHoldConfig{
		Engaged: true, Until: until,
		Saved: map[string]map[string]config.Cadence{
			"busy":  {"strategist": "1h", "outreach": "pause"},
			"quiet": {"strategist": "4h", "outreach": "2h"},
		},
	}
	now := time.Now().UTC()

	held := drainAgentRow("strategist", config.QueueEffectProduces)
	stampProducerDrain(&held, cfg, "busy", now)
	if held.PauseSource != pauseSourceDrain || held.PauseUntil != until.Format(time.RFC3339) {
		t.Fatalf("held producer = %q until %q, want drain until %s", held.PauseSource, held.PauseUntil, until.Format(time.RFC3339))
	}

	// outreach was already paused in busy before the hold: that pause is
	// not Drain mode's, and release will leave it paused.
	prior := drainAgentRow("outreach", config.QueueEffectProduces)
	stampProducerDrain(&prior, cfg, "busy", now)
	if prior.PauseSource != "" {
		t.Errorf("a cadence already paused before the hold is marked %q", prior.PauseSource)
	}
	// ...but in quiet the hold is what pauses it.
	stampProducerDrain(&prior, cfg, "quiet", now)
	if prior.PauseSource != pauseSourceDrain {
		t.Errorf("outreach in quiet = %q, want drain", prior.PauseSource)
	}
	// With no mode known, any mode's running cadence counts.
	anyMode := drainAgentRow("outreach", config.QueueEffectProduces)
	stampProducerDrain(&anyMode, cfg, "", now)
	if anyMode.PauseSource != pauseSourceDrain {
		t.Errorf("outreach with no mode = %q, want drain", anyMode.PauseSource)
	}

	for name, row := range map[string]FrontendAgent{
		"manual pause":      {Name: "strategist", Effect: config.QueueEffectProduces, Enabled: true, Paused: true},
		"on demand":         {Name: "strategist", Effect: config.QueueEffectProduces, Enabled: true, OnDemand: true},
		"disabled":          {Name: "strategist", Effect: config.QueueEffectProduces},
		"drainer":           drainAgentRow("scanner", config.QueueEffectResolves),
		"checker":           drainAgentRow("reviewer", config.QueueEffectGates),
		"no saved cadence":  drainAgentRow("quality", config.QueueEffectProduces),
		"unknown this mode": drainAgentRow("telemetry", config.QueueEffectProduces),
	} {
		stampProducerDrain(&row, cfg, "busy", now)
		if row.PauseSource != "" || row.PauseUntil != "" {
			t.Errorf("%s: marked %q until %q, want no drain mark", name, row.PauseSource, row.PauseUntil)
		}
	}

	// The mark is cleared, not left over, once the hold is past its deadline
	// or released.
	stale := drainAgentRow("strategist", config.QueueEffectProduces)
	stale.PauseSource, stale.PauseUntil = pauseSourceDrain, "x"
	stampProducerDrain(&stale, cfg, "busy", until.Add(time.Second))
	if stale.PauseSource != "" || stale.PauseUntil != "" {
		t.Errorf("after the deadline the row still reads %q until %q", stale.PauseSource, stale.PauseUntil)
	}
	stampProducerDrain(nil, cfg, "busy", now) // must not panic

	// An unbounded hold marks the row with no deadline.
	cfg.Governor.ProducerHold.Until = nil
	open := drainAgentRow("strategist", config.QueueEffectProduces)
	stampProducerDrain(&open, cfg, "busy", now)
	if open.PauseSource != pauseSourceDrain || open.PauseUntil != "" {
		t.Errorf("unbounded hold = %q until %q, want drain with no deadline", open.PauseSource, open.PauseUntil)
	}
}

// End to end through the real engage and release: the builder marks the
// producer, a manual pause that predates the hold is never marked, and both
// come back exactly as they were when Drain mode ends.
func TestDrainMarksBuiltAgentsAndManualPauseSurvivesRelease(t *testing.T) {
	s, g := drainTestServer(t)
	cfg := s.deps.Config
	for _, name := range []string{"strategist", "outreach", "scanner"} {
		cfg.Agents[name] = config.AgentConfig{Role: name, Enabled: true}
	}
	// outreach is a producer the operator had already paused in every mode.
	for modeName, mode := range g.Modes {
		mode.Cadences["outreach"] = "pause"
		g.Modes[modeName] = mode
	}
	state := governor.State{Mode: "busy"}
	rows := func() map[string]FrontendAgent {
		out := map[string]FrontendAgent{}
		for _, a := range buildAgents(nil, cfg, state) {
			out[a.Name] = a
		}
		return out
	}

	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "reason": drainTestReason})
	during := rows()
	if during["strategist"].PauseSource != pauseSourceDrain || during["strategist"].PauseUntil == "" {
		t.Fatalf("strategist during drain = %+v, want pauseSource drain with a deadline", during["strategist"].PauseSource)
	}
	if during["outreach"].PauseSource != "" {
		t.Errorf("manually paused outreach is marked %q during drain", during["outreach"].PauseSource)
	}
	if during["scanner"].PauseSource != "" {
		t.Errorf("drainer scanner is marked %q during drain", during["scanner"].PauseSource)
	}

	if rec := doPost(s, "/api/producers/hold", map[string]any{"action": "release"}); rec.Code != http.StatusOK {
		t.Fatalf("release: %d %s", rec.Code, rec.Body.String())
	}
	after := rows()
	for name, row := range after {
		if row.PauseSource != "" || row.PauseUntil != "" {
			t.Errorf("%s still marked %q after release", name, row.PauseSource)
		}
	}
	if got := g.Modes["busy"].Cadences["outreach"]; !got.IsPaused() {
		t.Errorf("the manual pause on outreach did not survive release: cadence %q", got)
	}
	if got := g.Modes["busy"].Cadences["strategist"]; got != "1h" {
		t.Errorf("strategist busy cadence after release = %q, want the saved 1h", got)
	}
}

func TestClankerRowsMarkedOnlyForHeldProducerRoles(t *testing.T) {
	cfg := &config.Config{Agents: map[string]config.AgentConfig{}}
	until := drainDeadline(time.Hour)
	now := time.Now().UTC()
	fresh := func() []FrontendClankerAgent {
		return []FrontendClankerAgent{
			{Login: "alice", Role: "quality", Transport: "relay"},
			{Login: "alice", Role: "Sec-Check", Transport: "external"},
			{Login: "alice", Role: "scanner", Transport: "relay"},
			{Login: "alice", Role: "reviewer", Transport: "relay"},
		}
	}

	rows := fresh()
	stampClankerProducerDrain(rows, cfg, now)
	for _, r := range rows {
		if r.PauseSource != "" {
			t.Fatalf("%s marked %q with Drain mode off", r.Role, r.PauseSource)
		}
	}

	setDrain(cfg, until)
	rows = fresh()
	stampClankerProducerDrain(rows, cfg, now)
	want := map[string]string{"quality": pauseSourceDrain, "Sec-Check": pauseSourceDrain, "scanner": "", "reviewer": ""}
	for _, r := range rows {
		if r.PauseSource != want[r.Role] {
			t.Errorf("%s pauseSource = %q, want %q", r.Role, r.PauseSource, want[r.Role])
		}
		if (r.PauseUntil != "") != (want[r.Role] != "") {
			t.Errorf("%s pauseUntil = %q", r.Role, r.PauseUntil)
		}
	}

	rows = fresh()
	stampClankerProducerDrain(rows, cfg, until.Add(time.Second))
	for _, r := range rows {
		if r.PauseSource != "" {
			t.Errorf("%s still marked %q after the deadline", r.Role, r.PauseSource)
		}
	}

	setDrain(cfg, nil)
	rows = fresh()
	stampClankerProducerDrain(rows, cfg, now)
	if rows[0].PauseSource != pauseSourceDrain || rows[0].PauseUntil != "" {
		t.Errorf("unbounded hold: quality = %q until %q, want drain with no deadline", rows[0].PauseSource, rows[0].PauseUntil)
	}
}

// A restart must neither lose the window nor extend it: the deadline is an
// absolute time in hive.yaml, so the reloaded config holds producers until
// exactly the same instant.
func TestDrainWindowSurvivesRestartUnchanged(t *testing.T) {
	s, _ := drainTestServer(t)
	st := engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "reason": drainTestReason})
	want, err := time.Parse(time.RFC3339, st.Until)
	if err != nil {
		t.Fatalf("until %q: %v", st.Until, err)
	}

	reloaded, err := config.Load(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("reload %s: %v", filepath.Base(s.deps.Config.SourcePath), err)
	}
	hold := reloaded.Governor.ProducerHold
	if !hold.Engaged || hold.Until == nil || hold.Reason != drainTestReason {
		t.Fatalf("reloaded hold = %+v, want engaged with its deadline and reason", hold)
	}
	if got := hold.Until.UTC().Truncate(time.Second); !got.Equal(want) {
		t.Fatalf("deadline after restart = %s, want the original %s", got.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if !reloaded.Governor.ProducerDrainActive(want.Add(-time.Second)) {
		t.Error("the reloaded hold is not active just before its deadline")
	}
	if reloaded.Governor.ProducerDrainActive(want.Add(time.Second)) {
		t.Error("the reloaded hold is still active after its original deadline: a restart extended it")
	}
	if got := reloaded.Governor.Modes["busy"].Cadences["strategist"]; !got.IsPaused() {
		t.Errorf("reloaded strategist busy cadence = %q, want still paused", got)
	}
	if got := reloaded.Governor.ProducerHold.Saved["busy"]["strategist"]; got != "1h" {
		t.Errorf("reloaded saved cadence = %q, want 1h so release restores it", got)
	}
}

func TestStatusProducerHoldCarriesReasonAndSetterForOwnerOnly(t *testing.T) {
	s, _ := drainTestServer(t)
	if s.producerHoldStatusFor(httptest.NewRequest(http.MethodGet, "/api/status", nil)) != nil {
		t.Fatal("producer_hold present with Drain mode off")
	}
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "reason": drainTestReason})

	viewer := s.producerHoldStatusFor(httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if viewer == nil || !viewer.Engaged || viewer.Until == "" {
		t.Fatalf("non-owner block = %+v, want engaged with its deadline", viewer)
	}
	if viewer.Reason != "" || viewer.SetBy != "" {
		t.Fatalf("non-owner saw owner-only fields: %+v", viewer)
	}

	ownerReq := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	ownerReq.Header.Set("X-Hive-Role", config.RoleOwner)
	ownerReq.Header.Set(ownerRoleVerifiedHeader, "true")
	owner := s.producerHoldStatusFor(ownerReq)
	if owner == nil || owner.Reason != drainTestReason || owner.SetBy == "" || owner.Until != viewer.Until {
		t.Fatalf("owner block = %+v, want the reason, who set it and the same deadline", owner)
	}
	if s.producerHoldStatusFor(nil) == nil {
		t.Fatal("a nil request dropped the block")
	}
}

func TestProducerDrainMessageShape(t *testing.T) {
	until := time.Date(2026, 12, 22, 16, 30, 0, 0, time.UTC)
	// The operator's free-text reason never reaches these sentences: it is
	// owner-only (#23234), so a hold set with one produces the same refusal.
	got := producerDrainMessage("producer role quality", config.ProducerHoldConfig{Engaged: true, Until: &until, Reason: "  " + drainTestReason + " "})
	want := "Drain mode is on until 2026-12-22T16:30:00Z: producer role quality is paused so the backlog can empty. It resumes by itself when Drain mode ends."
	if got != want {
		t.Fatalf("message = %q\nwant      %q", got, want)
	}
	if strings.Contains(got, drainTestReason) {
		t.Fatalf("message %q leaks the owner-only reason", got)
	}
	bare := producerDrainMessage("x", config.ProducerHoldConfig{Engaged: true})
	if !strings.HasPrefix(bare, "Drain mode is on "+producerDrainUntilReleased+": x is paused") {
		t.Fatalf("unbounded, reasonless message = %q", bare)
	}
	if info := producerDrainInfoOf(config.ProducerHoldConfig{Engaged: true, Reason: drainTestReason}); info.Until != "" || !info.Engaged {
		t.Fatalf("info for an unbounded hold = %+v", info)
	}
}

// A fix pushed to a relay (a nudge, a completion refill) is new work too. A
// held producer relay is skipped as a target; a drainer relay of the same
// contributor still gets the fix, and the producer gets it once the hold ends.
func TestDrainSkipsProducerRelayForPushedFixes(t *testing.T) {
	hub, s := covK2Hub(t)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	producer := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	producer.role = "quality"
	setDrain(s.deps.Config, drainDeadline(time.Hour))
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 20, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})

	hub.dispatchFixes([]*ContributorConnection{producer}, false)
	if len(*got) != 0 {
		t.Fatalf("a producer relay held by Drain mode was pushed a fix: %d dispatches", len(*got))
	}

	// The deadline passes: the same relay is a target again.
	setDrain(s.deps.Config, drainDeadline(-time.Second))
	hub.dispatchFixes([]*ContributorConnection{producer}, false)
	if len(*got) != 1 {
		t.Fatalf("after the deadline the fix must be dispatched to the producer relay, got %d", len(*got))
	}
}

func TestDrainStillPushesFixesToDrainerRelay(t *testing.T) {
	hub, s := covK2Hub(t)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	drainer := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	drainer.role = "scanner"
	setDrain(s.deps.Config, drainDeadline(time.Hour))
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 21, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})

	hub.dispatchFixes([]*ContributorConnection{drainer}, false)
	if len(*got) != 1 {
		t.Fatalf("a drainer relay must still be pushed fixes during drain, got %d", len(*got))
	}
}

// The set Drain mode holds, stated once (hivecommons/hive#26131, owner's
// decision): every role classed `produces`, which includes guide, operations
// and architect, and nothing else. brainstorm is exempt.
var (
	drainHeldRoles   = []string{"strategist", "outreach", "architect", "quality", "sec-check", "redteam", "telemetry", "guide", "operations"}
	drainUnheldRoles = []string{"brainstorm", "scanner", "adjudicator", "dedupe", "ci-maintainer", "reviewer", "final-review", "supervisor"}
)

func TestDrainHoldsEveryProducerRoleAndOnlyThose(t *testing.T) {
	cfg := &config.Config{Agents: map[string]config.AgentConfig{}}
	now := time.Now().UTC()
	setDrain(cfg, drainDeadline(time.Hour))
	for _, role := range drainHeldRoles {
		if _, held := producerDrainHoldsRole(cfg, role, now); !held {
			t.Errorf("%s is a producer and must be held by Drain mode", role)
		}
	}
	for _, role := range drainUnheldRoles {
		if _, held := producerDrainHoldsRole(cfg, role, now); held {
			t.Errorf("%s must not be held by Drain mode", role)
		}
	}
	rows := make([]FrontendClankerAgent, 0, len(drainHeldRoles)+len(drainUnheldRoles))
	for _, role := range append(append([]string{}, drainHeldRoles...), drainUnheldRoles...) {
		rows = append(rows, FrontendClankerAgent{Login: "alice", Role: role, Transport: "relay"})
	}
	stampClankerProducerDrain(rows, cfg, now)
	for i, r := range rows {
		if want := i < len(drainHeldRoles); (r.PauseSource == pauseSourceDrain) != want {
			t.Errorf("Clanker row %s: pauseSource %q, want marked=%v", r.Role, r.PauseSource, want)
		}
	}
}

// brainstorm is exempt because it is on the exempt list, not because it
// happens to be unclassified: classing it a producer does not make Drain mode
// hold it, on any path.
func TestDrainNeverHoldsExemptBrainstormOnAnyPath(t *testing.T) {
	s, g := drainTestServer(t)
	cfg := s.deps.Config
	cfg.Agents["brainstorm"] = config.AgentConfig{Role: "brainstorm", Enabled: true, QueueEffect: config.QueueEffectProduces}
	cfg.Agents["brainstorm-2"] = config.AgentConfig{Role: "brainstorm", Enabled: true, ReplicaOf: "brainstorm", QueueEffect: config.QueueEffectProduces}
	cfg.Agents["ideas"] = config.AgentConfig{Role: "brainstorm", Enabled: true, QueueEffect: config.QueueEffectProduces}
	for _, name := range []string{"strategist", "guide", "operations", "architect"} {
		cfg.Agents[name] = config.AgentConfig{Role: name, Enabled: true}
	}
	for modeName, mode := range g.Modes {
		for _, name := range []string{"brainstorm", "brainstorm-2", "ideas", "guide", "operations", "architect"} {
			mode.Cadences[name] = "2h"
		}
		g.Modes[modeName] = mode
	}

	st := engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200})
	if len(st.Exempt) != 1 || st.Exempt[0] != "brainstorm" {
		t.Fatalf("exempt list reported = %v, want [brainstorm]", st.Exempt)
	}
	now := time.Now().UTC()

	// In-pod agents: the cadence of every exempt agent is untouched, and the
	// reclassified and unchanged producers are paused.
	for modeName, mode := range g.Modes {
		for _, exempt := range []string{"brainstorm", "brainstorm-2", "ideas"} {
			if got := mode.Cadences[exempt]; got != "2h" {
				t.Errorf("mode %s: exempt %s cadence = %q, want its 2h untouched", modeName, exempt, got)
			}
			if _, saved := g.ProducerHold.Saved[modeName][exempt]; saved {
				t.Errorf("mode %s: exempt %s was saved by the hold", modeName, exempt)
			}
		}
		for _, held := range []string{"strategist", "guide", "operations", "architect"} {
			if got := mode.Cadences[held]; got != "pause" {
				t.Errorf("mode %s: producer %s cadence = %q, want pause", modeName, held, got)
			}
		}
	}
	// Status rows: no drain marker on an exempt agent, marker on the others.
	rows := map[string]FrontendAgent{}
	for _, a := range buildAgents(nil, cfg, governor.State{Mode: "busy"}) {
		rows[a.Name] = a
	}
	for _, exempt := range []string{"brainstorm", "brainstorm-2", "ideas"} {
		if rows[exempt].PauseSource != "" {
			t.Errorf("exempt %s carries the drain marker %q", exempt, rows[exempt].PauseSource)
		}
	}
	// (operations has no card in this fixture's pack; its hold is asserted on
	// the cadence above and its class below.)
	if got := string(agentQueueEffect(cfg, "operations")); got != config.QueueEffectProduces {
		t.Errorf("operations class = %q, want produces", got)
	}
	for _, held := range []string{"guide", "architect"} {
		if rows[held].PauseSource != pauseSourceDrain || rows[held].Effect != config.QueueEffectProduces {
			t.Errorf("%s = effect %q pauseSource %q, want a producer marked drain", held, rows[held].Effect, rows[held].PauseSource)
		}
	}
	// Even a stale mark and a saved cadence do not mark an exempt agent.
	forced := FrontendAgent{Name: "brainstorm", Effect: config.QueueEffectProduces, Enabled: true}
	g.ProducerHold.Saved["busy"]["brainstorm"] = "2h"
	stampProducerDrain(&forced, cfg, "busy", now)
	if forced.PauseSource != "" {
		t.Errorf("an exempt agent with a saved cadence was marked %q", forced.PauseSource)
	}
	delete(g.ProducerHold.Saved["busy"], "brainstorm")

	// Relay and lane: never held.
	for _, role := range []string{"brainstorm", "brainstorm-2", "ideas"} {
		if _, held := producerDrainHoldsRole(cfg, role, now); held {
			t.Errorf("relay role %s is held by Drain mode", role)
		}
	}
	// One-shot turn: never refused.
	if _, held := producerDrainHoldsRole(cfg, "guide", now); !held {
		t.Error("guide is not held during Drain mode")
	}
}

func TestProducerAllowedAnswersDrainExemptForBrainstorm(t *testing.T) {
	s := drainRoleWorkServer(t)
	cfg := s.deps.Config
	cfg.Agents["brainstorm"] = config.AgentConfig{Role: "brainstorm", Enabled: true}
	cfg.Agents["guide"] = config.AgentConfig{Role: "guide", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "brainstorm", "guide")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "alice", Role: "brainstorm"},
		config.ClankerAgentGrant{Login: "alice", Role: "guide"})

	if got := producerAllowed(t, s, "role=brainstorm", "alice"); !got.Allowed || got.Exemption != "" || got.Reason != "" {
		t.Fatalf("brainstorm without drain = %+v, want plainly allowed with no exemption", got)
	}
	until := drainDeadline(time.Hour)
	setDrain(cfg, until)
	got := producerAllowed(t, s, "role=brainstorm", "alice")
	if !got.Allowed || got.Refusal != "" || got.Exemption != producerDrainExempt {
		t.Fatalf("brainstorm during drain = %+v, want allowed with exemption %q", got, producerDrainExempt)
	}
	if got.Drain == nil || !strings.Contains(got.Reason, "exempt") || !strings.Contains(got.Reason, until.Format(time.RFC3339)) {
		t.Fatalf("brainstorm during drain: drain=%+v reason=%q, want the drain block and a reason saying it is exempt", got.Drain, got.Reason)
	}
	// guide is a producer now: its turn is refused.
	if got := producerAllowed(t, s, "role=guide", "alice"); got.Allowed || got.Refusal != taskUnavailableProducerDrain || got.QueueEffect != config.QueueEffectProduces {
		t.Fatalf("guide during drain = %+v, want refused as a producer", got)
	}

	// The list is configuration: replacing it un-exempts brainstorm and
	// exempts what it names; an empty list exempts nothing.
	cfg.Governor.DrainExemptRoles = &[]string{" Guide "}
	if got := producerAllowed(t, s, "role=guide", "alice"); !got.Allowed || got.Exemption != producerDrainExempt {
		t.Fatalf("guide on the configured exempt list = %+v, want allowed as exempt", got)
	}
	// Off the list brainstorm is decided by its class like any other role:
	// unclassified is not held, classed a producer is.
	if got := producerAllowed(t, s, "role=brainstorm", "alice"); !got.Allowed || got.Exemption != "" {
		t.Fatalf("unclassified brainstorm off the exempt list = %+v, want allowed with no exemption", got)
	}
	b := cfg.Agents["brainstorm"]
	b.QueueEffect = config.QueueEffectProduces
	cfg.Agents["brainstorm"] = b
	if got := producerAllowed(t, s, "role=brainstorm", "alice"); got.Allowed || got.Refusal != taskUnavailableProducerDrain {
		t.Fatalf("brainstorm classed produces and off the exempt list = %+v, want refused", got)
	}
	cfg.Governor.DrainExemptRoles = &[]string{}
	if got := producerAllowed(t, s, "role=guide", "alice"); got.Allowed {
		t.Fatalf("an empty exempt list still exempted guide: %+v", got)
	}
}

// architect is a producer and is not exempt (owner's decision). The
// consequence is deliberate: an architect relay does no fix-PR rework during
// Drain mode, asked for or pushed. The same contributor's drainer relay
// still takes the fix.
func TestDrainArchitectRelayDoesNoFixPRWork(t *testing.T) {
	hub, s := covK2Hub(t)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	architect := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	architect.role = "architect"
	scanner := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now().Add(-time.Minute))
	scanner.role = "scanner"
	setDrain(s.deps.Config, drainDeadline(time.Hour))
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 30, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})

	if msg := hub.selectFixOnlyTask(architect); msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableProducerDrain {
		t.Fatalf("architect relay asking for rework during drain = %+v, want %q", msg, taskUnavailableProducerDrain)
	}
	if msg := hub.selectTask(architect); msg == nil || msg.Reason != taskUnavailableProducerDrain {
		t.Fatalf("architect relay asking for work during drain = %+v, want %q", msg, taskUnavailableProducerDrain)
	}
	hub.dispatchFixes([]*ContributorConnection{architect}, false)
	if len(*got) != 0 {
		t.Fatalf("an architect relay was pushed a fix during drain: %d dispatches", len(*got))
	}
	// The architect is the fresher connection, and is still passed over.
	hub.dispatchFixes([]*ContributorConnection{architect, scanner}, false)
	if len(*got) != 1 {
		t.Fatalf("the contributor's drainer relay must take the fix during drain, got %d dispatches", len(*got))
	}
}

// dedupe and adjudicator are drain class (owner's decision on
// hivecommons/hive#26131): Drain mode never holds them, on any path. Their
// relays keep getting work, their lanes stay open, their scheduled turns are
// allowed, their in-pod cadences are untouched and their rows are never
// marked. They are drainers by class, not by exemption.
func TestDrainNeverHoldsDedupeOrAdjudicatorOnAnyPath(t *testing.T) {
	now := time.Now().UTC()

	// Class, in the built-in table and through a config that names them.
	for _, role := range []string{"dedupe", "adjudicator"} {
		if got := string(agentQueueEffect(&config.Config{}, role)); got != config.QueueEffectResolves {
			t.Fatalf("%s class = %q, want resolves", role, got)
		}
		if (&config.Config{}).DrainExempt(role) {
			t.Fatalf("%s must be a drainer by class, not by the exempt list", role)
		}
	}

	// Relay: an adjudicator relay and a dedupe relay are still handed work.
	hub, s := drainRelayHub(t)
	cfg := s.deps.Config
	// The packs run the adjudicator with role reviewer; it is still classed
	// by its name.
	cfg.Agents["adjudicator"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Agents["dedupe"] = config.AgentConfig{Role: "dedupe", Enabled: true}
	setDrain(cfg, drainDeadline(time.Hour))
	for _, role := range []string{"dedupe", "adjudicator"} {
		if msg := hub.producerDrainGate(drainRelay(role)); msg != nil {
			t.Errorf("the drain gate refused a %s relay: %+v", role, msg)
		}
		if _, held := producerDrainHoldsRole(cfg, role, now); held {
			t.Errorf("%s is held by Drain mode", role)
		}
	}
	// A drainer relay gets real work through the selector during drain (the
	// gate is the only drain check on that path); scanner stands in for the
	// lane, since dedupe and adjudicator have no issue lane of their own.
	if msg := hub.selectTask(drainRelay("scanner")); msg == nil || msg.Type != "task_assign" {
		t.Fatalf("a drainer relay got no work during drain: %+v", msg)
	}
	// A pushed fix still goes to an adjudicator relay and a dedupe relay.
	for i, role := range []string{"adjudicator", "dedupe"} {
		fhub, fs := covK2Hub(t)
		fixPRStates(fhub, nil)
		got := captureFixDispatch(fhub)
		conn := fixConn(fhub, "alice", fixCaps(capFixPRInterrupt), time.Now())
		conn.role = role
		setDrain(fs.deps.Config, drainDeadline(time.Hour))
		fhub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 40 + i, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})
		fhub.dispatchFixes([]*ContributorConnection{conn}, false)
		if len(*got) != 1 {
			t.Errorf("a %s relay must still be given fix work during drain, got %d dispatches", role, len(*got))
		}
	}

	// Scheduled turn: allowed for both, as resolves roles.
	rs := drainRoleWorkServer(t)
	rcfg := rs.deps.Config
	rcfg.Agents["adjudicator"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	rcfg.Hub.ClankerAgentRoles = append(rcfg.Hub.ClankerAgentRoles, "adjudicator")
	rcfg.Hub.ClankerAgentGrants = append(rcfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "alice", Role: "adjudicator"})
	setDrain(rcfg, drainDeadline(time.Hour))
	for _, role := range []string{"dedupe", "adjudicator"} {
		got := producerAllowed(t, rs, "role="+role, "alice")
		if !got.Allowed || got.Refusal != "" || got.QueueEffect != config.QueueEffectResolves {
			t.Errorf("%s turn during drain = %+v, want allowed as a resolves role", role, got)
		}
	}

	// In-pod agents and status rows: cadence untouched, never marked.
	ds, g := drainTestServer(t)
	dcfg := ds.deps.Config
	dcfg.Agents["adjudicator"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	dcfg.Agents["dedupe"] = config.AgentConfig{Role: "dedupe", Enabled: true}
	for modeName, mode := range g.Modes {
		mode.Cadences["dedupe"] = "24h"
		g.Modes[modeName] = mode
	}
	engageDrain(t, ds, map[string]any{"action": "hold", "for_s": 7200})
	for modeName, mode := range g.Modes {
		if got := mode.Cadences["dedupe"]; got != "24h" {
			t.Errorf("mode %s: dedupe cadence = %q during drain, want its 24h untouched", modeName, got)
		}
		if got := mode.Cadences["adjudicator"]; got.IsPaused() {
			t.Errorf("mode %s: adjudicator was paused by drain", modeName)
		}
	}
	for _, a := range buildAgents(nil, dcfg, governor.State{Mode: "busy"}) {
		if a.Name != "dedupe" && a.Name != "adjudicator" {
			continue
		}
		if a.Effect != config.QueueEffectResolves || a.PauseSource != "" {
			t.Errorf("%s row = effect %q pauseSource %q, want a drainer with no drain marker", a.Name, a.Effect, a.PauseSource)
		}
	}
	rows := []FrontendClankerAgent{{Login: "alice", Role: "dedupe"}, {Login: "alice", Role: "adjudicator"}}
	stampClankerProducerDrain(rows, dcfg, now)
	for _, r := range rows {
		if r.PauseSource != "" {
			t.Errorf("Clanker row %s is marked %q", r.Role, r.PauseSource)
		}
	}
}

// Every held role is a producer and only a producer: classed produces, never
// resolves, and a relay of it is refused all work during Drain mode, rework
// included. redteam is named on purpose (owner: "redteam is a producer, not a
// consumer").
func TestDrainHeldRolesAreProducersNotDrainers(t *testing.T) {
	hub, s := drainRelayHub(t)
	cfg := s.deps.Config
	setDrain(cfg, drainDeadline(time.Hour))
	for _, role := range drainHeldRoles {
		if got := string(agentQueueEffect(cfg, role)); got != config.QueueEffectProduces {
			t.Errorf("%s class = %q, want produces", role, got)
		}
		msg := hub.producerDrainGate(drainRelay(role))
		if msg == nil || msg.Reason != taskUnavailableProducerDrain {
			t.Errorf("a %s relay was not refused during drain: %+v", role, msg)
		}
		if got := hub.selectFixOnlyTask(drainRelay(role)); got == nil || got.Reason != taskUnavailableProducerDrain {
			t.Errorf("a %s relay asking for fix-PR rework during drain = %+v, want %q", role, got, taskUnavailableProducerDrain)
		}
	}
	if got := string(agentQueueEffect(cfg, "redteam")); got == config.QueueEffectResolves || got == config.QueueEffectGates {
		t.Fatalf("redteam is classed %q; it is a producer", got)
	}
}
