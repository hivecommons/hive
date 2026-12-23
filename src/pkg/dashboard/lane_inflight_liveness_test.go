package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25724: a fix dispatch is "in flight" only while a live
// holder is working it. The lane surfaces read the hub's liveFixDispatches,
// and the cleanup sweep releases a dispatch whose holder's presence lapsed so
// the item returns to offer instead of sitting withheld with nobody behind it.
func TestLaneInFlightRequiresLivePresenceAndSweeps(t *testing.T) {
	hub, _ := covK2Hub(t)
	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()

	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), at)
	sched.Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix thing", OpenedAt: at.Add(-time.Hour)})
	if msg := hub.selectFixTask(alice); msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("selectFixTask = %+v, want a fix-pr task", msg)
	}

	// A live holder: the item is genuinely held and every lane surface says so.
	if !hub.FixInFlight("org/r", 7) {
		t.Fatal("FixInFlight = false with a live holder; the item would be offered twice")
	}
	work, ok := hub.FixWorkFor("alice", "org/r", 7)
	if !ok || !work.InFlight || work.Holder != "alice" || !work.DispatchedAt.Equal(at) {
		t.Fatalf("FixWorkFor = %+v ok=%v, want in flight held by alice since %s", work, ok, at)
	}

	// The holder's presence expires mid-item while its lease is still open.
	alice.mu.Lock()
	alice.lastPong = at.Add(-time.Hour)
	alice.mu.Unlock()
	if hub.FixInFlight("org/r", 7) {
		t.Fatal("FixInFlight = true with no live holder; a dead record is not work in progress")
	}
	if work, _ := hub.FixWorkFor("alice", "org/r", 7); work.InFlight {
		t.Fatalf("FixWorkFor = %+v, want not in flight with no live holder", work)
	}

	// The cleanup sweep is the durable release: the authoritative scheduler
	// record goes and the item is offerable.
	hub.tickLeaseLifecycle(at)
	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("stale dispatch still in the authoritative store: %+v", inFlight)
	}
	work, ok = hub.FixWorkFor("alice", "org/r", 7)
	if !ok || work.InFlight || !work.Queued {
		t.Fatalf("FixWorkFor after sweep = %+v ok=%v, want queued (offerable), not in flight", work, ok)
	}

	// The holder's heartbeat returns, but no new claim is made: the released
	// item must not slip back into in_flight on presence alone.
	alice.mu.Lock()
	alice.lastPong = at
	alice.mu.Unlock()
	hub.tickLeaseLifecycle(at)
	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("released item re-entered in flight without a new claim: %+v", inFlight)
	}
	if hub.FixInFlight("org/r", 7) {
		t.Fatal("a released item reads in flight again with no new dispatch")
	}
}

// Release to the fix queue must not refresh a dead dispatch in place: it
// recalls the stale record first, so the item is queued (offerable) right
// away rather than sitting in a dispatch no surface will offer.
func TestReleaseToQueueRecallsStaleDispatch(t *testing.T) {
	hub, _ := covK2Hub(t)
	at := time.Now()
	sched := fixqueue.New(fixqueue.Options{Now: func() time.Time { return at }})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), at)
	sched.Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix", OpenedAt: at.Add(-time.Hour)})
	if msg := hub.selectFixTask(alice); msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("selectFixTask = %+v", msg)
	}
	alice.mu.Lock()
	alice.lastPong = at.Add(-time.Hour) // presence expired mid-item
	alice.mu.Unlock()

	hub.ReleaseToQueue(RerouteRequest{Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix", Author: "someone", By: "operator"})
	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("release refreshed the stale dispatch instead of recalling it: %+v", inFlight)
	}
	q := sched.Queued("")
	if len(q) != 1 || q[0].Number != 7 {
		t.Fatalf("queued = %+v, want the released item offerable", q)
	}
}

// The #25841 shape (2026-12-21): a started PR was withheld as in_flight with
// claimed_by nobody and presence nobody, because a dispatch to a sleeper
// identity (kellyaa, a legitimate agent identity with zero presence rows) sat
// in the scheduler. The lane listing must release it in the same sweep and
// offer it, alongside a #25862-shaped item that was already free.
func TestLaneListingReOffersSleeperIdentityDispatch(t *testing.T) {
	s := roleWorkTestServer(t)
	hub := s.contributeHub
	sched := fixqueue.New(fixqueue.Options{Now: time.Now})
	hub.fixQueueMu.Lock()
	hub.fixSched = sched
	hub.fixQueueMu.Unlock()

	// #25841: started, routed to kellyaa, who has no connection and no
	// presence row anywhere. Its lease names a relay that is not connected.
	orphan := fixqueue.Item{Repo: "hivecommons/quorum-companion", Number: 281, HeadSHA: "abc", Title: "started PR", URL: "https://x/281", OpenedAt: time.Now().Add(-time.Hour)}
	sched.Enqueue("kellyaa", orphan)
	d := sched.DispatchAtBoundary("kellyaa", fixqueue.Capacity{Parallel: true, Max: 1, Holder: "kellyaa"})
	if d == nil {
		t.Fatal("dispatch = nil")
	}
	if !sched.SetLease("", d.ID, "kellyaa", "sleeper-relay", fixqueue.DefaultLeaseTTL) {
		t.Fatal("SetLease failed")
	}

	// #25862: never claimed by anyone, already free.
	free := fixqueue.Item{Repo: "hivecommons/quorum-companion", Number: 282, HeadSHA: "def", Title: "free PR", URL: "https://x/282", OpenedAt: time.Now().Add(-2 * time.Hour)}
	sched.Enqueue("", free)

	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	offered := map[int]bool{}
	for _, it := range resp.Items {
		offered[it.Number] = true
	}
	if !offered[281] {
		t.Fatalf("sleeper identity's started PR #281 is not re-offered: items=%+v withheld=%+v", resp.Items, resp.Withheld)
	}
	if !offered[282] {
		t.Fatalf("free PR #282 is not offered: items=%+v", resp.Items)
	}
	for _, w := range resp.Withheld {
		if w.Number == 281 && w.Reason == withheldReasonInFlight {
			t.Fatalf("#281 still withheld in_flight after the lane sweep: %+v", w)
		}
	}
	if inFlight := sched.InFlight(""); len(inFlight) != 0 {
		t.Fatalf("the sleeper's dispatch is still in the authoritative store: %+v", inFlight)
	}
	if q := sched.Queued(""); len(q) != 2 {
		t.Fatalf("queued = %+v, want both PRs offerable", q)
	}
}

// The REST lane's claim registry applies the same predicate: a live holder
// keeps its claim, an absent one is released on the sweep with the reason
// recorded, so the row stops claiming coverage and the item is offerable.
func TestLaneClaimSweepReleasesAbsentHolder(t *testing.T) {
	cases := []struct {
		name       string
		holderLive func(role, holder, repo string, number int) bool
		wantHeld   bool
		wantSwept  bool
	}{
		{
			name:       "live holder keeps the claim",
			holderLive: func(string, string, string, int) bool { return true },
			wantHeld:   true,
		},
		{
			name:       "absent holder is released",
			holderLive: func(string, string, string, int) bool { return false },
			wantSwept:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Now()
			st := newClankerLaneClaimStoreWithTTL(time.Hour)
			st.now = func() time.Time { return at }
			st.holderLive = tc.holderLive
			if _, status, _ := st.Claim("scanner", "org/r", 7, clankerLaneSourceFixCI, "alice#w1"); status != "claimed" {
				t.Fatalf("Claim status = %q", status)
			}
			released := st.SweepStaleHolders(at)
			if got := len(released) > 0; got != tc.wantSwept {
				t.Fatalf("swept = %v, want %v (%+v)", got, tc.wantSwept, released)
			}
			claim, held := st.liveClaim("scanner", "org/r", 7)
			if held != tc.wantHeld {
				t.Fatalf("liveClaim held = %v, want %v (%+v)", held, tc.wantHeld, claim)
			}
			if tc.wantSwept {
				recs := st.Releases()
				if len(recs) != 1 || recs[0].Reason != clankerLaneReleaseHolderAbsent || recs[0].Holder != "alice#w1" {
					t.Fatalf("releases = %+v, want one holder-not-live release naming alice#w1", recs)
				}
				// The item is offerable again: a new holder claims it cleanly.
				if _, status, _ := st.Claim("scanner", "org/r", 7, clankerLaneSourceFixCI, "bob#w2"); status != "claimed" {
					t.Fatalf("re-claim after sweep status = %q", status)
				}
			}
		})
	}
}

// A lane claim's holder is live through EITHER a relay heartbeat OR a
// worker-presence row for this item (2026-12-21 golden rule). A named identity
// with zero rows is not a holder, and a row for a different item, role or a
// terminal state does not cover this one.
func TestLaneHolderLiveReadsWorkerPresenceForItem(t *testing.T) {
	repo, number := "hivecommons/quorum-companion", 281
	cases := []struct {
		name string
		seed func(st *externalWorkerPresenceStore)
		want bool
	}{
		{
			name: "named identity with no presence row is not live",
			seed: func(*externalWorkerPresenceStore) {},
		},
		{
			name: "a row for this item is live",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w1", []externalWorkerPresenceItem{{Repo: repo, Number: number, State: "working"}}, true, time.Minute)
			},
			want: true,
		},
		{
			name: "a row for another item is not this claim",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w1", []externalWorkerPresenceItem{{Repo: repo, Number: 999, State: "working"}}, true, time.Minute)
			},
		},
		{
			name: "a terminal state is not working",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w1", []externalWorkerPresenceItem{{Repo: repo, Number: number, State: "done"}}, true, time.Minute)
			},
		},
		{
			name: "another role's row does not cover the claim",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "reviewer", "w1", []externalWorkerPresenceItem{{Repo: repo, Number: number, Kind: "review", State: "working"}}, true, time.Minute)
			},
		},
		{
			name: "an empty heartbeat row still proves the holder is present",
			seed: func(st *externalWorkerPresenceStore) {
				st.Announce("kellyaa", "scanner", "w1", nil, true, time.Minute)
			},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := roleWorkTestServer(t)
			tc.seed(s.workerPresence())
			if got := s.laneHolderLive("scanner", "kellyaa#w1", repo, number); got != tc.want {
				t.Fatalf("laneHolderLive = %v, want %v", got, tc.want)
			}
		})
	}
}

// A rework row reported in flight names the dispatch HOLDER (not just the
// login the tracker asked about) and the moment it was handed out, so the
// withheld row can say who has it and since when.
func TestReworkInFlightNamesHolderAndSince(t *testing.T) {
	at := time.Now().Add(-30 * time.Minute)
	it := StageTrackerItem{Kind: "pr", Repo: "org/r", Number: 7, Head: "new"}
	rec := stagelabels.Record{EnteredAt: at.Add(-time.Hour)}
	fixWork := func(login, repo string, number int) (StageTrackerFixWork, bool) {
		// The tracker asks about the author's login; the dispatch is held by
		// one of that login's worker instances.
		return StageTrackerFixWork{InFlight: true, Holder: login + "#w3", DispatchedAt: at, Mode: "spawn"}, true
	}
	out := stageTrackerReworkFor(it, "alice", stagelabels.ReturnedToContributor, rec, true, fixWork, time.Now())
	if out == nil || out.State != reworkStateInProgress || out.Evidence != reworkEvidenceClaim {
		t.Fatalf("rework = %+v, want in_progress/claim", out)
	}
	if out.Actor != "alice#w3" {
		t.Fatalf("rework actor = %q, want the dispatch holder alice#w3", out.Actor)
	}
	if out.Since == nil || !out.Since.Equal(at) {
		t.Fatalf("rework since = %v, want %s", out.Since, at)
	}
	// The verdict's detail is built from it.Rework, which the tracker fills
	// from the same reading.
	it.Rework = out
	detail := stageTrackerReworkHoldDetail(it, "the rework lane holds this head")
	if want := "held by @alice#w3"; !strings.Contains(detail, want) || !strings.Contains(detail, at.UTC().Format(time.RFC3339)) {
		t.Fatalf("detail = %q, want it to name %q and the since time", detail, want)
	}
}
