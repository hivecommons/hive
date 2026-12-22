package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The relay hand-off of the role-work lane's PR rework
// (hivecommons/hive#26249): an idle relay scanner that asks for work is
// handed the rework the lane offers and it is allowed to do, before it is
// told there is no work — and the idle answer names the rework it was
// refused, by reason.

// laneReworkHub builds the measured shape of the incident: one
// owner-authored 072 PR whose recovery budget is spent — exactly the row the
// fix queue no longer carries while the lane keeps offering it — on a hub
// whose asking relay holds the scanner role. enteredAt is the store clock,
// so it is also the row's stage-entry time the first-refusal window reads.
func laneReworkHub(t *testing.T, enteredAt time.Time) (*ContributeWSHub, *Server, *stagelabels.Store) {
	t.Helper()
	hub, srv := covK2Hub(t)
	srv.contributeHub = hub
	store := stagelabels.NewStore("", func() time.Time { return enteredAt })
	hub.stageStore = store
	srv.stageStore = store
	srv.deps.OwnerLogin = func(login string) bool { return login == "clubanderson" }
	srv.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
		// A known absence for the author: the row is offerable to the pool.
		return automerge.ContributorPresence{}, false
	}
	status := minimalPayload()
	status.HiveID = "hive"
	status.Repos = []FrontendRepo{{
		Name: "hive", Full: "hivecommons/hive",
		OpenPrs: []any{
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 26249, Title: "CI failed", Author: "clubanderson", HeadSHA: "aaa", Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}},
		},
	}}
	srv.UpdateStatus(status)
	key := stagelabels.Key("hivecommons/hive", 26249)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:build")
	store.NoteAuthor(key, "clubanderson")
	// The recovery budget is spent on this head, so requeueLostReworkFor
	// refuses it: only the lane hand-off can reach a relay. The interval
	// timestamp is old, so the lane pass is not paced.
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "aaa", Count: fixRecoverMaxRequeues, At: time.Now().Add(-2 * time.Hour), PushChecked: true})
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	return hub, srv, store
}

// laneScanner connects a relay that holds the scanner role.
func laneScanner(hub *ContributeWSHub, login string) *ContributorConnection {
	c := fixConn(hub, login, fixCaps(capFixPRInterrupt), time.Now())
	c.role = "scanner"
	return c
}

// The fix itself: a scanner relay whose contributor can push is handed the
// lane's unclaimed rework even though the requeue budget is spent, and a
// relay that holds no agent role is not (the role-work lane is not its
// lane).
func TestLaneReworkHandedToIdleScanner(t *testing.T) {
	hub, _, _ := laneReworkHub(t, time.Now().Add(-2*time.Hour))

	scanner := laneScanner(hub, "bob")
	msg := hub.selectFixTask(scanner)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 26249 {
		t.Fatalf("scanner's ready = %+v, want the lane's rework for hivecommons/hive#26249", msg)
	}

	roleless := fixConn(hub, "carol", fixCaps(capFixPRInterrupt), time.Now().Add(time.Second))
	if got := hub.selectFixTask(roleless); got != nil {
		t.Fatalf("a relay with no agent role was handed lane rework: %+v", got)
	}
}

// The author's first refusal: inside the window another contributor's
// scanner is not handed the row (and its idle answer says so), while the
// author's own relay is.
func TestLaneReworkAuthorFirstRefusal(t *testing.T) {
	hub, _, _ := laneReworkHub(t, time.Now())

	bob := laneScanner(hub, "bob")
	if got := hub.selectFixTask(bob); got != nil {
		t.Fatalf("inside the window a non-author relay was handed the row: %+v", got)
	}
	// The same ask through the whole selection: the idle answer names the
	// rework it was refused.
	msg := hub.selectTask(bob)
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("selectTask = %+v, want an idle answer", msg)
	}
	if msg.Filtered[filterPRReworkAuthorFirstRefusal] != 1 {
		t.Fatalf("filtered = %v, want one %s row", msg.Filtered, filterPRReworkAuthorFirstRefusal)
	}

	author := laneScanner(hub, "clubanderson")
	got := hub.selectFixTask(author)
	if got == nil || got.Kind != taskKindFixPR || len(got.FixPRs) != 1 || got.FixPRs[0].Number != 26249 {
		t.Fatalf("the author's relay = %+v, want the row inside its window", got)
	}
}

// The window is a setting: an explicit 0 turns it off and the takeover is
// immediate again, the behaviour before hivecommons/hive#26249.
func TestLaneReworkFirstRefusalWindowOff(t *testing.T) {
	hub, srv, _ := laneReworkHub(t, time.Now())
	off := 0
	srv.deps.Config.Hub.ReworkAuthorFirstRefusalS = &off

	bob := laneScanner(hub, "bob")
	got := hub.selectFixTask(bob)
	if got == nil || got.Kind != taskKindFixPR || len(got.FixPRs) != 1 || got.FixPRs[0].Number != 26249 {
		t.Fatalf("window off: ready = %+v, want the row handed at once", got)
	}
}

// A relay that cannot deliver the row is not handed it, and its idle answer
// names the rework as the reason.
func TestLaneReworkNoPushAccessNamedInIdleAnswer(t *testing.T) {
	hub, _, _ := laneReworkHub(t, time.Now().Add(-2*time.Hour))
	hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"bob": fixAccessDenied}, fixAccessAllowed)

	bob := laneScanner(hub, "bob")
	msg := hub.selectTask(bob)
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("selectTask = %+v, want an idle answer", msg)
	}
	if msg.Filtered[filterPRReworkNoPushAccess] != 1 {
		t.Fatalf("filtered = %v, want one %s row", msg.Filtered, filterPRReworkNoPushAccess)
	}
}

// One PR, one fixer: a row a lane worker holds a live claim on is not handed
// to a relay, and the idle answer says so.
func TestLaneReworkOneFixerRule(t *testing.T) {
	hub, srv, _ := laneReworkHub(t, time.Now().Add(-2*time.Hour))
	if _, _, blocked := srv.clankerLaneClaims().Claim("scanner", "hivecommons/hive", 26249, clankerLaneSourceRework, "farm-1"); blocked != nil {
		t.Fatalf("seeding the lane claim was refused: %+v", blocked)
	}

	bob := laneScanner(hub, "bob")
	if got := hub.selectFixTask(bob); got != nil {
		t.Fatalf("a row a lane worker holds was handed to a relay: %+v", got)
	}
	msg := hub.selectTask(bob)
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("selectTask = %+v, want an idle answer", msg)
	}
	if msg.Filtered[filterPRReworkInFlight] != 1 {
		t.Fatalf("filtered = %v, want one %s row", msg.Filtered, filterPRReworkInFlight)
	}
}

// The lane hand-out paces itself on the recovery interval without spending
// the budget's count: a row is handed out at most once per interval per
// head, however many relays ask, and the budget stays the budget path's own.
func TestLaneReworkPacing(t *testing.T) {
	hub, _, store := reworkHub(t)
	key := stagelabels.Key("org/r", 1)
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "h1", Count: fixRecoverMaxRequeues, At: time.Now().Add(-time.Hour), PushChecked: true})
	now := time.Now()

	if !hub.paceLaneRework(key, "h1", now) {
		t.Fatal("the first hand-out was paced")
	}
	if hub.paceLaneRework(key, "h1", now.Add(time.Minute)) {
		t.Fatal("a second hand-out inside the interval was allowed")
	}
	if !hub.paceLaneRework(key, "h1", now.Add(fixRecoverInterval)) {
		t.Fatal("a hand-out after the interval was refused")
	}
	rec, _ := store.Get(key)
	if rec.ReworkRequeue.Count != fixRecoverMaxRequeues {
		t.Fatalf("the lane pass spent the budget's count: %+v", rec.ReworkRequeue)
	}
	if !hub.paceLaneRework(key, "h2", now.Add(fixRecoverInterval)) {
		t.Fatal("a new head must start the interval over")
	}
}

// The requeue budget and its spacing are settings
// (hivecommons/hive#26249), not constants.
func TestFixRecoverSettingsFromConfig(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.deps.Config.Hub.FixRecoverMaxRequeues = 1
	srv.deps.Config.Hub.FixRecoverIntervalS = 60
	key := stagelabels.Key("org/r", 1)
	noteRework(store, "org/r", 1, stagelabels.ReturnedToContributor, "alice")
	now := time.Now()

	if !hub.takeFixRecovery(key, "h1", now) {
		t.Fatal("the first requeue was refused")
	}
	if hub.takeFixRecovery(key, "h1", now.Add(30*time.Second)) {
		t.Fatal("a requeue inside the configured interval was allowed")
	}
	if hub.takeFixRecovery(key, "h1", now.Add(time.Minute)) {
		t.Fatal("a requeue past the configured budget of one was allowed")
	}
	if rec, _ := store.Get(key); !hub.fixRecoveryExhausted(rec.ReworkRequeue, "h1") {
		t.Fatalf("budget of one not reported exhausted: %+v", rec.ReworkRequeue)
	}
}
