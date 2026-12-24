package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// tightTrustedTier is a tier row no second task fits under: one concurrent
// task, one an hour, one a day. scannerClankerConn is "trusted".
var tightTrustedTier = config.TierRate{MaxPerHour: 1, MaxPerDay: 1, MaxConcurrent: 1}

// twoActionableIssues gives selection two scanner-lane issues, so a refusal
// in these tests is the limit under test and never an empty queue.
func twoActionableIssues(s *Server) {
	setStatusIssues(s,
		map[string]any{"number": float64(1), "title": "first", "author": "bob", "labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "second", "author": "bob", "labels": []any{"stage/010-actionable"}},
	)
}

// ordinaryAliceConn is a relay session of the same account as
// scannerClankerConn that did not come through the Clanker grant path.
func ordinaryAliceConn() *ContributorConnection {
	return &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"},
		lastPong: time.Now(),
	}
}

func registerConns(hub *ContributeWSHub, conns map[string]*ContributorConnection) {
	hub.mu.Lock()
	for id, c := range conns {
		hub.connections[id] = c
	}
	hub.mu.Unlock()
}

// TestTierMeterKey pins who hub.tier_limits meter: every connection under its
// account, except a Clanker-run agent holding a role.
func TestTierMeterKey(t *testing.T) {
	profile := &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"}
	cases := []struct {
		name string
		conn *ContributorConnection
		want string
	}{
		{"nil connection", nil, ""},
		{"ordinary relay", &ContributorConnection{profile: profile}, "c-alice"},
		{"ordinary relay with a session shares the account key", &ContributorConnection{profile: profile, session: "relay-b"}, "c-alice"},
		{"ordinary relay claiming a delegatable role", &ContributorConnection{profile: profile, role: "scanner"}, "c-alice"},
		{"Clanker-run agent with its role", &ContributorConnection{profile: profile, role: "scanner", clankerAgent: true}, ""},
		{"Clanker flag without a role", &ContributorConnection{profile: profile, clankerAgent: true}, "c-alice"},
		{"demoted Clanker (admitted once, flag cleared)", &ContributorConnection{profile: profile, role: "scanner", clankerAgentAdmitted: true}, "c-alice"},
		{"no contributor id falls back to the login", &ContributorConnection{profile: &ContributorProfile{GitHubUsername: "bob"}}, "bob"},
	}
	for _, tc := range cases {
		if got := tierMeterKey(tc.conn); got != tc.want {
			t.Errorf("%s: tierMeterKey = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestClankerFleetIsNotCappedByTierLimits is hivecommons/hive#26130: a granted
// Clanker fleet under one login is sized by its grant, so a runner is handed
// work while the account is at or over every tier_limits cap, and what it is
// handed is not stamped against the account.
func TestClankerFleetIsNotCappedByTierLimits(t *testing.T) {
	hub, s := scannerClankerHub(t, []string{"bug"})
	s.deps.Config.Hub.TierLimits = map[string]config.TierRate{"trusted": tightTrustedTier}

	busy := scannerClankerConn()
	busy.currentTask = &WSTaskAssign{TaskID: "t-held", Repo: "myorg/other", Number: 5}
	second := scannerClankerConn()
	third := scannerClankerConn()
	registerConns(hub, map[string]*ContributorConnection{"busy": busy, "second": second, "third": third})
	// The account has also used up its hourly and daily allowance.
	hub.recordAssignment("c-alice", time.Now())

	twoActionableIssues(s)
	if msg := hub.selectTask(second); msg == nil || msg.Type != "task_assign" {
		t.Fatalf("second Clanker runner must be handed work past max_concurrent/max_per_hour/max_per_day, got %+v", msg)
	}
	if msg := hub.selectTask(third); msg == nil || msg.Type != "task_assign" {
		t.Fatalf("third Clanker runner must be handed work too, got %+v", msg)
	}
	if hour, day := hub.rateWindowCounts("c-alice", time.Now()); hour != 1 || day != 1 {
		t.Fatalf("Clanker assignments were stamped against the account: hour=%d day=%d, want the 1 seeded stamp", hour, day)
	}
}

// TestOrdinaryRelayStaysMeteredBesideAClankerFleet is the negative half: the
// tier still caps the account's ordinary relay sessions exactly as before
// (#2436, #2566, #23486), and the fleet's tasks are not counted against them.
func TestOrdinaryRelayStaysMeteredBesideAClankerFleet(t *testing.T) {
	hub, s := scannerClankerHub(t, []string{"bug"})
	s.deps.Config.Hub.TierLimits = map[string]config.TierRate{"trusted": {MaxPerHour: 1, MaxPerDay: 5, MaxConcurrent: 1}}

	runner := scannerClankerConn()
	runner.currentTask = &WSTaskAssign{TaskID: "t-runner", Repo: "myorg/other", Number: 5}
	first := ordinaryAliceConn()
	first.session = "relay-a"
	second := ordinaryAliceConn()
	second.session = "relay-b"
	registerConns(hub, map[string]*ContributorConnection{"runner": runner, "first": first, "second": second})

	// The runner's task is not one of the account's tier slots, so the first
	// ordinary session is served although max_concurrent is 1.
	twoActionableIssues(s)
	if msg := hub.selectTask(first); msg == nil || msg.Type != "task_assign" {
		t.Fatalf("an ordinary relay must not be refused for a task its account's Clanker runner holds, got %+v", msg)
	}
	// Its own task does count: the second ordinary session is at the cap.
	if msg := hub.selectTask(second); msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableConcurrencyLimit {
		t.Fatalf("second ordinary session must be refused with %s, got %+v", taskUnavailableConcurrencyLimit, msg)
	}
	// And its assignment was stamped: with the task gone the hourly cap refuses.
	first.mu.Lock()
	first.currentTask = nil
	first.mu.Unlock()
	if msg := hub.selectTask(second); msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableHourlyLimit {
		t.Fatalf("second ordinary session must be refused with %s, got %+v", taskUnavailableHourlyLimit, msg)
	}
	// A relay that merely claims the role, without the Clanker grant path, is
	// an ordinary relay: still metered.
	roleRelay := ordinaryAliceConn()
	roleRelay.role = "scanner"
	s.deps.Config.Hub.ContributeDelegatableRoles = []string{"scanner"}
	registerConns(hub, map[string]*ContributorConnection{"role-relay": roleRelay})
	if msg := hub.selectTask(roleRelay); msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableHourlyLimit {
		t.Fatalf("an ordinary relay claiming the role must stay metered (%s), got %+v", taskUnavailableHourlyLimit, msg)
	}
	// The fleet beside it is still served.
	idleRunner := scannerClankerConn()
	registerConns(hub, map[string]*ContributorConnection{"idle-runner": idleRunner})
	if msg := hub.selectTask(idleRunner); msg == nil || msg.Type != "task_assign" {
		t.Fatalf("the Clanker runner must still be served while the ordinary sessions are capped, got %+v", msg)
	}
}

// TestRoleCoverage_ClankerRunnerIsNotDroppedForTheAccountAllowance: RoleCoverage
// reads the same key as selection, so a Clanker runner whose account has used
// up its hourly allowance still covers its lane (selection would hand it the
// next item), while an ordinary relay of that account acting as the role does
// not.
func TestRoleCoverage_ClankerRunnerIsNotDroppedForTheAccountAllowance(t *testing.T) {
	hub, s := scannerClankerHub(t, []string{"bug"})
	s.deps.Config.Hub.TierLimits = map[string]config.TierRate{"trusted": tightTrustedTier}
	now := time.Now()
	hub.recordAssignment("c-alice", now.Add(-time.Minute))

	ordinary := ordinaryAliceConn()
	ordinary.role = "scanner"
	ordinary.lastPong = now
	registerConns(hub, map[string]*ContributorConnection{"ordinary": ordinary})
	if got := hub.RoleCoverage(now); got != nil {
		t.Fatalf("an ordinary relay at its hourly limit counted as cover: %+v", got)
	}

	runner := scannerClankerConn()
	runner.lastPong = now
	registerConns(hub, map[string]*ContributorConnection{"runner": runner})
	got := hub.RoleCoverage(now)
	if _, ok := got["scanner"]; !ok {
		t.Fatalf("a Clanker runner was dropped from coverage for an allowance that does not meter it: %+v", got)
	}
}
