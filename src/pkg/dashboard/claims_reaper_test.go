package dashboard

import (
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/claims"
)

// The claim liveness reaper releases a contributor claim whose holder has had
// no live contributor connection for the grace window — the case the
// disconnect release cannot reach, because a killed relay, a restarted spoke
// or a restarted hub leaves no connection object to tear down. The release is
// asserted on the ledger itself (the claim is gone and the issue is offerable
// again), not on a log line or a call count.
func TestClaimReaper_ReleasesClaimWithNoLiveHolderAfterGrace(t *testing.T) {
	hub, _, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	if grace <= 0 {
		t.Fatalf("liveness grace is %v; expected a default window", grace)
	}
	t0 := time.Now()
	reaperSeedClaim(t, l, &t0, 24445, "c-worker#a", "worker", "a")

	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d claims inside the grace window, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24445); !ok {
		t.Fatal("claim was released before the grace window elapsed")
	}

	if n := hub.reapStaleHolderClaims(t0.Add(grace)); n != 1 {
		t.Fatalf("reaper released %d claims after the grace window, want 1", n)
	}
	if c, ok := l.Lookup("myorg/repo1", 24445); ok {
		t.Fatalf("claim %+v survived the grace window with no live holder", c)
	}
	// The freed issue is offerable again: HeldKeys is what selectTask and the
	// governor's in-flight filter read, so the next cycle no longer withholds it.
	if l.HeldKeys("")[claims.Key("myorg/repo1", 24445)] {
		t.Fatal("released issue is still withheld as held")
	}

	// Idempotent: running again releases nothing and panics on nothing.
	if n := hub.reapStaleHolderClaims(t0.Add(2 * grace)); n != 0 {
		t.Fatalf("second reaper pass released %d claims, want 0", n)
	}
}

// A holder with a live connection is never touched, however long the reaper
// runs.
func TestClaimReaper_LeavesClaimWithLiveHolderAlone(t *testing.T) {
	hub, _, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	c := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "a",
		lastPong:    t0,
		currentTask: &WSTaskAssign{TaskID: "t-live", Repo: "myorg/repo1", Number: 24141},
	}
	hub.mu.Lock()
	hub.connections["conn-a"] = c
	hub.mu.Unlock()
	reaperSeedClaim(t, l, &t0, 24141, identityOf(c), "worker", "a")

	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(10 * grace)} {
		c.mu.Lock()
		c.lastPong = at
		c.mu.Unlock()
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d claims with a live holder at %v, want 0", n, at)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 24141); !ok {
		t.Fatal("a live holder's claim was released")
	}
}

// A relay that reconnected under a rotated session label is a new identity to
// the hub but is demonstrably working the item, so the old session's claim is
// not reaped from under it.
func TestClaimReaper_LeavesClaimHeldOnALiveConnectionUnderAnotherSession(t *testing.T) {
	hub, _, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	conn := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "b",
		lastPong:    t0,
		currentTask: &WSTaskAssign{TaskID: "t-1", Repo: "myorg/repo1", Number: 5},
	}
	hub.mu.Lock()
	hub.connections["conn-b"] = conn
	hub.mu.Unlock()
	reaperSeedClaim(t, l, &t0, 5, "c-worker#a", "worker", "a")

	for _, at := range []time.Time{t0, t0.Add(2 * grace)} {
		conn.mu.Lock()
		conn.lastPong = at
		conn.mu.Unlock()
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d claims held on a live connection, want 0", n)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 5); !ok {
		t.Fatal("claim was released although a live connection holds the item")
	}
}

// A claim re-asserted inside the grace window restarts the clock: it is not
// released on the strength of the earlier observation, and only goes once the
// re-asserted revision itself has been absent for the full window.
func TestClaimReaper_DoesNotReleaseClaimReassertedInsideTheGraceWindow(t *testing.T) {
	hub, _, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	clock := time.Now()
	l.SetNow(func() time.Time { return clock })
	res, err := l.Claim(claims.Request{
		Repo: "myorg/repo1", Issue: 25250, Holder: "worker", HolderID: "c-worker#a",
		Kind: claims.KindContributor, Session: "a",
	})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("seed claim: outcome=%v err=%v", res.Outcome, err)
	}
	firstObserved := clock

	if n := hub.reapStaleHolderClaims(firstObserved); n != 0 {
		t.Fatalf("reaper released %d claims on first observation, want 0", n)
	}

	// The relay re-asserts the claim inside the window (the resume path
	// re-records it through claims.Ledger.Claim), which moves ExpiresAt.
	clock = firstObserved.Add(time.Minute)
	renewed, err := l.Claim(claims.Request{
		Repo: "myorg/repo1", Issue: 25250, Holder: "worker", HolderID: "c-worker#a",
		Kind: claims.KindContributor, Session: "a",
	})
	if err != nil || renewed.Outcome != claims.OutcomeRenewed {
		t.Fatalf("renew claim: outcome=%v err=%v", renewed.Outcome, err)
	}

	// The window since the FIRST observation has now elapsed, but only one
	// minute has passed since the re-assertion: the claim must survive.
	if n := hub.reapStaleHolderClaims(firstObserved.Add(grace + time.Minute)); n != 0 {
		t.Fatalf("reaper released %d re-asserted claims, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 25250); !ok {
		t.Fatal("a claim re-asserted inside the grace window was released")
	}

	// Once the re-asserted revision itself has been absent for the window,
	// it goes.
	if n := hub.reapStaleHolderClaims(firstObserved.Add(2*grace + 2*time.Minute)); n != 1 {
		t.Fatalf("reaper released %d claims after the re-asserted revision's window, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 25250); ok {
		t.Fatal("the re-asserted claim was never released")
	}
}

// A claim held for a covering PR is the PR-held sweep's, not the reaper's: it
// is supposed to outlive its holder's connection, and its release rule is the
// #24247 verdict (every covering PR merged, issue not partially addressed).
func TestClaimReaper_LeavesPRHeldClaimAlone(t *testing.T) {
	hub, _, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	c := reaperSeedClaim(t, l, &t0, 24142, "c-worker#a", "worker", "a")
	if _, ok := l.HoldForPR("c-worker#a", c.Key(), "myorg/repo1", 900); !ok {
		t.Fatal("seed PR hold")
	}
	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(5 * grace)} {
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d PR-held claims at %v, want 0", n, at)
		}
	}
	if held, ok := l.Lookup("myorg/repo1", 24142); !ok || held.PRNumber != 900 {
		t.Fatalf("PR-held claim = %+v (live %v), want it kept for PR 900", held, ok)
	}
}

// A person's claim is never reaped: it is theirs until they release it or its
// TTL lapses.
func TestClaimReaper_NeverReleasesHumanClaims(t *testing.T) {
	hub, _, l := claimsHub(t)
	reaperLaneStore(hub)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	l.SetNow(func() time.Time { return t0 })
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 21411, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}

	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(5 * grace)} {
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d human claims at %v, want 0", n, at)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 21411); !ok {
		t.Fatal("a human claim was released by the reaper")
	}
}

// reaperLaneStore installs an in-memory role-work lane claim store on the
// hub's server, so the reaper's "is a lane worker on it" read never touches a
// contributors directory on the host running the test.
func reaperLaneStore(hub *ContributeWSHub) *clankerLaneClaimStore {
	st := newClankerLaneClaimStore()
	hub.server.clankerLaneOnce.Do(func() { hub.server.clankerLaneStore = st })
	return hub.server.clankerLaneStore
}

// A contributor claim with no HolderID (a legacy write, or one rebuilt from
// the forge marker or an assignment) that no live worker is working hides the
// issue from every other contributor only until the liveness grace: after it,
// the reaper releases the claim and another contributor's relay is offered
// the issue (hivecommons/hive#26272).
func TestClaimReaper_ReleasesUnattributedContributorClaimNobodyWorks(t *testing.T) {
	hub, s, l := claimsHub(t)
	reaperLaneStore(hub)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	l.SetNow(func() time.Time { return t0 })
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 26272, Holder: "kellyaa", Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	setStatusIssues(s, intgIssue(26272, "nobody is on this", "someone", nil))
	other := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "other", ContributorID: "c-other", TrustTier: "contributor"},
		lastPong: t0,
	}
	hub.mu.Lock()
	hub.connections["conn-other"] = other
	hub.mu.Unlock()

	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d claims inside the grace window, want 0", n)
	}
	if n := hub.reapStaleHolderClaims(t0.Add(grace - time.Second)); n != 0 {
		t.Fatalf("reaper released %d claims before the grace window elapsed, want 0", n)
	}
	if msg := hub.selectTask(other); msg != nil && msg.Type == "task_assign" && msg.Number == 26272 {
		t.Fatalf("issue offered to another contributor while still claimed: %+v", msg)
	}
	if _, ok := l.Lookup("myorg/repo1", 26272); !ok {
		t.Fatal("unattributed claim released before the grace window elapsed")
	}

	if n := hub.reapStaleHolderClaims(t0.Add(grace)); n != 1 {
		t.Fatalf("reaper released %d claims after the grace window, want 1", n)
	}
	if c, ok := l.Lookup("myorg/repo1", 26272); ok {
		t.Fatalf("unattributed claim %+v survived the grace window with no live worker", c)
	}
	msg := hub.selectTask(other)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 26272 {
		t.Fatalf("freed issue not offered to another contributor's relay: %+v", msg)
	}
}

// An unattributed contributor claim on an item a relay connection is working
// (its currentTask is the item) is kept, whoever's connection it is.
func TestClaimReaper_KeepsUnattributedClaimWorkedOnARelay(t *testing.T) {
	hub, _, l := claimsHub(t)
	reaperLaneStore(hub)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	l.SetNow(func() time.Time { return t0 })
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 26273, Holder: "worker", Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	c := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "a",
		lastPong:    t0,
		currentTask: &WSTaskAssign{TaskID: "t-26273", Repo: "myorg/repo1", Number: 26273},
	}
	hub.mu.Lock()
	hub.connections["conn-worker"] = c
	hub.mu.Unlock()

	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(5 * grace)} {
		c.mu.Lock()
		c.lastPong = at
		c.mu.Unlock()
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d claims for an item a relay is working at %v", n, at)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 26273); !ok {
		t.Fatal("an unattributed claim on an item a relay is working was released")
	}
}

// A lane worker (REST role-work) holds a lane claim, not a relay task: a live
// lane claim on the item means someone is working it, so neither an
// unattributed nor an attributed contributor claim on it is reaped.
func TestClaimReaper_KeepsContributorClaimWhileALaneWorkerHoldsTheItem(t *testing.T) {
	hub, _, l := claimsHub(t)
	lanes := reaperLaneStore(hub)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	l.SetNow(func() time.Time { return t0 })
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 26274, Holder: "worker", Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	reaperSeedClaim(t, l, &t0, 26275, "c-worker#a", "worker", "a")
	for _, n := range []int{26274, 26275} {
		if _, _, conflict := lanes.Claim("coder", "myorg/repo1", n, string(clankerLaneIssues), "worker#lane-1"); conflict != nil {
			t.Fatalf("seed lane claim #%d: held by %+v", n, conflict)
		}
	}

	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(5 * grace)} {
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d claims on items a lane worker holds at %v", n, at)
		}
	}
	for _, n := range []int{26274, 26275} {
		if _, ok := l.Lookup("myorg/repo1", n); !ok {
			t.Fatalf("contributor claim on #%d released while a lane worker holds it", n)
		}
	}

	// Once the lane worker lets go, nobody is working the items and the grace
	// window runs from that observation.
	for _, n := range []int{26274, 26275} {
		lanes.Release("coder", "myorg/repo1", n, "worker#lane-1")
	}
	t1 := t0.Add(6 * grace)
	if n := hub.reapStaleHolderClaims(t1); n != 0 {
		t.Fatalf("reaper released %d claims the moment the lane worker let go, want 0", n)
	}
	if n := hub.reapStaleHolderClaims(t1.Add(grace)); n != 2 {
		t.Fatalf("reaper released %d claims after the grace window, want 2", n)
	}
}

// A hive agent's claim is not connection-backed, so the reaper proves absence
// from the agent's own process. A materialized replica that was scaled in or
// killed (the `scanner-3` case on hive's own hive, hivecommons/hive#25097)
// never runs again and must not park its issue until the agent TTL.
func TestClaimReaper_ReleasesAgentClaimWhenTheAgentIsNotRunning(t *testing.T) {
	hub, s, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	// `scanner-3` is not a running agent and nothing holds the item on a
	// connection: exactly the measured shape.
	s.deps.AgentLiveness = func(name string) bool { return false }
	c := reaperSeedAgentClaim(t, l, &t0, 25097, "scanner-3")

	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d agent claims inside the grace window, want 0", n)
	}
	if n := hub.reapStaleHolderClaims(t0.Add(grace)); n != 1 {
		t.Fatalf("reaper released %d dead-agent claims after the grace, want 1", n)
	}
	if got, ok := l.Lookup("myorg/repo1", 25097); ok {
		t.Fatalf("claim %+v survived the grace with no running agent", got)
	}
	if l.HeldKeys("")[c.Key()] {
		t.Fatal("the freed issue is still withheld as held")
	}
}

// A running agent keeps its claim however long the reaper runs — the replica
// is alive, just slow.
func TestClaimReaper_LeavesRunningAgentsClaimAlone(t *testing.T) {
	hub, s, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	s.deps.AgentLiveness = func(name string) bool { return name == "scanner-2" }
	reaperSeedAgentClaim(t, l, &t0, 25098, "scanner-2")

	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(10 * grace)} {
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d claims of a running agent at %v, want 0", n, at)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 25098); !ok {
		t.Fatal("a running agent's claim was released")
	}
}

// With no agent liveness source wired the hive cannot tell a dead agent from a
// live one, so agent claims are left to their own TTL rather than guessed at.
func TestClaimReaper_LeavesAgentClaimsWhenLivenessIsUnknown(t *testing.T) {
	hub, s, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	s.deps.AgentLiveness = nil
	s.deps.AgentMgr = nil
	reaperSeedAgentClaim(t, l, &t0, 25099, "scanner-3")

	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(5 * grace)} {
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d agent claims with no liveness source at %v, want 0", n, at)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 25099); !ok {
		t.Fatal("an agent claim was released although its liveness was unknown")
	}
}

// reaperSeedAgentClaim records one KindAgent claim (HolderID = the agent name,
// as ClaimOnStart stamps it) with the ledger clock pinned to now.
func reaperSeedAgentClaim(t *testing.T, l *claims.Ledger, now *time.Time, issue int, agent string) claims.Claim {
	t.Helper()
	l.SetNow(func() time.Time { return *now })
	res, err := l.Claim(claims.Request{
		Repo: "myorg/repo1", Issue: issue, Holder: agent, HolderID: agent, Kind: claims.KindAgent,
	})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("seed agent claim #%d: outcome=%v err=%v", issue, res.Outcome, err)
	}
	return res.Claim
}

// reaperSeedClaim records one contributor claim with the ledger clock pinned
// to now.
func reaperSeedClaim(t *testing.T, l *claims.Ledger, now *time.Time, issue int, holderID, holder, session string) claims.Claim {
	t.Helper()
	l.SetNow(func() time.Time { return *now })
	res, err := l.Claim(claims.Request{
		Repo: "myorg/repo1", Issue: issue, Holder: holder, HolderID: holderID,
		Kind: claims.KindContributor, Session: session,
	})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("seed claim #%d: outcome=%v err=%v", issue, res.Outcome, err)
	}
	return res.Claim
}

// fakeAgentStatus is the one-method status reader claimAgentRunningFrom needs.
type fakeAgentStatus struct {
	proc *crux.Process
	err  error
}

func (f fakeAgentStatus) GetStatusFast(string) (*crux.Process, error) { return f.proc, f.err }

// Every runtime state is classified deliberately. A sandboxed agent has no
// process between kicks and sits in StateIdle; a paused agent is one an
// operator parked. Both are live holders, so reaping them would release the
// claim of an agent that is still there every time a kick ended — the opposite
// error from a claim outliving its holder.
func TestClaimReaper_AgentStateLiveness(t *testing.T) {
	for _, tc := range []struct {
		state crux.ProcessState
		alive bool
	}{
		{crux.StateRunning, true},
		{crux.StateIdle, true},
		{crux.StatePaused, true},
		{crux.StateStopped, false},
		{crux.StateFailed, false},
	} {
		alive, known := claimAgentRunningFrom(fakeAgentStatus{proc: &crux.Process{State: tc.state}}, "scanner")
		if !known || alive != tc.alive {
			t.Errorf("state %q: alive=%v known=%v, want alive=%v known=true", tc.state, alive, known, tc.alive)
		}
	}

	// The runtime positively says the agent is not defined: gone, an answer.
	alive, known := claimAgentRunningFrom(fakeAgentStatus{err: crux.AgentNotFoundError{Name: "scanner-3"}}, "scanner-3")
	if !known || alive {
		t.Fatalf("not-found lookup: alive=%v known=%v, want alive=false known=true", alive, known)
	}

	// A lookup that could not answer says nothing about the agent: unknown,
	// which the reaper must not read as gone (a relaunch storm holds the
	// manager lock and would otherwise reap live agents).
	if _, known := claimAgentRunningFrom(fakeAgentStatus{err: errors.New("agent scanner status unavailable: manager busy")}, "scanner"); known {
		t.Fatal("a busy manager lookup was read as a verdict")
	}
	if _, known := claimAgentRunningFrom(nil, "scanner"); known {
		t.Fatal("a nil status reader was read as a verdict")
	}
}

// A claim recorded by another hive must never be released here: this hive's
// runtime would answer "not found" for that hive's agent, and the claim is not
// this hive's to release.
func TestClaimReaper_LeavesForeignHiveAgentClaimAlone(t *testing.T) {
	hub, s, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	s.deps.AgentLiveness = func(string) bool { return false }
	s.deps.Config.HiveID = "this-hive"

	l.SetHive("other-hive")
	foreign := reaperSeedAgentClaim(t, l, &t0, 25100, "scanner-3")
	for _, at := range []time.Time{t0, t0.Add(grace), t0.Add(5 * grace)} {
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d foreign-hive claims at %v, want 0", n, at)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 25100); !ok {
		t.Fatalf("foreign-hive claim %s was released", foreign.Key())
	}

	// Same shape, stamped by this hive: released once the grace elapses.
	l.SetHive("this-hive")
	own := reaperSeedAgentClaim(t, l, &t0, 25101, "scanner-3")
	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d claims inside the window, want 0", n)
	}
	if n := hub.reapStaleHolderClaims(t0.Add(grace)); n != 1 {
		t.Fatalf("reaper released %d of this hive's dead-agent claims after the grace, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", own.Issue); ok {
		t.Fatal("this hive's dead-agent claim survived the grace")
	}
}

// Rule B (hivecommons/hive#25060 follow-up): a claim whose holder is CONNECTED
// but is not working the item is still an orphan. #25357 only handles a holder
// with no connection at all, so a relay that sat connected and idle held the
// item for hours. The short idle grace releases it.
func TestClaimReaper_ReleasesClaimHeldByConnectedButIdleHolder(t *testing.T) {
	hub, _, l := claimsHub(t)
	t0 := time.Now()
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:  "a",
		lastPong: t0,
		// No currentTask: the connection is fresh but is not working anything.
	}
	hub.mu.Lock()
	hub.connections["conn-idle"] = c
	hub.mu.Unlock()
	reaperSeedClaim(t, l, &t0, 24142, identityOf(c), "worker", "a")

	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d claims on first observation, want 0", n)
	}
	c.mu.Lock()
	c.lastPong = t0.Add(claimIdleHolderGrace - time.Second)
	c.mu.Unlock()
	if n := hub.reapStaleHolderClaims(t0.Add(claimIdleHolderGrace - time.Second)); n != 0 {
		t.Fatalf("reaper released %d claims inside the idle grace, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24142); !ok {
		t.Fatal("a connected-but-idle holder's claim was released before its grace")
	}
	if n := hub.reapStaleHolderClaims(t0.Add(claimIdleHolderGrace)); n != 1 {
		t.Fatalf("reaper released %d claims after the idle grace, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24142); ok {
		t.Fatal("a connected holder that was not working the item kept the claim")
	}
}

// A holder that IS working the item (fresh connection, currentTask == item)
// keeps it however long the reaper runs.
func TestClaimReaper_LeavesClaimBeingWorkedByConnectedHolder(t *testing.T) {
	hub, _, l := claimsHub(t)
	t0 := time.Now()
	c := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "a",
		lastPong:    t0,
		currentTask: &WSTaskAssign{TaskID: "t-working", Repo: "myorg/repo1", Number: 24143},
	}
	hub.mu.Lock()
	hub.connections["conn-working"] = c
	hub.mu.Unlock()
	reaperSeedClaim(t, l, &t0, 24143, identityOf(c), "worker", "a")

	for _, at := range []time.Time{t0, t0.Add(claimIdleHolderGrace), t0.Add(10 * claimIdleHolderGrace)} {
		c.mu.Lock()
		c.lastPong = at
		c.mu.Unlock()
		if n := hub.reapStaleHolderClaims(at); n != 0 {
			t.Fatalf("reaper released %d claims for a holder working the item at %v", n, at)
		}
	}
	if _, ok := l.Lookup("myorg/repo1", 24143); !ok {
		t.Fatal("a claim being worked was released")
	}
}

// A connection that is busy with a DIFFERENT item is not working this one, so
// the claim is an orphan after the idle grace.
func TestClaimReaper_ReleasesClaimWhenConnectedHolderWorksAnotherItem(t *testing.T) {
	hub, _, l := claimsHub(t)
	t0 := time.Now()
	c := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "a",
		lastPong:    t0,
		currentTask: &WSTaskAssign{TaskID: "t-other", Repo: "myorg/repo1", Number: 99},
	}
	hub.mu.Lock()
	hub.connections["conn-other"] = c
	hub.mu.Unlock()
	reaperSeedClaim(t, l, &t0, 24144, identityOf(c), "worker", "a")

	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d claims on first observation, want 0", n)
	}
	c.mu.Lock()
	c.lastPong = t0.Add(claimIdleHolderGrace)
	c.mu.Unlock()
	if n := hub.reapStaleHolderClaims(t0.Add(claimIdleHolderGrace)); n != 1 {
		t.Fatalf("reaper released %d claims, want 1 for the item nobody was working", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24144); ok {
		t.Fatal("an item the connected holder was not working kept its claim")
	}
}

// A human's live claim is theirs until they release it or its TTL lapses; the
// reaper never treats it as an orphan.
func TestClaimReaper_LeavesHumanClaimAlone(t *testing.T) {
	hub, _, l := claimsHub(t)
	t0 := time.Now()
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 24145, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	if n := hub.reapStaleHolderClaims(t0.Add(50 * claimIdleHolderGrace)); n != 0 {
		t.Fatalf("reaper released %d human claims, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24145); !ok {
		t.Fatal("a human's live claim was released")
	}
}

// A holder that was absent past the idle grace must not be released the
// instant it reconnects connected-but-idle. The absence clock measures the
// liveness predicate; reconnecting changes the predicate, so a fresh full idle
// grace starts at the transition. Without the reset, the earlier absent-since
// timestamp carried over and released a live worker immediately.
func TestClaimReaper_ReconnectedIdleHolderGetsFreshIdleGrace(t *testing.T) {
	hub, _, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	if grace <= claimIdleHolderGrace {
		t.Fatalf("liveness grace %v must exceed the idle grace %v for this test", grace, claimIdleHolderGrace)
	}
	t0 := time.Now()
	reaperSeedClaim(t, l, &t0, 24146, "c-worker#a", "worker", "a")

	// Absent for longer than the idle grace. The liveness grace is longer, so
	// the claim is still held at every observation.
	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d claims on the first absence observation, want 0", n)
	}
	absent := t0.Add(claimIdleHolderGrace + time.Minute)
	if n := hub.reapStaleHolderClaims(absent); n != 0 {
		t.Fatalf("reaper released %d claims inside the liveness grace, want 0", n)
	}

	// Reconnect connected-but-idle at that instant.
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:  "a",
		lastPong: absent,
		// No currentTask: fresh but not working anything.
	}
	hub.mu.Lock()
	hub.connections["conn-back"] = c
	hub.mu.Unlock()
	if n := hub.reapStaleHolderClaims(absent); n != 0 {
		t.Fatalf("reaper released %d claims the instant the holder reconnected, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24146); !ok {
		t.Fatal("a reconnected idle holder's claim was released on the old absence clock")
	}

	// Still connected and still not working: it goes only after a full idle
	// grace measured from the reconnection.
	almost := absent.Add(claimIdleHolderGrace - time.Second)
	c.mu.Lock()
	c.lastPong = almost
	c.mu.Unlock()
	if n := hub.reapStaleHolderClaims(almost); n != 0 {
		t.Fatalf("reaper released %d claims inside the fresh idle grace, want 0", n)
	}
	due := absent.Add(claimIdleHolderGrace)
	c.mu.Lock()
	c.lastPong = due
	c.mu.Unlock()
	if n := hub.reapStaleHolderClaims(due); n != 1 {
		t.Fatalf("reaper released %d claims after the fresh idle grace, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24146); ok {
		t.Fatal("an item nobody was working survived the fresh idle grace")
	}
}

// The reverse transition: a holder that sat connected-idle for a while and
// then disappears must serve a full liveness grace from the disappearance, not
// the tail of the idle clock it was on.
func TestClaimReaper_HolderGoingAbsentGetsFreshLivenessGrace(t *testing.T) {
	hub, _, l := claimsHub(t)
	grace := hub.claimLivenessGrace()
	t0 := time.Now()
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:  "a",
		lastPong: t0,
		// No currentTask: connected but idle.
	}
	hub.mu.Lock()
	hub.connections["conn-idle-2"] = c
	hub.mu.Unlock()
	reaperSeedClaim(t, l, &t0, 24147, identityOf(c), "worker", "a")

	// Connected-idle: the clock starts at t0 under the idle grace.
	if n := hub.reapStaleHolderClaims(t0); n != 0 {
		t.Fatalf("reaper released %d claims on the first idle observation, want 0", n)
	}
	connectedFor := t0.Add(time.Minute)
	c.mu.Lock()
	c.lastPong = connectedFor
	c.mu.Unlock()
	if n := hub.reapStaleHolderClaims(connectedFor); n != 0 {
		t.Fatalf("reaper released %d claims while the holder was still connected-idle, want 0", n)
	}

	// The holder now disappears. Without a clock reset the old t0 timestamp
	// would release at t0+grace; with one it must survive until
	// connectedFor+grace.
	hub.mu.Lock()
	delete(hub.connections, "conn-idle-2")
	hub.mu.Unlock()
	if n := hub.reapStaleHolderClaims(connectedFor); n != 0 {
		t.Fatalf("reaper released %d claims at the transition to absent, want 0", n)
	}
	if n := hub.reapStaleHolderClaims(t0.Add(grace)); n != 0 {
		t.Fatalf("reaper released %d claims before a full liveness grace from the disappearance, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24147); !ok {
		t.Fatal("a claim was released on the old connected-idle clock")
	}
	if n := hub.reapStaleHolderClaims(connectedFor.Add(grace)); n != 1 {
		t.Fatalf("reaper released %d claims after a full liveness grace from the disappearance, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24147); ok {
		t.Fatal("an absent holder's claim survived a full liveness grace")
	}
}
