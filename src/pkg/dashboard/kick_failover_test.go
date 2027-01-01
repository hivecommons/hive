package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
)

// Tests for standby kick failover (hivecommons/hive#29406): a withheld or
// undeliverable kick's work offered to standby clankers of the lane's role
// through the existing standby dispatch path.

func kickFailoverConfig(auto bool, kickFailover bool) *config.Config {
	return &config.Config{
		Project: config.ProjectConfig{Org: "alice", Repos: []string{"repo"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{"scanner": {
				Mode: "ISSUES_AND_PRS",
				Standby: &config.StandbyConfig{
					Enabled:                true,
					AutoDispatch:           auto,
					KickFailover:           kickFailover,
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

// kickFailoverStatus is a lane the governor has NOT paused, the lane-health
// latch has NOT degraded, and nobody opted into parity — every pre-#29406
// standby trigger is absent, so only a kick-failover mark can open the gate.
// The issue carries no lane field: kick-shaped work (the scanner's cadence
// kick over the actionable band) has no admission-queue rows of the lane's
// own name, which is exactly the gap #29406 closes.
func kickFailoverStatus(number int) *StatusPayload {
	return &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo",
		Full: "alice/repo",
		ActionableIssues: []any{map[string]any{
			"repo":   "alice/repo",
			"number": float64(number),
			"title":  "tiny standby item",
			"labels": []any{"standby-e2e-t3"},
		}},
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

func kickFailoverHarness(t *testing.T, cfg *config.Config, connect bool) (*Server, *websocket.Conn, *httptest.Server) {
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
	s.status = kickFailoverStatus(7)
	s.statusMu.Unlock()
	if !connect {
		return s, nil, ts
	}
	return s, connectKickFailoverRelay(t, s, wsURL(ts)), ts
}

// The latch records a mark, serves it while live, and clears it on delivery.
func TestKickFailoverLatchNoteActiveClear(t *testing.T) {
	var l kickFailoverLatch
	now := testNow()
	if _, ok := l.active("scanner", now); ok {
		t.Fatal("empty latch reported an active mark")
	}
	l.note(" Scanner ", []string{"alice/repo#7"}, "kick withheld: provider quota exhausted", now)
	m, ok := l.active("scanner", now)
	if !ok {
		t.Fatal("noted mark is not active")
	}
	if m.reason != "kick withheld: provider quota exhausted" || len(m.refs) != 1 || m.refs[0] != "alice/repo#7" {
		t.Fatalf("mark = %+v, want the noted refs and reason", m)
	}
	l.clear("scanner")
	if _, ok := l.active("scanner", now); ok {
		t.Fatal("cleared mark is still active")
	}
}

// A mark older than the TTL reads as absent: the governor re-notes a live
// condition every cycle, so a stale mark must not hold the gate open forever.
func TestKickFailoverLatchMarkExpires(t *testing.T) {
	var l kickFailoverLatch
	now := testNow()
	l.note("scanner", nil, "kick delivery failed: agent down", now)
	if _, ok := l.active("scanner", now.Add(kickFailoverTTL-time.Second)); !ok {
		t.Fatal("mark inside the TTL is not active")
	}
	if _, ok := l.active("scanner", now.Add(kickFailoverTTL+time.Second)); ok {
		t.Fatal("mark past the TTL is still active")
	}
}

// Eligibility is the mark AND the switch: neither alone opens the gate, and
// a disabled standby block never fails a kick over.
func TestKickFailoverEligibleLane(t *testing.T) {
	latch := &kickFailoverLatch{}
	cfg := kickFailoverConfig(true, true)
	now := testNow()
	if kickFailoverEligibleLane(latch, cfg, "scanner", now) {
		t.Fatal("lane without a mark is eligible")
	}
	latch.note("scanner", []string{"alice/repo#7"}, "kick withheld", now)
	if !kickFailoverEligibleLane(latch, cfg, "scanner", now) {
		t.Fatal("lane with a mark and the switch is not eligible")
	}
	noSwitch := kickFailoverConfig(true, false)
	latch2 := &kickFailoverLatch{}
	latch2.note("scanner", []string{"alice/repo#7"}, "kick withheld", now)
	if kickFailoverEligibleLane(latch2, noSwitch, "scanner", now) {
		t.Fatal("lane with a mark but no switch is eligible")
	}
	disabled := kickFailoverConfig(true, true)
	disabled.Agents["scanner"].Standby.Enabled = false
	latch3 := &kickFailoverLatch{}
	latch3.note("scanner", []string{"alice/repo#7"}, "kick withheld", now)
	if kickFailoverEligibleLane(latch3, disabled, "scanner", now) {
		t.Fatal("lane with a mark and the switch but standby disabled is eligible")
	}
	if kickFailoverEligibleLane(latch, nil, "scanner", now) {
		t.Fatal("nil config made a lane eligible")
	}
}

// standbyDispatchLanes adds exactly the kick-failover lanes to the suppressed
// list, and nothing when no lane opted in.
func TestStandbyDispatchLanesIncludeKickFailover(t *testing.T) {
	s, _, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), false)
	status := kickFailoverStatus(7)
	if got := s.standbyDispatchLanes(status); len(got) != 0 {
		t.Fatalf("lanes without a mark = %v, want none", got)
	}
	s.NoteKickFailover("scanner", []string{"alice/repo#7"}, "kick withheld: provider quota exhausted")
	got := s.standbyDispatchLanes(status)
	if len(got) != 1 || got[0] != "scanner" {
		t.Fatalf("lanes with a mark = %v, want [scanner]", got)
	}
}

// Acceptance 1 and 2 (hivecommons/hive#29406): a kick withheld by the
// per-agent quota hold, or one whose delivery to the native agent failed,
// has its work dispatched to a qualified standby clanker of the lane's role
// — a task_assign with every standby guard intact — on a lane no other
// trigger (paused, degraded, parity) covers.
func TestKickFailoverDispatchesWithheldOrFailedKickWork(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"withheld by quota", "kick withheld: provider quota exhausted"},
		{"delivery failed", "kick delivery failed: send failed: pane closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), true)
			// Without a mark this is exactly the motivating failure
			// (hivecommons/hive#29406): the kick-shaped lane has no
			// admission-queue rows of its own name, so the standby path
			// answers "no dispatchable standby item in lane".
			if _, err := s.contributeHub.DispatchStandby("scanner", ""); err == nil || !strings.Contains(err.Error(), "no dispatchable standby item in lane") {
				t.Fatalf("unmarked lane dispatch error = %v, want the no-item-in-lane refusal", err)
			}
			s.NoteKickFailover("scanner", []string{"alice/repo#7"}, tc.reason)
			msg, err := s.contributeHub.DispatchStandby("scanner", "")
			if err != nil {
				t.Fatalf("DispatchStandby after mark: %v", err)
			}
			if msg.Type != "task_assign" || msg.Number != 7 || msg.StandbyLane != "scanner" {
				t.Fatalf("msg = %+v, want a task_assign of issue #7 on the scanner lane", msg)
			}
			// The auto path reaches the same dispatcher through
			// standbyDispatchLanes: one cycle, one assignment.
			s2, conn2, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), true)
			s2.NoteKickFailover("scanner", []string{"alice/repo#7"}, tc.reason)
			s2.contributeHub.AutoDispatchStandby(s2.standbyDispatchLanes(kickFailoverStatus(7)))
			auto := readMsg(t, conn2)
			if auto.Type != "task_assign" || auto.Number != 7 {
				t.Fatalf("auto dispatch msg = %+v, want a task_assign of issue #7", auto)
			}
		})
	}
}

// Acceptance 3 (hivecommons/hive#29406): a kick delivered to the native
// agent routes nothing to clankers — the mark clears on delivery, and the
// lane reads exactly as it did before the kick failed.
func TestKickFailoverDeliveredKickRoutesNothing(t *testing.T) {
	s, conn, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), true)
	s.NoteKickFailover("scanner", []string{"alice/repo#7"}, "kick withheld: provider quota exhausted")
	s.ClearKickFailover("scanner")
	if _, err := s.contributeHub.DispatchStandby("scanner", ""); err == nil || !strings.Contains(err.Error(), "no dispatchable standby item in lane") {
		t.Fatalf("delivered-kick lane dispatch error = %v, want today's no-item-in-lane refusal", err)
	}
	s.contributeHub.AutoDispatchStandby(s.standbyDispatchLanes(kickFailoverStatus(7)))
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("auto dispatch assigned work after the kick was delivered")
	}
}

// Acceptance 4 (hivecommons/hive#29406): a lane without the switch, or with
// no dispatchable work behind the kick, keeps today's behaviour with an
// honest log line naming why.
func TestKickFailoverHonestRefusals(t *testing.T) {
	t.Run("switch off keeps today's behaviour", func(t *testing.T) {
		s, _, _ := kickFailoverHarness(t, kickFailoverConfig(true, false), true)
		s.NoteKickFailover("scanner", []string{"alice/repo#7"}, "kick withheld: provider quota exhausted")
		_, err := s.contributeHub.DispatchStandby("scanner", "")
		if err == nil || !strings.Contains(err.Error(), "no dispatchable standby item in lane") {
			t.Fatalf("switch-off dispatch error = %v, want today's no-item-in-lane refusal", err)
		}
	})
	t.Run("no dispatchable work behind the kick", func(t *testing.T) {
		s, _, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), true)
		s.NoteKickFailover("scanner", []string{"alice/repo#999"}, "kick withheld: provider quota exhausted")
		_, err := s.contributeHub.DispatchStandby("scanner", "")
		if err == nil || !strings.Contains(err.Error(), "no dispatchable standby item behind lane") {
			t.Fatalf("no-work dispatch error = %v, want the withheld kick named", err)
		}
	})
	t.Run("gate names the missing trigger on an item-shaped lane", func(t *testing.T) {
		s, _, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), true)
		// A queue row carrying the lane's own name is found without the
		// refs join, so the gate — not the item selection — refuses, and
		// its error names every condition including kick failover.
		s.statusMu.Lock()
		st := kickFailoverStatus(7)
		st.Repos[0].ActionableIssues[0].(map[string]any)["lane"] = "scanner"
		s.status = st
		s.statusMu.Unlock()
		_, err := s.contributeHub.DispatchStandby("scanner", "")
		if err == nil || !strings.Contains(err.Error(), "no kick withheld or undeliverable") {
			t.Fatalf("gate error = %v, want the kick-failover condition named", err)
		}
	})
	t.Run("no qualified standby clanker of the role", func(t *testing.T) {
		s, _, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), false)
		s.NoteKickFailover("scanner", []string{"alice/repo#7"}, "kick withheld: provider quota exhausted")
		_, err := s.contributeHub.DispatchStandby("scanner", "")
		if err == nil || !strings.Contains(err.Error(), "no qualified standby contributor") {
			t.Fatalf("no-clanker dispatch error = %v, want the missing contributor named", err)
		}
	})
	t.Run("auto dispatch still requires auto_dispatch", func(t *testing.T) {
		s, conn, _ := kickFailoverHarness(t, kickFailoverConfig(false, true), true)
		s.NoteKickFailover("scanner", []string{"alice/repo#7"}, "kick withheld: provider quota exhausted")
		s.contributeHub.AutoDispatchStandby(s.standbyDispatchLanes(kickFailoverStatus(7)))
		conn.SetReadDeadline(testReadDeadline())
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatal("auto_dispatch=false sent an assignment")
		}
	})
}

// A mark's refs are the kick's own canonical identity keys — the same
// spelling the scheduler writes into KickMessage.IssueRefs — matched against
// the admission queue rows' identityKey, so an external-source kick
// ("owner/repo!ENG-1") joins as exactly as a GitHub one.
func TestKickFailoverRefsMatchExternalIdentities(t *testing.T) {
	s, _, _ := kickFailoverHarness(t, kickFailoverConfig(true, true), false)
	s.NoteKickFailover("scanner", []string{"alice/repo!ENG-1", " "}, "kick delivery failed: agent down")
	refs, reason := s.contributeHub.kickFailoverRefs("scanner")
	if len(refs) != 1 || !refs["alice/repo!ENG-1"] {
		t.Fatalf("refs = %v, want only alice/repo!ENG-1", refs)
	}
	if reason != "kick delivery failed: agent down" {
		t.Fatalf("reason = %q, want the noted reason", reason)
	}
	s.ClearKickFailover("scanner")
	if refs, _ := s.contributeHub.kickFailoverRefs("scanner"); refs != nil {
		t.Fatalf("refs after clear = %v, want none", refs)
	}
}
