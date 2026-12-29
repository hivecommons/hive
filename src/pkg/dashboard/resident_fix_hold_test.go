package dashboard

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#26253: the resident fixer's kick and a worker's claim are
// decided under one lock, at the moment of the kick, so whichever comes
// second is refused.

const residentHoldWorker = oneFixerFarm + "#" + oneFixerWorker

func residentHoldServer(t *testing.T) (*Server, *ContributeWSHub) {
	t.Helper()
	s, hub := oneFixerTestServer(t)
	residentFixerTestState(t)
	return s, hub
}

// The worker claims after the plan saw a free PR and before the kick is sent.
func TestReserveResidentFixWorkerClaimedSincePlan(t *testing.T) {
	s, _ := residentHoldServer(t)
	if _, held := s.ReviewFixerHeld(oneFixerRepo, oneFixerPR); held {
		t.Fatal("the plan's read: nobody holds the PR yet")
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("claim between plan and kick = %d %v", code, body)
	}
	done, holder, ok := s.ReserveResidentFix(oneFixerRepo, oneFixerPR, residentFixerHead, "scanner")
	if ok || holder != residentHoldWorker {
		t.Fatalf("reserve = %q, %v; want refused, naming %s", holder, ok, residentHoldWorker)
	}
	done(false)
	if _, held := s.residentFixerOn(s.residentFixState(), oneFixerRepo, oneFixerPR, "", s.residentFixTTL(), time.Now()); held {
		t.Fatal("a refused kick left a hold behind")
	}
}

// The same with a relay's dispatch booked between plan and kick.
func TestReserveResidentFixRelayDispatchedSincePlan(t *testing.T) {
	s, hub := residentHoldServer(t)
	relay := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	if msg := hub.dispatchFixes([]*ContributorConnection{relay}, false); msg == nil {
		t.Fatal("the relay was handed nothing")
	}
	if _, holder, ok := s.ReserveResidentFix(oneFixerRepo, oneFixerPR, "", "scanner"); ok {
		t.Fatalf("the fixer was let onto a PR a relay works (holder %q)", holder)
	}
}

// The fixer is first: from the moment its kick is being sent, before any
// state file names it, a lane claim and a relay booking are refused. A send
// that fails gives the PR back.
func TestReserveResidentFixRefusesWorkersWhileKickInFlight(t *testing.T) {
	s, hub := residentHoldServer(t)
	done, _, ok := s.ReserveResidentFix(oneFixerRepo, oneFixerPR, residentFixerHead, "scanner")
	if !ok {
		t.Fatal("a free PR was refused to the fixer")
	}
	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR)
	if code != http.StatusConflict || body["status"] != "held" || body["held_by"] != "scanner" {
		t.Fatalf("claim while the kick is in flight = %d %v, want 409 held by scanner", code, body)
	}
	unlock, free := hub.lockFixersForDispatch([]fixqueue.Item{{Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: "any-head"}}, fixerAsker{})
	unlock()
	if free {
		t.Fatal("a relay booking was allowed while the kick is in flight")
	}
	if _, holder, ok := s.ReserveResidentFix(oneFixerRepo, oneFixerPR, residentFixerHead, "other-agent"); ok || holder != "scanner" {
		t.Fatalf("a second hive agent's fix kick = %q, %v; want refused", holder, ok)
	}
	done(false)
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("claim after the send failed = %d %v, want claimed", code, body)
	}
}

// A claim whose stored reads were made before the kick is still refused: the
// hold is read under the lock, not before it.
func TestReserveResidentFixRefusesClaimDecidedAfterIt(t *testing.T) {
	s, _ := residentHoldServer(t)
	claims := s.clankerLaneClaims()
	claims.fixerExclusionMu.Lock()
	type answer struct {
		blocked *clankerLaneClaim
		unlock  func()
	}
	got := make(chan answer, 1)
	go func() {
		blocked, _, unlock := s.lockLaneFixClaim(clankerLaneIssues, "scanner", oneFixerRepo, oneFixerPR, residentHoldWorker)
		got <- answer{blocked, unlock}
	}()
	// The claim is on its way (its reads may be done, its decision is not)
	// when the kick records its hold in the critical section it owns.
	s.residentHolds.mu.Lock()
	s.residentHolds.holds = append(s.residentHolds.holds, &residentFixHold{fix: review.PendingFix{
		Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: residentFixerHead, Agent: "scanner", Dispatched: time.Now()}})
	s.residentHolds.mu.Unlock()
	claims.fixerExclusionMu.Unlock()
	a := <-got
	a.unlock()
	if a.blocked == nil || a.blocked.Holder != "scanner" {
		t.Fatalf("claim decided after the kick's hold = %+v, want blocked by scanner", a.blocked)
	}
}

// Kick and claim started together, many times: exactly one of them wins.
func TestReserveResidentFixAndClaimExactlyOneWins(t *testing.T) {
	s, _ := residentHoldServer(t)
	const rounds = 40
	for i := range rounds {
		var wg sync.WaitGroup
		var fixer bool
		var done func(bool)
		var code int
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			done, _, fixer = s.ReserveResidentFix(oneFixerRepo, oneFixerPR, residentFixerHead, "scanner")
		}()
		go func() {
			defer wg.Done()
			<-start
			code, _ = oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR)
		}()
		close(start)
		wg.Wait()
		if worker := code == http.StatusOK; worker == fixer {
			t.Fatalf("round %d: worker claimed %v (%d), fixer kicked %v; want exactly one", i, worker, code, fixer)
		}
		done(false)
		s.clankerLaneClaims().Release("scanner", oneFixerRepo, oneFixerPR, residentHoldWorker)
	}
}

// The hold follows the kicked turn: kept past the fixer's own push while the
// turn runs, dropped when the turn ends (also for the kick's row in the state
// file) and at the TTL.
func TestReserveResidentFixHoldEndsWithTheSession(t *testing.T) {
	s, _ := residentHoldServer(t)
	kickAt := time.Now()
	proc := &crux.Process{State: crux.StateRunning, LastKick: &kickAt}
	s.residentProcessHook = func(string) *crux.Process { return proc }
	done, _, ok := s.ReserveResidentFix(oneFixerRepo, oneFixerPR, "head-before-push", "scanner")
	if !ok {
		t.Fatal("refused on a free PR")
	}
	done(true)
	// The board already lists another head: the fixer pushed and still works.
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusConflict {
		t.Fatalf("claim while the turn runs on = %d %v, want held", code, body)
	}
	row := review.PendingFix{Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: residentFixerHead, Agent: "scanner", Attempts: 1, Dispatched: kickAt.Add(-time.Minute)}
	residentFixerTestState(t, row)
	proc = &crux.Process{State: crux.StateRunning, LastKick: &kickAt, KickOutcome: crux.KickOutcome{Kind: crux.KickOutcomeEnded, At: time.Now(), KickAt: kickAt}}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("claim after the fixer's turn ended = %d %v, want claimed", code, body)
	}
}

func TestReserveResidentFixHoldTimesOut(t *testing.T) {
	s, _ := residentHoldServer(t)
	kickAt := time.Now()
	s.residentProcessHook = func(string) *crux.Process {
		return &crux.Process{State: crux.StateRunning, LastKick: &kickAt}
	}
	done, _, _ := s.ReserveResidentFix(oneFixerRepo, oneFixerPR, residentFixerHead, "scanner")
	done(true)
	if code, _ := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusConflict {
		t.Fatalf("claim inside the window = %d, want held", code)
	}
	s.residentHolds.holds[0].deliveredAt = time.Now().Add(-s.residentFixTTL() - time.Second)
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("claim after the window = %d %v, want claimed", code, body)
	}
}

// Restart: the worker's claim is only on disk, and still refuses the kick.
func TestReserveResidentFixReadsStoredClaimAfterRestart(t *testing.T) {
	s, _ := residentHoldServer(t)
	if code, _ := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("claim = %d", code)
	}
	ledger := clankerLaneClaimsLedgerPath()
	if ledger == "" {
		t.Fatal("the test server has no claim ledger")
	}
	restarted := &Server{deps: s.deps, logger: s.logger}
	if restarted.clankerLaneClaims() == s.clankerLaneClaims() {
		t.Fatal("the restarted server shares the old claim store")
	}
	if _, holder, ok := restarted.ReserveResidentFix(oneFixerRepo, oneFixerPR, residentFixerHead, "scanner"); ok || holder != residentHoldWorker {
		t.Fatalf("kick after a restart = %q, %v; want refused by the stored claim", holder, ok)
	}
}

// With the feature off the fixer is as before: never refused, nothing held.
func TestReserveResidentFixSettingOff(t *testing.T) {
	s, _ := residentHoldServer(t)
	if code, _ := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("claim = %d", code)
	}
	hiveReworkSetting(s, false)
	done, _, ok := s.ReserveResidentFix(oneFixerRepo, oneFixerPR, residentFixerHead, "scanner")
	done(true)
	if !ok || len(s.residentHolds.holds) != 0 {
		t.Fatalf("setting off: ok %v, holds %d; want allowed and nothing recorded", ok, len(s.residentHolds.holds))
	}
}
