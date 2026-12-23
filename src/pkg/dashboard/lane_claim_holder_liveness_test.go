package dashboard

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// The dead-holder release (hivecommons/hive#25724) must never take a claim
// from a worker that is alive. These tests pin the rules that keep it from
// doing so: a renewing holder is never judged, a process that has just
// started (or never saw the holder) proves nothing by its empty presence, an
// instance holder is judged by ITS presence and not its login's, and an item
// that keeps losing its holder is backed off instead of re-offered forever.

const (
	livenessTestRepo   = "org/r"
	livenessTestNumber = 7
	livenessTestRole   = "scanner"
	// livenessTestGrace is the holder grace the store-level tests use, and
	// livenessTestTTL a claim TTL longer than it, so the presence test binds
	// inside the claim's lifetime.
	livenessTestGrace = 10 * time.Minute
	livenessTestTTL   = time.Hour
)

// livenessTestStore is a store whose presence authority reads every holder
// absent, at a clock the test drives.
func livenessTestStore(at *time.Time) *clankerLaneClaimStore {
	st := newClankerLaneClaimStoreWithTTL(livenessTestTTL)
	st.now = func() time.Time { return *at }
	st.holderLive = func(string, string, string, int) bool { return false }
	return st
}

func livenessTestClaim(t *testing.T, st *clankerLaneClaimStore, holder string) {
	t.Helper()
	if _, status, _ := st.Claim(livenessTestRole, livenessTestRepo, livenessTestNumber, clankerLaneSourceFixCI, holder); status != "claimed" {
		t.Fatalf("claim by %s = %q, want claimed", holder, status)
	}
}

// (a) Renewing is proof of life. A holder whose presence reads absent and
// whose claim is older than the grace is still renewed, released by its own
// release, and re-claimed as a renewal - it is never given up as dead by the
// very call that proves it is alive.
func TestLaneClaimRenewingHolderIsNeverJudgedDead(t *testing.T) {
	at := time.Now()
	st := livenessTestStore(&at)
	st.holderGrace = livenessTestGrace
	livenessTestClaim(t, st, "alice#w1")

	// Older than the grace, presence absent: the renewal still lands.
	at = at.Add(2 * livenessTestGrace)
	renewed, status, _ := st.Renew(livenessTestRole, livenessTestRepo, livenessTestNumber, "alice#w1")
	if status != "renewed" || !renewed.RenewedAt.Equal(at) {
		t.Fatalf("renew by the holder past the grace = %q (%+v), want renewed", status, renewed)
	}
	// The renewal is fresh evidence: the claim is in flight again.
	if _, held := st.liveClaim(livenessTestRole, livenessTestRepo, livenessTestNumber); !held {
		t.Fatal("a just-renewed claim read as not in flight")
	}
	if got := st.SweepStaleHolders(at); len(got) != 0 {
		t.Fatalf("sweep released a just-renewed claim: %+v", got)
	}

	// The same holder claiming its own item again is a renewal too.
	at = at.Add(2 * livenessTestGrace)
	if _, status, _ := st.Claim(livenessTestRole, livenessTestRepo, livenessTestNumber, clankerLaneSourceFixCI, "alice#w1"); status != "renewed" {
		t.Fatalf("re-claim by the holder past the grace = %q, want renewed", status)
	}

	// And its own release is ITS release: recorded with its reason and
	// settling the item, not swallowed as a dead-holder release.
	at = at.Add(2 * livenessTestGrace)
	status, _, settled := st.ReleaseWithOutcome(livenessTestRole, livenessTestRepo, livenessTestNumber, "alice#w1", "completed", clankerLaneReleaseHeadPushed, "abc")
	if status != "released" || !settled {
		t.Fatalf("holder release past the grace = %q settled=%v, want released and settled", status, settled)
	}
	recs := st.Releases()
	if len(recs) != 1 || recs[0].Reason != clankerLaneReleaseHeadPushed {
		t.Fatalf("release audit = %+v, want only the holder's own head_pushed release", recs)
	}
}

// (a) The grace is the presence window, not half the claim TTL. At the
// default shape - a TTL shorter than the presence window - one missed renewal
// (the holder renews at a third of the TTL) must not release the claim: the
// TTL is what ends a dead holder's claim there.
func TestLaneClaimGraceIsNotCappedInsideTheTTL(t *testing.T) {
	const ttl = time.Minute
	at := time.Now()
	st := newClankerLaneClaimStoreWithTTL(ttl)
	st.now = func() time.Time { return at }
	st.holderLive = func(string, string, string, int) bool { return false }
	st.holderGrace = 15 * time.Minute
	livenessTestClaim(t, st, "alice#w1")
	if got := st.holderGraceEffective(); got != 15*time.Minute {
		t.Fatalf("effective grace = %v, want the presence window uncapped", got)
	}

	// Two thirds of the TTL: one renewal was missed, the claim is unexpired.
	at = at.Add(ttl * 2 / 3)
	if got := st.SweepStaleHolders(at); len(got) != 0 {
		t.Fatalf("sweep released a claim one missed renewal old: %+v", got)
	}
	if _, held := st.liveClaim(livenessTestRole, livenessTestRepo, livenessTestNumber); !held {
		t.Fatal("a claim one missed renewal old read as not in flight")
	}
	if _, status, blocked := st.Claim(livenessTestRole, livenessTestRepo, livenessTestNumber, clankerLaneSourceFixCI, "bob#w2"); status != "held" || blocked == nil {
		t.Fatalf("a second worker's claim = %q, want held", status)
	}
	// Past the TTL the claim ends as it always did, with no dead-holder
	// release recorded.
	at = at.Add(ttl)
	if _, held := st.liveClaim(livenessTestRole, livenessTestRepo, livenessTestNumber); held {
		t.Fatal("an expired claim is still held")
	}
	if recs := st.Releases(); len(recs) != 0 {
		t.Fatalf("release audit = %+v, want none", recs)
	}
}

// (b) After a restart presence is empty while the claims come back from the
// ledger. Inside the boot grace nothing is judged, so the restored claims are
// not all released on the first poll; past it an absent holder is released.
func TestLaneClaimBootGraceKeepsRestoredClaims(t *testing.T) {
	const bootGrace = 5 * time.Minute
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	at := time.Now()

	before := livenessTestStore(&at)
	before.holderLive = nil
	before.setLedgerPath(path)
	livenessTestClaim(t, before, "alice#w1")

	// The restart: a new process reads the claim back; its presence is empty.
	at = at.Add(time.Minute)
	after := livenessTestStore(&at)
	after.startedAt = at
	after.bootGrace = bootGrace
	after.setLedgerPath(path)

	at = at.Add(bootGrace - time.Second)
	if got := after.SweepStaleHolders(at); len(got) != 0 {
		t.Fatalf("sweep inside the boot grace released restored claims: %+v", got)
	}
	if _, held := after.liveClaim(livenessTestRole, livenessTestRepo, livenessTestNumber); !held {
		t.Fatal("a restored claim read as not in flight inside the boot grace")
	}
	if _, status, _ := after.Claim(livenessTestRole, livenessTestRepo, livenessTestNumber, clankerLaneSourceFixCI, "bob#w2"); status != "held" {
		t.Fatalf("a second worker took a restored claim inside the boot grace: %q", status)
	}

	at = at.Add(2 * time.Second)
	got := after.SweepStaleHolders(at)
	if len(got) != 1 || got[0].Reason != clankerLaneReleaseHolderAbsent || got[0].Holder != "alice#w1" {
		t.Fatalf("sweep past the boot grace = %+v, want the absent holder released", got)
	}
}

// (b) The boot grace is the configured hub.clanker_lane_holder_boot_grace_s
// with its documented default, and the server's store is wired to the
// process start and to that live value.
func TestLaneClaimBootGraceFromConfig(t *testing.T) {
	want := time.Duration(config.DefaultClankerLaneHolderBootGraceS) * time.Second
	if got := clankerLaneHolderBootGraceFromConfig(nil); got != want {
		t.Fatalf("nil config boot grace = %v, want %v", got, want)
	}
	if got := clankerLaneHolderBootGraceFromConfig(&config.Config{}); got != want {
		t.Fatalf("unset boot grace = %v, want the default %v", got, want)
	}
	cfg := &config.Config{}
	cfg.Hub.ClankerLaneHolderBootGraceS = 42
	if got := clankerLaneHolderBootGraceFromConfig(cfg); got != 42*time.Second {
		t.Fatalf("configured boot grace = %v, want 42s", got)
	}

	_, s := clankerReviewTestHub(t)
	st := s.clankerLaneClaims()
	if st.holderLive == nil || st.bootGraceSource == nil {
		t.Fatal("the server's store has no presence authority or no boot grace source")
	}
	if !st.startedAt.Equal(s.startedAt) || st.startedAt.IsZero() {
		t.Fatalf("store startedAt = %v, want the process start %v", st.startedAt, s.startedAt)
	}
	if got := st.bootGraceEffective(); got != want {
		t.Fatalf("server boot grace = %v, want the default %v", got, want)
	}
	// Hot reload: an edited value applies without rebuilding the store.
	s.deps.Config.Hub.ClankerLaneHolderBootGraceS = 7
	if got := st.bootGraceEffective(); got != 7*time.Second {
		t.Fatalf("boot grace after a config edit = %v, want 7s", got)
	}
	// A process that just started judges nobody, whatever presence says.
	if st.canJudgeHoldersLocked(s.startedAt.Add(6 * time.Second)) {
		t.Fatal("a process inside its boot grace would judge holders")
	}
}

// (c) Presence is process-local, the ledger is shared. A process that has
// not been up for a whole holder grace cannot have observed the holder and
// must not release; and a renewal another process served (the ledger's
// RenewedAt) keeps the claim alive here, where the holder was never seen.
func TestLaneClaimSiblingProcessCannotReleaseAClaimItNeverObserved(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	at := time.Now()

	// Process A serves the holder: it claims and renews there.
	procA := livenessTestStore(&at)
	procA.holderLive = func(string, string, string, int) bool { return true }
	procA.setLedgerPath(path)
	livenessTestClaim(t, procA, "alice#w1")

	// Process B starts later, shares the ledger, and never sees alice.
	at = at.Add(2 * livenessTestGrace)
	procB := livenessTestStore(&at)
	procB.holderGrace = livenessTestGrace
	procB.startedAt = at
	procB.setLedgerPath(path)

	// The claim's last renewal is older than the grace, but B has been up
	// for less than a grace: its empty presence proves nothing.
	at = at.Add(livenessTestGrace - time.Second)
	if got := procB.SweepStaleHolders(at); len(got) != 0 {
		t.Fatalf("a process up for less than the grace released a sibling's claim: %+v", got)
	}

	// A renews through its own process; B, now up for a whole grace, reads
	// that renewal from the ledger and keeps the claim.
	if _, status, _ := procA.Renew(livenessTestRole, livenessTestRepo, livenessTestNumber, "alice#w1"); status != "renewed" {
		t.Fatalf("renew through process A = %q", status)
	}
	at = at.Add(2 * time.Second)
	if got := procB.SweepStaleHolders(at); len(got) != 0 {
		t.Fatalf("process B released a claim its sibling just renewed: %+v", got)
	}
	if rec, ok := procA.claimRecord(livenessTestRole, livenessTestRepo, livenessTestNumber); !ok || rec.Holder != "alice#w1" {
		t.Fatalf("the shared ledger lost the live claim: %+v ok=%v", rec, ok)
	}

	// Only when the ledger's own renewal is older than the grace, in a
	// process up long enough to have seen the holder, is it released.
	at = at.Add(livenessTestGrace)
	got := procB.SweepStaleHolders(at)
	if len(got) != 1 || got[0].Reason != clankerLaneReleaseHolderAbsent {
		t.Fatalf("sweep with a stale ledger renewal = %+v, want the holder released", got)
	}
	if _, ok := procA.claimRecord(livenessTestRole, livenessTestRepo, livenessTestNumber); ok {
		t.Fatal("the release did not reach the shared ledger")
	}
}

// (d) A holder that names an instance is one worker. Its login's relay being
// online, or a sibling pod's heartbeat, is not that worker's presence; a
// holder with no instance is the login and keeps the login-level reading.
func TestLaneHolderLiveIsPerInstance(t *testing.T) {
	const repo, number = "hivecommons/quorum-companion", 281
	cases := []struct {
		name   string
		holder string
		relay  bool
		seed   func(st *externalWorkerPresenceStore)
		want   bool
	}{
		{name: "instance holder: the login's relay online is not this worker", holder: "kellyaa#w1", relay: true},
		{name: "login holder: the login's relay online is the holder", holder: "kellyaa", relay: true, want: true},
		{
			name: "instance holder: a sibling instance's heartbeat is not this worker", holder: "kellyaa#w1",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w2", nil, true, time.Minute)
			},
		},
		{
			name: "instance holder: a sibling working another item is not this worker", holder: "kellyaa#w1",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w2", []externalWorkerPresenceItem{{Repo: repo, Number: 999, State: "working"}}, true, time.Minute)
			},
		},
		{
			name: "instance holder: its own heartbeat is", holder: "kellyaa#w1", want: true,
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w1", nil, true, time.Minute)
			},
		},
		{
			name: "instance holder: a row naming the claimed item as worked is the holder", holder: "kellyaa#w1", want: true,
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "pod-a", []externalWorkerPresenceItem{{Repo: repo, Number: number, State: "working"}}, true, time.Minute)
			},
		},
		{
			name: "login holder: any row of the login for the role is", holder: "kellyaa", want: true,
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w2", nil, true, time.Minute)
			},
		},
		{
			name: "login holder: a row of the login working another item is still the login heartbeating", holder: "kellyaa", want: true,
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w2", []externalWorkerPresenceItem{{Repo: repo, Number: 999, State: "working"}}, true, time.Minute)
			},
		},
		{
			name: "login holder: another role's row is not", holder: "kellyaa",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "reviewer", "w2", nil, true, time.Minute)
			},
		},
		{
			name: "instance holder: its own row working another item is not this claim", holder: "kellyaa#w1",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w1", []externalWorkerPresenceItem{{Repo: repo, Number: 999, State: "working"}}, true, time.Minute)
			},
		},
		{name: "a holder with an empty login is nobody", holder: "#w1", relay: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := roleWorkTestServer(t)
			if tc.relay {
				if s.contributeHub == nil {
					t.Fatal("fixture: the test server has no contribute hub")
				}
				conn := &ContributorConnection{
					connID:   "relay-1",
					profile:  &ContributorProfile{GitHubUsername: "kellyaa", ContributorID: "c-kellyaa", TrustTier: "trusted"},
					lastPong: time.Now(), connectedAt: time.Now(),
				}
				s.contributeHub.mu.Lock()
				s.contributeHub.connections[conn.connID] = conn
				s.contributeHub.mu.Unlock()
			}
			if tc.seed != nil {
				tc.seed(s.workerPresence())
			}
			if got := s.laneHolderLive("scanner", tc.holder, repo, number); got != tc.want {
				t.Fatalf("laneHolderLive(%q) = %v, want %v", tc.holder, got, tc.want)
			}
		})
	}
}

// (e) An item that keeps losing its holder is not re-offered every claim
// lifetime forever. The first dead-holder release re-offers it at once; from
// the second, the claim is refused backing_off for a doubling, capped
// backoff. A holder's own release clears the count, and the count is in the
// ledger so a restart applies the same backoff.
func TestLaneClaimDeadHolderBackoffIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), clankerLaneClaimsFileName)
	at := time.Now()
	st := livenessTestStore(&at)
	st.setLedgerPath(path)
	key := clankerLaneClaimKey(livenessTestRole, livenessTestRepo, livenessTestNumber)
	die := func(holder string) {
		t.Helper()
		livenessTestClaim(t, st, holder)
		if got := st.SweepStaleHolders(at); len(got) != 1 || got[0].Reason != clankerLaneReleaseHolderAbsent {
			t.Fatalf("sweep = %+v, want %s's dead claim released", got, holder)
		}
	}
	claimStatus := func(holder string) string {
		_, status, _ := st.Claim(livenessTestRole, livenessTestRepo, livenessTestNumber, clankerLaneSourceFixCI, holder)
		return status
	}

	// First death: ordinary, the item is claimable on the same poll.
	die("alice#w1")
	if _, backingOff := st.deadHolderBackoff(livenessTestRole, livenessTestRepo, livenessTestNumber); backingOff {
		t.Fatal("the first dead-holder release booked a backoff")
	}
	// Second death: backed off for the base.
	die("bob#w2")
	rec, backingOff := st.deadHolderBackoff(livenessTestRole, livenessTestRepo, livenessTestNumber)
	if !backingOff || rec.Attempts != 2 || !rec.NotBefore.Equal(at.Add(clankerLaneDeadHolderBackoffBase)) {
		t.Fatalf("after the second death = %+v backingOff=%v, want attempts 2 and not_before base", rec, backingOff)
	}
	if status := claimStatus("carol#w3"); status != clankerLaneStatusBackingOff {
		t.Fatalf("claim inside the backoff = %q, want %s", status, clankerLaneStatusBackingOff)
	}
	if _, ok := st.claimRecord(livenessTestRole, livenessTestRepo, livenessTestNumber); ok {
		t.Fatal("a refused claim left a record")
	}

	// A restart applies the same backoff from the ledger.
	reloaded := livenessTestStore(&at)
	reloaded.setLedgerPath(path)
	if got, ok := reloaded.deadHolderBackoff(livenessTestRole, livenessTestRepo, livenessTestNumber); !ok || got.Attempts != 2 {
		t.Fatalf("backoff after a ledger reload = %+v ok=%v, want attempts 2", got, ok)
	}

	// When the backoff lapses the item is claimable; the next death doubles.
	at = at.Add(clankerLaneDeadHolderBackoffBase)
	die("carol#w3")
	rec, _ = st.deadHolderBackoff(livenessTestRole, livenessTestRepo, livenessTestNumber)
	if rec.Attempts != 3 || !rec.NotBefore.Equal(at.Add(2*clankerLaneDeadHolderBackoffBase)) {
		t.Fatalf("after the third death = %+v, want attempts 3 and a doubled backoff", rec)
	}

	// The doubling is capped.
	for attempts, want := range map[int]time.Duration{
		0: 0, 1: 0, 2: clankerLaneDeadHolderBackoffBase, 3: 2 * clankerLaneDeadHolderBackoffBase,
		4: 4 * clankerLaneDeadHolderBackoffBase, 6: clankerLaneDeadHolderBackoffMax, 60: clankerLaneDeadHolderBackoffMax,
	} {
		if got := clankerLaneDeadHolderBackoff(attempts); got != want {
			t.Errorf("backoff(%d) = %v, want %v", attempts, got, want)
		}
	}

	// A holder that survives the item and releases it clears the count.
	at = at.Add(2 * clankerLaneDeadHolderBackoffBase)
	livenessTestClaim(t, st, "dave#w4")
	if status, _ := st.Release(livenessTestRole, livenessTestRepo, livenessTestNumber, "dave#w4"); status != "released" {
		t.Fatalf("holder release = %q", status)
	}
	st.mu.Lock()
	_, counted := st.deadHolders[key]
	st.mu.Unlock()
	if counted {
		t.Fatal("a holder's own release left the dead-holder count")
	}

	// An old count is forgotten: a death long after the last one starts over.
	die("erin#w5")
	at = at.Add(clankerLaneDeadHolderForget)
	die("frank#w6")
	st.mu.Lock()
	rec = st.deadHolders[key]
	st.mu.Unlock()
	if rec.Attempts != 1 {
		t.Fatalf("attempts after the forget window = %d, want 1", rec.Attempts)
	}
	// And persisting drops a count nobody added to for the forget window.
	at = at.Add(clankerLaneDeadHolderForget)
	livenessTestClaim(t, st, "gina#w7")
	st.mu.Lock()
	_, counted = st.deadHolders[key]
	st.mu.Unlock()
	if counted {
		t.Fatal("a dead-holder count older than the forget window was kept in the ledger")
	}
}

// (e) The claim endpoint answers the backoff as a named 409 with the instant
// the item is claimable again, the shape a worker already reads as "pick
// another item".
func TestRoleWorkClaimAnswersDeadHolderBackoff(t *testing.T) {
	issue := map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
		"labels": []any{"stage/010-actionable"}}
	s := roleWorkTestServer(t, issue)
	claims := s.clankerLaneClaims()
	notBefore := time.Now().Add(time.Hour)
	claims.mu.Lock()
	claims.deadHolders[clankerLaneClaimKey("scanner", "myorg/repo1", 1)] = clankerLaneDeadHolder{Attempts: 2, NotBefore: notBefore, At: time.Now()}
	claims.mu.Unlock()

	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1})
	body := goneTestStatus(t, rec)
	if rec.Code != http.StatusConflict || body["status"] != clankerLaneStatusBackingOff || body["ok"] != false {
		t.Fatalf("claim of a backing-off item = %d %s, want 409 %s ok=false", rec.Code, rec.Body.String(), clankerLaneStatusBackingOff)
	}
	if body["not_before"] == nil || body["attempts"] != float64(2) || body["reason"] == "" {
		t.Fatalf("the backing_off answer lacks not_before, attempts or reason: %s", rec.Body.String())
	}
	if _, ok := claims.claimRecord("scanner", "myorg/repo1", 1); ok {
		t.Fatal("a refused claim left a record")
	}
	var nilStore *clankerLaneClaimStore
	if _, ok := nilStore.deadHolderBackoff("scanner", "myorg/repo1", 1); ok {
		t.Fatal("a nil store reported a backoff")
	}
}

// (e) The fix queue applies its own attempt cap to dead-holder releases: a PR
// whose worker took the lease and vanished fixTaskMaxAttempts times leaves
// the queue for the stage engine instead of being handed out again forever.
func TestFixDispatchDeadHolderAttemptsAreCapped(t *testing.T) {
	hub, _ := covK2Hub(t)
	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()
	sched.Enqueue("alice", fixqueue.Item{Repo: livenessTestRepo, Number: livenessTestNumber, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour)})

	for attempt := 1; attempt <= fixTaskMaxAttempts; attempt++ {
		d := sched.DispatchAtBoundary("alice", fixqueue.Capacity{Parallel: true, Max: 1, Holder: "alice"})
		if d == nil {
			t.Fatalf("attempt %d: the PR was not handed out", attempt)
		}
		if !sched.SetLease("", d.ID, "alice", "relay-gone", fixqueue.DefaultLeaseTTL) {
			t.Fatalf("attempt %d: SetLease failed", attempt)
		}
		// alice has no connection: the holder vanished with the lease open.
		hub.releaseOrphanedFixes(sched, at)
		if inFlight := sched.InFlight(""); len(inFlight) != 0 {
			t.Fatalf("attempt %d: the dead dispatch is still in flight: %+v", attempt, inFlight)
		}
		queued := sched.Queued("")
		if attempt < fixTaskMaxAttempts {
			if len(queued) != 1 || queued[0].Attempts != attempt {
				t.Fatalf("attempt %d: queued = %+v, want the PR back with %d attempt(s)", attempt, queued, attempt)
			}
			continue
		}
		if len(queued) != 0 {
			t.Fatalf("the PR is still queued after %d dead holders: %+v", attempt, queued)
		}
	}
}
