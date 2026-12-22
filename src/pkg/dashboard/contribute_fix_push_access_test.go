package dashboard

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25016: rework goes to contributors who can't push to the
// PR's branch, the run is wasted, and it still uses up one of the PR's few
// hand-outs. These tests pin the access check, the queue filter built on it,
// and the budget rules that keep a PR strandable.

// fixAccessByLogin is a fixPushAccessHook answering from a map (logins are
// matched case-insensitively); logins absent from the map get def.
func fixAccessByLogin(answers map[string]fixAccess, def fixAccess) func(string, string, int) fixAccess {
	return func(login, _ string, _ int) fixAccess {
		if a, ok := answers[strings.ToLower(login)]; ok {
			return a
		}
		return def
	}
}

// The access rules, as a table against a fake GitHub: who can push to a PR's
// head branch, per where that branch lives.
func TestFixPushAccessFor(t *testing.T) {
	// prBody renders one PR read. headRepo "" is a deleted fork.
	prBody := func(number int, state string, merged bool, user, headRepo, headOwner string, mcm bool) string {
		head := `"sha":"abc123"`
		if headRepo != "" {
			head += fmt.Sprintf(`,"repo":{"full_name":%q,"owner":{"login":%q}}`, headRepo, headOwner)
		}
		return fmt.Sprintf(`{"number":%d,"state":%q,"merged":%v,"user":{"login":%q},"maintainer_can_modify":%v,"head":{%s},"base":{"repo":{"full_name":"acme/widgets"}}}`,
			number, state, merged, user, mcm, head)
	}
	for _, tc := range []struct {
		name          string
		pr            string
		login         string
		permission    string
		permStatus    int
		want          fixAccess
		wantPermCalls int
	}{
		{
			name:          "same-repo head with write is allowed",
			pr:            prBody(1, "open", false, "alice", "acme/widgets", "acme", false),
			login:         "alice",
			permission:    "write",
			permStatus:    http.StatusOK,
			want:          fixAccessAllowed,
			wantPermCalls: 1,
		},
		{
			name:          "same-repo head with read is denied, the author included",
			pr:            prBody(2, "open", false, "alice", "acme/widgets", "acme", false),
			login:         "alice",
			permission:    "read",
			permStatus:    http.StatusOK,
			want:          fixAccessDenied,
			wantPermCalls: 1,
		},
		{
			name:          "fork head, the author is allowed with no permission call",
			pr:            prBody(3, "open", false, "bob", "bob/widgets", "bob", false),
			login:         "bob",
			want:          fixAccessAllowed,
			wantPermCalls: 0,
		},
		{
			name:          "fork head, the fork's owner is allowed",
			pr:            prBody(4, "open", false, "bob", "alice/widgets", "alice", false),
			login:         "alice",
			want:          fixAccessAllowed,
			wantPermCalls: 0,
		},
		{
			name:          "fork with maintainer edits, write is allowed",
			pr:            prBody(5, "open", false, "bob", "bob/widgets", "bob", true),
			login:         "carol",
			permission:    "write",
			permStatus:    http.StatusOK,
			want:          fixAccessAllowed,
			wantPermCalls: 1,
		},
		{
			name:          "fork without maintainer edits is denied",
			pr:            prBody(6, "open", false, "bob", "bob/widgets", "bob", false),
			login:         "carol",
			want:          fixAccessDenied,
			wantPermCalls: 0,
		},
		{
			name:          "fork with maintainer edits, read is denied",
			pr:            prBody(7, "open", false, "bob", "bob/widgets", "bob", true),
			login:         "carol",
			permission:    "read",
			permStatus:    http.StatusOK,
			want:          fixAccessDenied,
			wantPermCalls: 1,
		},
		{
			name:          "deleted fork is denied for everyone",
			pr:            prBody(8, "open", false, "bob", "", "", false),
			login:         "bob",
			want:          fixAccessDenied,
			wantPermCalls: 0,
		},
		{
			name:          "merged PR is allowed so the queue can drop it",
			pr:            prBody(9, "closed", true, "bob", "bob/widgets", "bob", false),
			login:         "carol",
			want:          fixAccessAllowed,
			wantPermCalls: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			permCalls := 0
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"):
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.pr))
				case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/collaborators/"):
					permCalls++
					if tc.permStatus != http.StatusOK {
						w.WriteHeader(tc.permStatus)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"permission":"` + tc.permission + `"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer api.Close()
			client := ghpkg.NewClientForTest(api.URL, "acme", []string{"widgets"}, slog.Default())
			hub := &ContributeWSHub{server: &Server{deps: &Dependencies{Ctx: context.Background(), GHClient: client}}, logger: slog.Default()}
			if got := hub.fixPushAccessFor(context.Background(), tc.login, "acme/widgets", 1); got != tc.want {
				t.Fatalf("fixPushAccessFor() = %v, want %v", got, tc.want)
			}
			if permCalls != tc.wantPermCalls {
				t.Fatalf("permission reads = %d, want %d", permCalls, tc.wantPermCalls)
			}
		})
	}

	// A failed permission read is unknown and is not cached: the next read
	// answers from GitHub again.
	permFail := true
	permCalls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(prBody(11, "open", false, "alice", "acme/widgets", "acme", false)))
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/collaborators/"):
			permCalls++
			if permFail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"permission":"write"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := ghpkg.NewClientForTest(api.URL, "acme", []string{"widgets"}, slog.Default())
	hub := &ContributeWSHub{server: &Server{deps: &Dependencies{Ctx: context.Background(), GHClient: client}}, logger: slog.Default()}
	if got := hub.fixPushAccessFor(context.Background(), "alice", "acme/widgets", 11); got != fixAccessUnknown {
		t.Fatalf("failed permission read = %v, want unknown", got)
	}
	permFail = false
	if got := hub.fixPushAccessFor(context.Background(), "alice", "acme/widgets", 11); got != fixAccessAllowed {
		t.Fatalf("after the read recovers = %v, want allowed (the failure was cached)", got)
	}

	// No GitHub client (a hub built without one, as in unit tests): hand out
	// as today.
	bare := &ContributeWSHub{}
	if got := bare.fixPushAccessFor(context.Background(), "alice", "acme/widgets", 1); got != fixAccessUnchecked {
		t.Fatalf("no client = %v, want unchecked", got)
	}
}

// A relay whose contributor cannot push is never offered the fix-pr: its
// ready answers nil (ordinary work), the PR stays queued, and a relay that
// can push gets it.
func TestFixPushAccessReaderSkippedWriterServed(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"reader": fixAccessDenied}, fixAccessAllowed)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)})

	reader := fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(reader); msg != nil {
		t.Fatalf("a relay that cannot push must be free for ordinary work, got %+v", msg)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Number != 5 {
		t.Fatalf("queued = %+v, want the PR still queued", queued)
	}

	writer := fixConn(hub, "writer", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	msg := hub.selectFixTask(writer)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 5 {
		t.Fatalf("writer's ready = %+v, want the queued fix", msg)
	}
}

// The relay looks past a PR it cannot take: the first PR it can push is
// offered, and the PR it cannot stays queued for someone who can.
func TestFixPushAccessLooksPastUntakeableHead(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixPushAccessHook = func(_ string, _ string, number int) fixAccess {
		if number == 1 {
			return fixAccessDenied
		}
		return fixAccessAllowed
	}
	for _, n := range []int{1, 2} {
		hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: n, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Duration(3-n) * time.Hour)})
	}
	reader := fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixTask(reader)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 2 {
		t.Fatalf("ready = %+v, want the second PR the relay can push", msg)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Number != 1 {
		t.Fatalf("queued = %+v, want the untakeable PR still queued", queued)
	}
}

// Coalesced partners: two PRs share a cause, the relay can push to one. The
// task carries that one, the other stays queued, and the dispatch returns
// instead of retrying the preview without end.
func TestFixPushAccessCoalescedPartnersFiltered(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixPushAccessHook = func(_ string, _ string, number int) fixAccess {
		if number == 1 {
			return fixAccessDenied
		}
		return fixAccessAllowed
	}
	cause := fixqueue.Cause{Check: "build", Signature: "sig"}
	for _, n := range []int{1, 2} {
		hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: n, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Duration(3-n) * time.Hour), Cause: cause})
	}
	reader := fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixTask(reader)
	if msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("ready = %+v, want a fix task", msg)
	}
	if len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 2 {
		t.Fatalf("task carries %+v, want only the PR the relay can push", msg.FixPRs)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Number != 1 {
		t.Fatalf("queued = %+v, want the partner still queued", queued)
	}
}

// Someone else's backoff: the front PR is backing off and is not takeable by
// this relay; the relay's own PR further back is still pushed to it.
func TestFixPushAccessOtherRelaysBackoffDoesNotHold(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixPushAccessHook = func(_ string, _ string, number int) fixAccess {
		if number == 1 {
			return fixAccessDenied
		}
		return fixAccessAllowed
	}
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 1, HeadSHA: "abc", OpenedAt: time.Now().Add(-2 * time.Hour), NotBefore: time.Now().Add(5 * time.Minute)})
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 2, HeadSHA: "abc", OpenedAt: time.Now().Add(-1 * time.Hour)})
	reader := fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.dispatchFixes([]*ContributorConnection{reader}, false)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 2 {
		t.Fatalf("dispatch = %+v, want the takeable PR past the backing-off head", msg)
	}
}

// Unknown access: with the hook answering unknown, the author's relay gets
// the PR and another relay does not.
func TestFixPushAccessUnknownOffersAuthorOnly(t *testing.T) {
	hub, _, store := reworkHub(t)
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessUnknown)
	noteRework(store, "org/r", 9, stagelabels.ReturnedToContributor, "alice")
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 9, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)})

	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(bob); msg != nil {
		t.Fatalf("a non-author relay must not be offered the PR on unknown access, got %+v", msg)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Number != 9 {
		t.Fatalf("queued = %+v, want the PR still queued", queued)
	}
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	msg := hub.selectFixTask(alice)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 9 {
		t.Fatalf("author's ready = %+v, want the PR offered to its author", msg)
	}
}

// A PR nobody connected can push to costs nothing: a relay that cannot push
// asks ten times and the requeue budget stays at zero; a relay that can push
// requeues it and the count is one.
func TestFixPushAccessNoCountForRelayThatCannotPush(t *testing.T) {
	hub, srv, store := reworkHub(t)
	// The author's first-refusal window (hivecommons/hive#26249) is off
	// here: this test pins the budget rules for a push-capable NON-author
	// relay (writer takes alice's PR), a takeover the window paces in
	// production.
	off := 0
	srv.deps.Config.Hub.ReworkAuthorFirstRefusalS = &off
	key := stagelabels.Key("org/r", 1)
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	store.MarkNudged(key, "abc123", 1, true, time.Now().Add(-time.Hour))
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"reader": fixAccessDenied}, fixAccessAllowed)

	reader := fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	for range 10 {
		if msg := hub.selectFixTask(reader); msg != nil {
			t.Fatalf("a relay that cannot push must get no fix-pr, got %+v", msg)
		}
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 0 {
		t.Fatalf("queued = %+v, want nothing booked by the reader", queued)
	}
	if rec, ok := store.Get(key); !ok || rec.ReworkRequeue.Count != 0 {
		t.Fatalf("requeue count = %+v, want zero after ten reader asks", rec.ReworkRequeue)
	}

	writer := fixConn(hub, "writer", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	msg := hub.selectFixTask(writer)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 1 {
		t.Fatalf("writer's ready = %+v, want the requeued fix", msg)
	}
	rec, _ := store.Get(key)
	if rec.ReworkRequeue.Count != 1 || !rec.ReworkRequeue.PushChecked {
		t.Fatalf("requeue count = %+v, want one push-checked requeue", rec.ReworkRequeue)
	}
}

// Counts booked before the push-access check are forgiven once: they were
// spent on relays that could not push. A push-checked count is not.
func TestFixPushAccessOldCountsForgivenOnce(t *testing.T) {
	hub, _, store := reworkHub(t)
	key := stagelabels.Key("org/r", 1)
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	at := time.Now().Add(-time.Hour)

	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "h1", Count: fixRecoverMaxRequeues, At: at})
	if !hub.takeFixRecovery(key, "h1", time.Now()) {
		t.Fatal("an old count without the push-checked flag must be forgiven once")
	}
	rec, _ := store.Get(key)
	if rec.ReworkRequeue.Count != 1 || !rec.ReworkRequeue.PushChecked {
		t.Fatalf("requeue count = %+v, want one push-checked requeue", rec.ReworkRequeue)
	}

	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "h1", Count: fixRecoverMaxRequeues, At: at, PushChecked: true})
	if hub.takeFixRecovery(key, "h1", time.Now()) {
		t.Fatal("a push-checked count must not be forgiven")
	}
	if hub.fixRecoveryExhausted(stagelabels.ReworkRequeue{Head: "h1", Count: fixRecoverMaxRequeues}, "h1") {
		t.Fatal("an old count must not report the budget exhausted")
	}
	if !hub.fixRecoveryExhausted(stagelabels.ReworkRequeue{Head: "h1", Count: fixRecoverMaxRequeues, PushChecked: true}, "h1") {
		t.Fatal("a push-checked count must report the budget exhausted")
	}
}

// A refused push is not a failed attempt on the PR: the returned item's
// Attempts and the stage record's requeue count are unchanged.
func TestFixPushAccessRefusalSpendsNoRequeueBudget(t *testing.T) {
	hub, _, store := reworkHub(t)
	key := stagelabels.Key("org/r", 1)
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	store.MarkNudged(key, "abc123", 1, true, time.Now().Add(-time.Hour))
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())

	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("ready = %+v, want the requeued fix", msg)
	}
	hub.failFixTask(c, WSMessage{Type: "task_failed", TaskID: msg.TaskID, Reason: fixPushRefusal})

	queued := hub.fixQueue().Queued("")
	if len(queued) != 1 || queued[0].Number != 1 || queued[0].Attempts != 0 {
		t.Fatalf("queued = %+v, want the PR back with no attempt counted", queued)
	}
	rec, _ := store.Get(key)
	if rec.ReworkRequeue.Count != 1 {
		t.Fatalf("requeue count = %+v, want the booked requeue unchanged by the refusal", rec.ReworkRequeue)
	}
}

// Reroute is unchanged: a rerouted item goes to a relay the hook denies,
// because a person chose that relay.
func TestFixPushAccessRerouteIgnoresAccess(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessDenied)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour),
		RerouteFrom: "carol", RerouteBy: "op", RerouteReason: "please take this"})
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 7 {
		t.Fatalf("ready = %+v, want the rerouted fix despite the denial", msg)
	}
}

// denyAllForRepo seeds the access caches so every listed login is known
// denied on repo, without touching GitHub.
func denyAllForRepo(hub *ContributeWSHub, repo string, number int, logins ...string) {
	hub.rememberFixPushFacts(fixqueue.Key(repo, number), fixPushFactsEntry{author: "someone-else", headRepo: repo, headOwner: "org", at: time.Now()})
	hub.fixPushLevelsMu.Lock()
	defer hub.fixPushLevelsMu.Unlock()
	if hub.fixPushLevels == nil {
		hub.fixPushLevels = map[string]fixPushLevelEntry{}
	}
	for _, login := range logins {
		hub.fixPushLevels[strings.ToLower(repo)+"\x00"+strings.ToLower(login)] = fixPushLevelEntry{canPush: false, at: time.Now()}
	}
}

// fixNoPusher: every connected fix-pr relay is known denied, and at least
// one is connected; a relay that can push clears it.
func TestFixNoPusher(t *testing.T) {
	hub, _, _ := reworkHub(t)
	fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	fixConn(hub, "writer", fixCaps(capFixPRInterrupt), time.Now())
	fixConn(hub, "nocaps", nil, time.Now())

	if hub.fixNoPusher("org/r", 9) {
		t.Fatal("nothing cached must not report no pusher")
	}
	denyAllForRepo(hub, "org/r", 9, "reader", "writer")
	if !hub.fixNoPusher("org/r", 9) {
		t.Fatal("every connected fix-pr relay denied must report no pusher")
	}
	// A relay that can push clears it.
	hub.fixPushLevelsMu.Lock()
	hub.fixPushLevels["org/r\x00writer"] = fixPushLevelEntry{canPush: true, at: time.Now()}
	hub.fixPushLevelsMu.Unlock()
	if hub.fixNoPusher("org/r", 9) {
		t.Fatal("a connected relay that can push must clear no pusher")
	}
	// So does an unread (cache-miss) relay: unknown is not denied.
	hub.fixPushLevelsMu.Lock()
	delete(hub.fixPushLevels, "org/r\x00writer")
	hub.fixPushLevelsMu.Unlock()
	if hub.fixNoPusher("org/r", 9) {
		t.Fatal("a connected relay whose access is unread must clear no pusher")
	}
}

// The relay card says so: a contributor whose every queued fix is known
// denied reads the no-access passive reason instead of "waiting for the
// relay's next ready".
func TestFleetReworkNoAccessBlockReason(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.stageStore = store
	fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	noteRework(store, "org/r", 9, stagelabels.ReturnedToContributor, "reader")
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 9, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)})
	denyAllForRepo(hub, "org/r", 9, "reader")

	fc := snapshotFor(t, hub, "reader")
	if fc.PendingRework != 1 {
		t.Fatalf("pending = %+v, want the rework listed", fc.FleetRework)
	}
	if fc.PendingReworkBlocked != FleetReworkBlockedNoAccess {
		t.Fatalf("block reason = %q, want %q", fc.PendingReworkBlocked, FleetReworkBlockedNoAccess)
	}
	if fc.PendingReworkBlockedActionable {
		t.Fatal("waiting for someone who can push is not actionable by this contributor")
	}
}

// FixWorkFor answers NoPusher for a 072 PR that is in no queue, and the
// tracker turns it into the no_pusher evidence.
func TestFixWorkForNoPusherOnUnqueuedRework(t *testing.T) {
	hub, _, store := reworkHub(t)
	noteRework(store, "org/r", 9, stagelabels.ReturnedToContributor, "alice")
	fixConn(hub, "reader", fixCaps(capFixPRInterrupt), time.Now())
	denyAllForRepo(hub, "org/r", 9, "reader")

	w, ok := hub.FixWorkFor("alice", "org/r", 9)
	if !ok || !w.NoPusher || w.Queued || w.InFlight {
		t.Fatalf("FixWorkFor = %+v ok=%v, want NoPusher on the unqueued 072 PR", w, ok)
	}

	now := time.Now()
	it := StageTrackerItem{Kind: "pr", Repo: "org/r", Number: 9, Head: "aaa"}
	rec := stagelabels.Record{Stage: stagelabels.ReturnedToContributor, EnteredAt: now.Add(-time.Hour), NudgeHead: "aaa", FirstNudgeAt: now.Add(-time.Hour), LastNudgeAt: now.Add(-time.Hour), NudgeCount: 1}
	r := stageTrackerReworkFor(it, "alice", stagelabels.ReturnedToContributor, rec, true, hub.FixWorkFor, now)
	if r == nil || r.State != reworkStateRequested || r.Evidence != reworkEvidenceNoPusher {
		t.Fatalf("rework = %+v, want requested/no_pusher", r)
	}

	// A relay that can push connected: the PR is not waiting on nobody.
	hub.fixPushLevelsMu.Lock()
	hub.fixPushLevels["org/r\x00reader"] = fixPushLevelEntry{canPush: true, at: time.Now()}
	hub.fixPushLevelsMu.Unlock()
	if _, ok := hub.FixWorkFor("alice", "org/r", 9); ok {
		t.Fatal("FixWorkFor must not answer for an unqueued PR someone can push")
	}
}

// The prompt says whose PR it is: a fix-pr for a PR another contributor
// opened names the author, says the relay can push, and tells it to sign off
// only its own commits. The relay's own PR, an unknown author and a reroute
// keep today's text.
func TestFixPRInstructionForNamesAuthor(t *testing.T) {
	mode := fixqueue.ModeBoundary
	byAlice := WSFixPR{Repo: "org/r", Number: 5, HeadSHA: "abc123def456", Author: "alice", FailingChecks: []string{"build"}}
	prompt := fixPRInstructionFor("bob", []WSFixPR{byAlice}, mode)
	for _, want := range []string{
		"PR org/r#5 is off the happy path and the hive has given it to you. @alice opened it, not you. You can push to its branch.",
		"- org/r#5 (opened by @alice)",
		`run "gh pr checkout 5 --repo org/r"`,
		"Sign off only the commits you add. Do not squash the author's commits or change their author or Signed-off-by lines.",
		"Do not open a new PR.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt is missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Your PR") {
		t.Errorf("someone else's PR must not be called \"Your PR\":\n%s", prompt)
	}

	// Several PRs, one of them the relay's own: the list marks whose each
	// PR is.
	byBob := WSFixPR{Repo: "org/r", Number: 6, HeadSHA: "abc123def457", Author: "bob"}
	prompt = fixPRInstructionFor("bob", []WSFixPR{byAlice, byBob}, mode)
	for _, want := range []string{
		"2 PRs are off the happy path for the same cause and the hive has given them to you.",
		"- org/r#5 (opened by @alice)",
		"- org/r#6",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("multi-PR prompt is missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "- org/r#6 (opened by") {
		t.Errorf("the relay's own PR must not carry an author note:\n%s", prompt)
	}

	// The relay's own PR, an unknown author and an empty login keep today's
	// text; so does a reroute.
	own := WSFixPR{Repo: "org/r", Number: 5, HeadSHA: "abc123def456", Author: "bob"}
	if got, want := fixPRInstructionFor("bob", []WSFixPR{own}, mode), fixPRInstruction([]WSFixPR{own}, mode); got != want {
		t.Errorf("own PR prompt changed:\n%s", got)
	}
	unknown := WSFixPR{Repo: "org/r", Number: 5, HeadSHA: "abc123def456"}
	if got, want := fixPRInstructionFor("bob", []WSFixPR{unknown}, mode), fixPRInstruction([]WSFixPR{unknown}, mode); got != want {
		t.Errorf("unknown-author prompt changed:\n%s", got)
	}
	rerouted := WSFixPR{Repo: "org/r", Number: 5, Author: "alice", RerouteFrom: "alice", RerouteBy: "op"}
	if got, want := fixPRInstructionFor("bob", []WSFixPR{rerouted}, mode), fixPRInstruction([]WSFixPR{rerouted}, mode); got != want {
		t.Errorf("reroute prompt changed:\n%s", got)
	}
}
