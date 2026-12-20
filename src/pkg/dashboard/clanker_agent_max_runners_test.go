package dashboard

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// registerClankerRunner puts a live, admitted Clanker connection for login and
// role into the hub registry, which is what the cap counts.
func registerClankerRunner(hub *ContributeWSHub, id, login, role string) *ContributorConnection {
	c := &ContributorConnection{
		connID:  id,
		profile: &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "trusted"},
		role:    role,
		// clankerAgent is the server's own record of how the connection was
		// admitted, so setting it here is the same state an admitted relay has.
		clankerAgent:         true,
		clankerAgentAdmitted: true,
		// A fresh pong: the cap, like the fleet view, counts live runners only.
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	if hub.connections == nil {
		hub.connections = map[string]*ContributorConnection{}
	}
	hub.connections[id] = c
	hub.mu.Unlock()
	return c
}

// cappedScannerHub admits alice for scanner with the given max_runners.
func cappedScannerHub(t *testing.T, maxRunners int) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"scanner"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "alice", Role: "scanner", MaxRunners: maxRunners},
	}
	return hub, s
}

// TestClankerRunnerCapDefaultsToNoCap is the "default unchanged" case: a grant
// with no max_runners admits any number of runners, exactly as before the cap
// existed.
func TestClankerRunnerCapDefaultsToNoCap(t *testing.T) {
	hub, _ := cappedScannerHub(t, 0)
	for i := 0; i < 40; i++ {
		registerClankerRunner(hub, fmt.Sprintf("peer-%d", i), "alice", "scanner")
	}
	if ok, reason := clankerClaim(hub, "alice", "trusted", "scanner"); !ok {
		t.Fatalf("an uncapped grant refused runner 41: %s", reason)
	}
}

// TestClankerRunnerCapAdmitsUnderTheLimit covers the under-cap case, including
// that runners for a different login or role, an ordinary (non-Clanker) relay
// for the same login and role, and a connection with no profile are not
// charged against the grant.
func TestClankerRunnerCapAdmitsUnderTheLimit(t *testing.T) {
	hub, _ := cappedScannerHub(t, 2)
	registerClankerRunner(hub, "alice-1", "alice", "scanner")
	registerClankerRunner(hub, "bob-1", "bob", "scanner")
	registerClankerRunner(hub, "alice-2", "alice", "quality")
	plain := registerClankerRunner(hub, "alice-plain", "alice", "scanner")
	plain.clankerAgent = false
	plain.clankerAgentAdmitted = false
	ghost := registerClankerRunner(hub, "ghost", "alice", "scanner")
	ghost.profile = nil
	if ok, reason := clankerClaim(hub, "alice", "trusted", "scanner"); !ok {
		t.Fatalf("second runner under a cap of 2 was refused: %s", reason)
	}
	if n := hub.clankerRunnerCount("alice", "scanner", nil); n != 1 {
		t.Fatalf("alice/scanner counts %d runners, want 1 (only the admitted Clanker)", n)
	}
}

// TestClankerRunnerCapRefusesAtTheLimit is the required "at cap refused with
// the reason" case. The reason must name the limit an operator set as well as
// the live count, even when the two differ.
func TestClankerRunnerCapRefusesAtTheLimit(t *testing.T) {
	hub, _ := cappedScannerHub(t, 2)
	registerClankerRunner(hub, "alice-1", "alice", "scanner")
	registerClankerRunner(hub, "alice-2", "alice", "scanner")
	ok, reason := clankerClaim(hub, "alice", "trusted", "scanner")
	if ok {
		t.Fatal("a third runner was admitted at a cap of 2")
	}
	for _, want := range []string{"max_runners", "limit of 2", "alice"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("refusal reason %q does not name %q", reason, want)
		}
	}
	registerClankerRunner(hub, "alice-3", "alice", "scanner")
	_, reason = clankerClaim(hub, "alice", "trusted", "scanner")
	for _, want := range []string{"running 3", "limit of 2"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("over-cap refusal %q does not name %q", reason, want)
		}
	}
}

// TestClankerRunnerCapIgnoresStaleConnections: a relay that died without a
// clean close drops out of the fleet view after wsHeartbeatTimeout, and must
// stop holding a cap slot at the same moment, or the card reports running 0
// while a new runner is refused for no visible reason.
func TestClankerRunnerCapIgnoresStaleConnections(t *testing.T) {
	hub, s := cappedScannerHub(t, 1)
	stale := registerClankerRunner(hub, "alice-stale", "alice", "scanner")
	stale.lastPong = time.Now().Add(-wsHeartbeatTimeout - time.Second)
	if n := s.clankerRunnerCounts(time.Now())["alice"]["scanner"]; n != 0 {
		t.Fatalf("the report counts %d stale runner(s), want 0", n)
	}
	if ok, reason := clankerClaim(hub, "alice", "trusted", "scanner"); !ok {
		t.Fatalf("a stale connection held the only cap slot: %s", reason)
	}
	stale.lastPong = time.Now()
	if ok, _ := clankerClaim(hub, "alice", "trusted", "scanner"); ok {
		t.Fatal("a fresh runner did not fill a cap of 1")
	}
}

// TestLaneClaimCapIsEnforcedUnderOneLock: the role-work claim surface counts
// and takes inside the store's lock, so concurrent claims for distinct items
// cannot each see room and together exceed max_runners. A renewal of an item
// the holder already has is never refused.
func TestLaneClaimCapIsEnforcedUnderOneLock(t *testing.T) {
	store := newClankerLaneClaimStore()
	if _, status, _, running := store.ClaimCapped("scanner", "o/r", 1, "issue_lane", "alice", 1); status != "claimed" || running != 1 {
		t.Fatalf("first claim = %q running %d", status, running)
	}
	if _, status, _, running := store.ClaimCapped("scanner", "o/r", 2, "issue_lane", "alice", 1); status != "at_cap" || running != 1 {
		t.Fatalf("second item at a cap of 1 = %q running %d, want at_cap 1", status, running)
	}
	if _, status, _, _ := store.ClaimCapped("scanner", "o/r", 1, "issue_lane", "alice", 1); status != "renewed" {
		t.Fatalf("renewing the held item at cap = %q, want renewed", status)
	}
	if _, status, _, _ := store.ClaimCapped("scanner", "o/r", 2, "issue_lane", "alice", 0); status != "claimed" {
		t.Fatalf("no cap still refused: %q", status)
	}
	if _, status, _, _ := store.ClaimCapped("quality", "o/r", 3, "issue_lane", "alice", 1); status != "claimed" {
		t.Fatalf("another role's claim was charged against scanner: %q", status)
	}

	racing := newClankerLaneClaimStore()
	const limit, attempts = 3, 40
	var wg sync.WaitGroup
	for i := 1; i <= attempts; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			racing.ClaimCapped("scanner", "o/r", n, "issue_lane", "alice", limit)
		}(i)
	}
	wg.Wait()
	if held := racing.CountByHolder("scanner", "alice"); held != limit {
		t.Fatalf("%d racing claims left alice holding %d, want exactly %d", attempts, held, limit)
	}
}

// TestClankerRunnerCapRemovalAdmitsAgain is the required "cap removed admitted
// again" case.
func TestClankerRunnerCapRemovalAdmitsAgain(t *testing.T) {
	hub, s := cappedScannerHub(t, 1)
	registerClankerRunner(hub, "alice-1", "alice", "scanner")
	if ok, _ := clankerClaim(hub, "alice", "trusted", "scanner"); ok {
		t.Fatal("a second runner was admitted at a cap of 1")
	}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}}
	if ok, reason := clankerClaim(hub, "alice", "trusted", "scanner"); !ok {
		t.Fatalf("removing max_runners still refused: %s", reason)
	}
}

// TestClankerRunnerCapExcludesTheRunnerItself: a runner already inside the cap
// must keep passing its own heartbeat re-check, which is the same admission
// call. Counting self would refuse every runner at a cap of 1. When a second
// runner appears over the cap, the one that took the role first keeps passing
// and only the newer one is refused.
func TestClankerRunnerCapExcludesTheRunnerItself(t *testing.T) {
	hub, _ := cappedScannerHub(t, 1)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	self := registerClankerRunner(hub, "alice-1", "alice", "scanner")
	self.roleSince = base
	if ok, reason := hub.clankerAgentStillAllowed(self); !ok {
		t.Fatalf("the only runner was refused by its own heartbeat: %s", reason)
	}
	newer := registerClankerRunner(hub, "alice-2", "alice", "scanner")
	newer.roleSince = base.Add(time.Minute)
	if ok, reason := hub.clankerAgentStillAllowed(self); !ok {
		t.Fatalf("the oldest runner inside a cap of 1 was refused by its heartbeat: %s", reason)
	}
	if ok, reason := hub.clankerAgentStillAllowed(newer); ok {
		t.Fatal("a runner over the cap kept passing its heartbeat")
	} else if !strings.Contains(reason, "max_runners") {
		t.Fatalf("heartbeat refusal %q does not name the limit", reason)
	}
}

// TestClankerRunnerCapLoweredKeepsTheOldestRunners: with three live runners
// and the cap lowered to two, the re-validation must refuse exactly the newest
// runner. Before the runners were ranked, each counted the other two against
// the limit of two and all three were closed, leaving none.
func TestClankerRunnerCapLoweredKeepsTheOldestRunners(t *testing.T) {
	hub, s := cappedScannerHub(t, 3)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	oldest := registerClankerRunner(hub, "alice-1", "alice", "scanner")
	oldest.roleSince = base
	middle := registerClankerRunner(hub, "alice-2", "alice", "scanner")
	middle.roleSince = base.Add(time.Minute)
	newest := registerClankerRunner(hub, "alice-3", "alice", "scanner")
	newest.roleSince = base.Add(2 * time.Minute)
	for _, c := range []*ContributorConnection{oldest, middle, newest} {
		if ok, reason := hub.clankerAgentStillAllowed(c); !ok {
			t.Fatalf("runner %s inside a cap of 3 was refused: %s", c.connID, reason)
		}
	}

	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{
		{Login: "alice", Role: "scanner", MaxRunners: 2},
	}
	hub.RevalidateClankerAgents()

	for _, c := range []*ContributorConnection{oldest, middle} {
		c.mu.Lock()
		kept := c.clankerAgent
		c.mu.Unlock()
		if !kept {
			t.Fatalf("runner %s, one of the oldest two, was revoked when the cap dropped to 2", c.connID)
		}
	}
	newest.mu.Lock()
	kept := newest.clankerAgent
	newest.mu.Unlock()
	if kept {
		t.Fatal("the newest runner kept its grant when the cap dropped to 2")
	}
	// The two survivors keep passing their own heartbeats at the lowered cap.
	for _, c := range []*ContributorConnection{oldest, middle} {
		if ok, reason := hub.clankerAgentStillAllowed(c); !ok {
			t.Fatalf("surviving runner %s failed its heartbeat at the lowered cap: %s", c.connID, reason)
		}
	}
	// A fourth runner is still refused: the two survivors fill the cap.
	if ok, _ := clankerClaim(hub, "alice", "trusted", "scanner"); ok {
		t.Fatal("a new runner was admitted while two live runners fill a cap of 2")
	}
}

// TestClankerRunnerCapLoweredTieBreaksOnConnID: runners that took their role
// at the same instant are ordered by connection id, so the outcome is still
// deterministic rather than depending on map iteration.
func TestClankerRunnerCapLoweredTieBreaksOnConnID(t *testing.T) {
	hub, _ := cappedScannerHub(t, 1)
	same := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	first := registerClankerRunner(hub, "alice-a", "alice", "scanner")
	first.roleSince = same
	second := registerClankerRunner(hub, "alice-b", "alice", "scanner")
	second.roleSince = same
	if ok, reason := hub.clankerAgentStillAllowed(first); !ok {
		t.Fatalf("the lower connection id lost the tie-break: %s", reason)
	}
	if ok, _ := hub.clankerAgentStillAllowed(second); ok {
		t.Fatal("both tied runners passed at a cap of 1")
	}
}
