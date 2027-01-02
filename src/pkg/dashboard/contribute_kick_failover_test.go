package dashboard

import (
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
)

// Kick failover tests (hivecommons/hive#29406), on the #29295 standby
// harness: a connected standby relay, a seeded status queue, and the lane's
// standby block. The difference from the auto-dispatch tests is the trigger:
// no suppressed lane and no degraded lane-health row — the offer is admitted
// because the kick itself died, which is the whole point (a lane that is
// neither paused nor degraded still must not withhold kick-shaped work from
// clankers of its role).

func kickFailoverConfig(switchOn bool) *config.Config {
	return &config.Config{
		Project: config.ProjectConfig{Org: "alice", Repos: []string{"repo"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{"scanner": {
				Mode: "ISSUES_AND_PRS",
				Standby: &config.StandbyConfig{
					Enabled:                true,
					KickFailover:           switchOn,
					MinModelCapability:     "T2",
					DailyCapPerContributor: 1,
				},
			}},
		},
		Hub: config.HubConfig{
			StandbyContributors: []string{"alice"},
			StandbyModelTiers: []config.StandbyModelTier{{
				Backend: "copilot",
				Model:   "gpt-5.4-mini",
				Tier:    "T2",
			}},
			StandbyItemTiers: []config.StandbyItemTier{{
				Repo:   "alice/repo",
				Label:  "standby-e2e-t3",
				Tier:   "T2",
				Signal: "tiny diff plus green tests",
			}},
		},
	}
}

// kickFailoverStatus seeds the queue WITHOUT a suppressed lane: the scanner
// lane is healthy by every existing trigger, so a dispatch here proves the
// kick's own death is what admitted the offer. Both rows carry the scanner
// lane assignment the admission queue uses to keep one lane's kick from
// matching another lane's work. Two rows let a test point the kick's refs at
// the second and prove the offer follows the refs, not the queue's head.
func kickFailoverStatus() *StatusPayload {
	return &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo",
		Full: "alice/repo",
		ActionableIssues: []any{
			map[string]any{
				"repo":   "alice/repo",
				"number": float64(1),
				"title":  "scan me first",
				"lane":   "scanner",
				"labels": []any{"standby-e2e-t3"},
			},
			map[string]any{
				"repo":   "alice/repo",
				"number": float64(2),
				"title":  "scan me second",
				"lane":   "scanner",
				"labels": []any{"standby-e2e-t3"},
			},
		},
	}}}
}

func connectKickFailoverRelay(t *testing.T, s *Server, tsURL string) *websocket.Conn {
	t.Helper()
	token, _ := registerWSUser(t, s, "alice")
	conn, _, err := websocket.DefaultDialer.Dial(tsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	readMsg(t, conn) // challenge
	if err := conn.WriteJSON(WSMessage{
		Type:              "auth_response",
		RegistrationToken: token,
		CLIBackend:        "copilot",
		Model:             "gpt-5.4-mini",
		Capabilities:      &ContributorCapabilities{RelayProtocolVersion: contributorProtocolVersion},
	}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	if msg := readMsg(t, conn); msg.Type != "auth_ok" {
		t.Fatalf("auth = %s: %s", msg.Type, msg.Reason)
	}
	if err := conn.WriteJSON(WSMessage{Type: "standby_declare", Seq: 2, Standby: &WSStandby{Lanes: []string{"scanner"}}}); err != nil {
		t.Fatalf("standby write: %v", err)
	}
	if msg := readMsg(t, conn); msg.Type != "standby_ack" {
		t.Fatalf("standby ack = %s: %s", msg.Type, msg.Reason)
	}
	return conn
}

func kickFailoverHarness(t *testing.T, cfg *config.Config) (*Server, *websocket.Conn) {
	t.Helper()
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.Config = cfg
	s.deps.GHClient = standbyRepoVisibilityClient(t, false, false)
	s.contributeHub.persistTaskLedgers = false
	s.statusMu.Lock()
	s.status = kickFailoverStatus()
	s.statusMu.Unlock()
	return s, connectKickFailoverRelay(t, s, wsURL(ts))
}

// TestKickFailoverOffersWithheldKickWorkToClanker is the motivating case:
// the scanner's kick was withheld by the per-agent quota hold on a lane that
// is neither paused nor degraded, and the kick's one issue ref is the work.
// The clanker of the role receives it as an ordinary standby task, with the
// standby lane marker the standby path always stamps.
func TestKickFailoverOffersWithheldKickWorkToClanker(t *testing.T) {
	s, conn := kickFailoverHarness(t, kickFailoverConfig(true))

	msg, err := s.contributeHub.OfferWithheldKick("scanner", []string{"alice/repo#2"},
		"provider quota exhausted: withholding agent kicks")
	if err != nil {
		t.Fatalf("OfferWithheldKick: %v", err)
	}
	assigned := readMsg(t, conn)
	if assigned.Type != "task_assign" {
		t.Fatalf("relay msg = %s: %s", assigned.Type, assigned.Reason)
	}
	if assigned.StandbyLane != "scanner" || assigned.StandbyTier != "T2" {
		t.Fatalf("standby markers = lane %q tier %q, want scanner/T2", assigned.StandbyLane, assigned.StandbyTier)
	}
	// The offer follows the kick's refs, not the queue's head: the refs name
	// #2 while #1 sits ahead of it in the queue.
	if assigned.Number != 2 {
		t.Fatalf("assigned issue #%d, want the kick's ref #2, not the queue head", assigned.Number)
	}
	if msg.TaskID != assigned.TaskID {
		t.Fatalf("hub task %q != relay task %q", msg.TaskID, assigned.TaskID)
	}
}

func TestKickFailoverMatchesOnlyTheKicksLane(t *testing.T) {
	s, conn := kickFailoverHarness(t, kickFailoverConfig(true))
	s.statusMu.Lock()
	first := s.status.Repos[0].ActionableIssues[0].(map[string]any)
	first["lane"] = "quality"
	s.statusMu.Unlock()

	msg, err := s.contributeHub.OfferWithheldKick("scanner",
		[]string{"alice/repo#1", "alice/repo#2"}, "provider quota exhausted")
	if err != nil {
		t.Fatalf("OfferWithheldKick: %v", err)
	}
	assigned := readMsg(t, conn)
	if assigned.Number != 2 || msg.Number != 2 {
		t.Fatalf("assigned number = relay %d, hub %d; want scanner-lane #2", assigned.Number, msg.Number)
	}
}

// TestKickFailoverDeliveryFailurePath covers the agent-down trigger through
// the Server entry point the governor cycle's onFailed effect calls: the
// native agent could not take the kick, and the same offer runs.
func TestKickFailoverDeliveryFailurePath(t *testing.T) {
	s, conn := kickFailoverHarness(t, kickFailoverConfig(true))

	s.OfferWithheldKickWork("scanner", []string{"alice/repo#1"}, "kick delivery failed: agent down")
	assigned := readMsg(t, conn)
	if assigned.Type != "task_assign" {
		t.Fatalf("relay msg = %s: %s", assigned.Type, assigned.Reason)
	}
	if assigned.StandbyLane != "scanner" {
		t.Fatalf("standby lane = %q, want scanner", assigned.StandbyLane)
	}
}

// TestKickFailoverSwitchOffKeepsWithhold is parity, not preference: a lane
// that did not opt in keeps today's behavior — the kick dies with the
// withhold and no clanker is dispatched. The refusal is the quiet one, so a
// hive that never opted in sees no per-cycle noise.
func TestKickFailoverSwitchOffKeepsWithhold(t *testing.T) {
	s, conn := kickFailoverHarness(t, kickFailoverConfig(false))

	_, err := s.contributeHub.OfferWithheldKick("scanner", []string{"alice/repo#1"},
		"provider quota exhausted: withholding agent kicks")
	if !strings.Contains(err.Error(), "kick failover is not configured") {
		t.Fatalf("switch-off error = %v, want the not-configured refusal", err)
	}
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("switch-off offer dispatched work to a clanker")
	}
	// The Server entry point stays silent for the same refusal.
	s.OfferWithheldKickWork("scanner", []string{"alice/repo#1"}, "provider quota exhausted: withholding agent kicks")
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("switch-off Server offer dispatched work to a clanker")
	}
}

// TestKickFailoverRequiresStandbyEnabled: the kick-failover switch is a
// widening of standby, not a second system — a lane without standby enabled
// gets standby's own refusal.
func TestKickFailoverRequiresStandbyEnabled(t *testing.T) {
	cfg := kickFailoverConfig(true)
	cfg.Agents["scanner"].Standby.Enabled = false
	s, _ := kickFailoverHarness(t, cfg)

	_, err := s.contributeHub.OfferWithheldKick("scanner", []string{"alice/repo#1"}, "provider quota exhausted")
	if err == nil || !strings.Contains(err.Error(), "standby_disabled") {
		t.Fatalf("standby-off error = %v, want standby_disabled", err)
	}
}

// TestKickFailoverNoDispatchableItemBehindKick: a kick whose refs match no
// offerable queue row (nothing behind it, or everything the ladder honestly
// withholds — here an operator hold) keeps today's behavior with the honest
// refusal, instead of a silent park.
func TestKickFailoverNoDispatchableItemBehindKick(t *testing.T) {
	cfg := kickFailoverConfig(true)
	cfg.Hub.ContributeQueueHold = []string{"alice/repo#1"}
	s, conn := kickFailoverHarness(t, cfg)

	_, err := s.contributeHub.OfferWithheldKick("scanner", []string{"alice/repo#1"}, "provider quota exhausted")
	if err == nil || !strings.Contains(err.Error(), "no dispatchable standby item behind the withheld kick") {
		t.Fatalf("held-row error = %v, want the no-dispatchable-item refusal", err)
	}
	_, err = s.contributeHub.OfferWithheldKick("scanner", []string{"alice/repo#99"}, "provider quota exhausted")
	if err == nil || !strings.Contains(err.Error(), "no dispatchable standby item behind the withheld kick") {
		t.Fatalf("unknown-ref error = %v, want the no-dispatchable-item refusal", err)
	}
	_, err = s.contributeHub.OfferWithheldKick("scanner", nil, "provider quota exhausted")
	if err == nil || !strings.Contains(err.Error(), "kick carried no issue refs") {
		t.Fatalf("no-refs error = %v, want the no-refs refusal", err)
	}
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("an offer with no dispatchable item dispatched work")
	}
}

// TestKickFailoverNoQualifiedContributor: clankers of the role connected but
// none qualified (here: none at all) keeps today's behavior with standby's
// own honest refusal — the offer never lowers the qualification bar to make
// a dispatch happen.
func TestKickFailoverNoQualifiedContributor(t *testing.T) {
	s, _ := kickFailoverHarness(t, kickFailoverConfig(true))
	// Drop the relay: connected clankers of the role, zero.
	s.contributeHub.mu.Lock()
	for _, conn := range s.contributeHub.connections {
		conn.mu.Lock()
		conn.standby = nil
		conn.mu.Unlock()
	}
	s.contributeHub.mu.Unlock()

	_, err := s.contributeHub.OfferWithheldKick("scanner", []string{"alice/repo#1"}, "provider quota exhausted")
	if err == nil || !strings.Contains(err.Error(), "no qualified standby contributor") {
		t.Fatalf("no-contributor error = %v, want the no-qualified-contributor refusal", err)
	}
}

// TestKickFailoverLaneEnabledCanonicalizesAgentNames pins the ONE derivation
// of kick-failover lane eligibility (KickFailoverLaneEnabled): the governor's
// release path and this package's offer routing both resolve it through the
// helper, so they cannot disagree about the same kick whatever spelling its
// target name carries — case and space drift, or a materialized replica
// (reviewer-2) reading the base agent's standby block.
func TestKickFailoverLaneEnabledCanonicalizesAgentNames(t *testing.T) {
	cfg := kickFailoverConfig(true)
	cfg.Agents["reviewer"] = config.AgentConfig{
		Enabled: true,
		Role:    "reviewer",
		Standby: &config.StandbyConfig{Enabled: true, KickFailover: true},
	}
	cfg.Agents["reviewer-2"] = config.AgentConfig{ReplicaOf: "reviewer", Enabled: true, Role: "reviewer"}

	for _, agent := range []string{"scanner", "Scanner", " reviewer ", "reviewer-2", "REVIEWER-2"} {
		if !KickFailoverLaneEnabled(cfg, agent) {
			t.Errorf("KickFailoverLaneEnabled(%q) = false, want the lane's opt-in", agent)
		}
	}
	for _, agent := range []string{"quality", "", "   "} {
		if KickFailoverLaneEnabled(cfg, agent) {
			t.Errorf("KickFailoverLaneEnabled(%q) = true, want no opt-in for an unconfigured lane", agent)
		}
	}
	if KickFailoverLaneEnabled(nil, "scanner") {
		t.Error("KickFailoverLaneEnabled(nil, ...) = true, want false with no config")
	}
	switchOff := kickFailoverConfig(false)
	if KickFailoverLaneEnabled(switchOff, "scanner") {
		t.Error("a lane without kick_failover passed the eligibility check")
	}
	standbyOff := kickFailoverConfig(true)
	standbyOff.Agents["scanner"].Standby.Enabled = false
	if KickFailoverLaneEnabled(standbyOff, "scanner") {
		t.Error("a lane without standby.enabled passed the eligibility check")
	}
	// The replica routes through the base's opt-in to its direct role-work
	// lane, the same lane kind its base resolves to.
	if !kickFailoverUsesDirectRoleWork(cfg, "reviewer-2") {
		t.Error("reviewer-2 was not routed to its direct role-work lane through the base's switch")
	}
}

func TestKickFailoverUsesDirectRoleWorkForPRLanes(t *testing.T) {
	cfg := kickFailoverConfig(true)
	for _, role := range []string{"reviewer", "ci-maintainer", "adjudicator"} {
		cfg.Agents[role] = config.AgentConfig{
			Enabled: true,
			Role:    role,
			Standby: &config.StandbyConfig{Enabled: true, KickFailover: true},
		}
	}
	for _, role := range []string{"reviewer", "ci-maintainer", "adjudicator"} {
		if !kickFailoverUsesDirectRoleWork(cfg, role) {
			t.Errorf("%s was sent to the issue admission queue instead of its direct role-work lane", role)
		}
	}
	if kickFailoverUsesDirectRoleWork(cfg, "scanner") {
		t.Fatal("scanner issue work must keep using the admission queue")
	}
	cfg.Agents["reviewer"] = config.AgentConfig{Enabled: true, Role: "reviewer", Standby: &config.StandbyConfig{Enabled: true}}
	if kickFailoverUsesDirectRoleWork(cfg, "reviewer") {
		t.Fatal("a lane without kick_failover opted into direct failover")
	}
}
