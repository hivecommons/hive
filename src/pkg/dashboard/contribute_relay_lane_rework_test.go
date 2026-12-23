package dashboard

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26249: idle relay scanners were answered no_matching_work
// while the role-work lane listed unclaimed rework_author_owned rows, because
// a relay was only ever handed actionable issues and fix-queue items.

const (
	laneReworkAuthor = "clubanderson" // author of oneFixerPR
	laneReworkOther  = "danathar"     // another contributor with the scanner grant
)

// laneReworkEntered is when authorOwnedLaneTestServer's rows entered 072 (its
// stage store's fixed clock).
var laneReworkEntered = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// laneReworkLate is past every first-refusal window.
var laneReworkLate = laneReworkEntered.Add(6 * time.Hour)

// laneReworkTestServer is the measured shape: two owner-authored 072 PRs the
// scanner lane offers as rework_author_owned (oneFixerPR by clubanderson,
// oneFixerOther by kellyaa), nothing in the fix queue, and two contributors
// who hold the scanner grant. Push access is answered by canPush.
func laneReworkTestServer(t *testing.T, canPush func(login string) bool) (*Server, *ContributeWSHub) {
	t.Helper()
	s, hub := oneFixerTestServer(t)
	hub.stageStore = s.stageStore
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: laneReworkAuthor, Role: "scanner"},
		config.ClankerAgentGrant{Login: laneReworkOther, Role: "scanner"})
	for _, login := range []string{laneReworkAuthor, laneReworkOther} {
		writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "trusted"})
	}
	hub.fixPushAccessHook = func(login, _ string, _ int) fixAccess {
		if canPush == nil || canPush(login) {
			return fixAccessAllowed
		}
		return fixAccessDenied
	}
	return s, hub
}

var laneReworkConnSeq time.Duration

// laneReworkScanner connects one scanner relay of login that understands
// fix-pr tasks.
func laneReworkScanner(hub *ContributeWSHub, login string) *ContributorConnection {
	laneReworkConnSeq += time.Millisecond
	c := fixConn(hub, login, fixCaps(capFixPRInterrupt), time.Now().Add(laneReworkConnSeq))
	c.profile.TrustTier = "trusted"
	c.role = "scanner"
	c.clankerAgent = true
	return c
}

func laneReworkRecord(t *testing.T, s *Server, number int) stagelabels.Record {
	t.Helper()
	rec, ok := s.stageStore.Get(stagelabels.Key(oneFixerRepo, number))
	if !ok {
		t.Fatalf("no stage record for #%d", number)
	}
	return rec
}

// The fix itself: an idle relay is handed a row the lane offers, as a fix-pr
// task, and a second relay is handed the OTHER row, never the same PR.
func TestLaneReworkIdleRelayIsHandedLaneRows(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	a := laneReworkScanner(hub, laneReworkAuthor)
	b := laneReworkScanner(hub, laneReworkAuthor)

	first, filtered := hub.selectLaneReworkTask(a, laneReworkLate)
	if first == nil || first.Type != "task_assign" || first.Kind != taskKindFixPR {
		t.Fatalf("idle relay got %+v (filtered %v), want a fix-pr task for a lane rework row", first, filtered)
	}
	if first.Mode != string(fixqueue.ModeBoundary) {
		t.Fatalf("mode = %q, want %q: the relay asked, nothing is interrupted", first.Mode, fixqueue.ModeBoundary)
	}
	second, filtered := hub.selectLaneReworkTask(b, laneReworkLate)
	if second == nil {
		t.Fatalf("second idle relay got nothing (filtered %v), want the other lane row", filtered)
	}
	if first.Number == second.Number {
		t.Fatalf("both relays were handed #%d: one PR must have one worker", first.Number)
	}
	got := map[int]bool{first.Number: true, second.Number: true}
	if !got[oneFixerPR] || !got[oneFixerOther] {
		t.Fatalf("handed %v, want #%d and #%d", got, oneFixerPR, oneFixerOther)
	}
	for _, n := range []int{oneFixerPR, oneFixerOther} {
		if d := oneFixerDispatchesFor(hub, n); d != 1 {
			t.Fatalf("#%d has %d dispatches, want exactly 1", n, d)
		}
		if rq := laneReworkRecord(t, s, n).ReworkRequeue; rq.Count != 1 || !rq.PushChecked {
			t.Fatalf("#%d hand-out not booked on the stage record: %+v", n, rq)
		}
	}
	// A relay that already works a fix has no slot for a second one.
	if msg, _ := hub.selectLaneReworkTask(a, laneReworkLate); msg != nil {
		t.Fatalf("a relay holding a fix was handed another: %+v", msg)
	}
}

// One PR, one worker, across the two channels: a row a lane worker claimed is
// not handed to a relay, and a row a relay was handed refuses a lane claim.
func TestLaneReworkRespectsLaneClaimsBothWays(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	a := laneReworkScanner(hub, laneReworkAuthor)
	b := laneReworkScanner(hub, laneReworkAuthor)

	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("lane claim = %d %v, want claimed", code, body)
	}
	s.laneSnapshots().invalidate()
	msg, filtered := hub.selectLaneReworkTask(a, laneReworkLate)
	if msg == nil || msg.Number != oneFixerOther {
		t.Fatalf("relay got %+v (filtered %v), want the unclaimed #%d", msg, filtered, oneFixerOther)
	}
	if d := oneFixerDispatchesFor(hub, oneFixerPR); d != 0 || oneFixerQueued(hub, oneFixerPR) {
		t.Fatalf("the lane-claimed #%d reached the fix queue (dispatches %d)", oneFixerPR, d)
	}
	msg, filtered = hub.selectLaneReworkTask(b, laneReworkLate)
	if msg != nil {
		t.Fatalf("second relay was handed #%d while a lane worker holds the only free row", msg.Number)
	}
	if filtered[filterReworkClaimed] != 1 {
		t.Fatalf("filtered = %v, want %s: 1 for the lane-claimed row", filtered, filterReworkClaimed)
	}
	if rq := laneReworkRecord(t, s, oneFixerPR).ReworkRequeue; rq.Count != 0 {
		t.Fatalf("a refused row spent a hand-out: %+v", rq)
	}
	// The other direction: the row relay a holds answers a lane claim `held`.
	if code, body := oneFixerLaneClaim(t, s, "farm-w2", oneFixerOther); body["status"] != "held" {
		t.Fatalf("lane claim on the relay-held #%d = %d %v, want held", oneFixerOther, code, body)
	}
}

// Another contributor's relay takes the owner's returned PR over when it can
// deliver the fix; with contribute.rework_takeover off it is kept for the
// author's own relays.
func TestLaneReworkTakeoverByAnotherContributor(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	other := laneReworkScanner(hub, laneReworkOther)

	off := false
	s.deps.Config.Contribute.ReworkTakeover = &off
	msg, filtered := hub.selectLaneReworkTask(other, laneReworkLate)
	if msg != nil {
		t.Fatalf("takeover is off, yet %s was handed #%d", laneReworkOther, msg.Number)
	}
	if filtered[filterReworkOtherAuthor] != 2 {
		t.Fatalf("filtered = %v, want %s: 2", filtered, filterReworkOtherAuthor)
	}
	if len(hub.fixQueue().Queued("")) != 0 {
		t.Fatal("a refused row must not be queued")
	}

	s.deps.Config.Contribute.ReworkTakeover = nil // default: on
	msg, filtered = hub.selectLaneReworkTask(other, laneReworkLate)
	if msg == nil {
		t.Fatalf("default takeover: %s got nothing (filtered %v)", laneReworkOther, filtered)
	}
	if len(msg.FixPRs) != 1 || msg.FixPRs[0].Author == "" || msg.FixPRs[0].Author == laneReworkOther {
		t.Fatalf("the task must name the PR's author, not the worker: %+v", msg.FixPRs)
	}
	// The board names the worker that holds it now.
	work, ok := hub.FixWorkFor(msg.FixPRs[0].Author, oneFixerRepo, msg.Number)
	if !ok || !work.InFlight || work.Worker != laneReworkOther {
		t.Fatalf("FixWorkFor = %+v ok=%v, want in flight with worker %q", work, ok, laneReworkOther)
	}
}

// The author's own relays get first refusal for a short window while one of
// them is online; after it, or when no author relay is online, nobody waits.
func TestLaneReworkAuthorFirstWindow(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	other := laneReworkScanner(hub, laneReworkOther)
	other2 := laneReworkScanner(hub, laneReworkOther)
	// The author of oneFixerPR has a relay online; oneFixerOther's has none.
	laneReworkScanner(hub, laneReworkAuthor)

	inside := laneReworkEntered.Add(config.DefaultReworkAuthorFirstWindow / 2)
	msg, filtered := hub.selectLaneReworkTask(other, inside)
	if msg == nil || msg.Number != oneFixerOther {
		t.Fatalf("inside the window got %+v (filtered %v), want #%d whose author has no relay online", msg, filtered, oneFixerOther)
	}
	msg, filtered = hub.selectLaneReworkTask(other2, inside)
	if msg != nil {
		t.Fatalf("#%d was taken from its online author inside the first-refusal window", msg.Number)
	}
	if filtered[filterReworkAuthorFirst] != 1 {
		t.Fatalf("filtered = %v, want %s: 1", filtered, filterReworkAuthorFirst)
	}
	// A shorter configured window has already passed at the same instant.
	s.deps.Config.Contribute.ReworkAuthorFirstWindow = "1m"
	msg, filtered = hub.selectLaneReworkTask(other2, inside)
	if msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("after the window got %+v (filtered %v), want #%d", msg, filtered, oneFixerPR)
	}
}

// A relay whose contributor cannot push the branch, and that is lent no key,
// is not handed the row; nothing is queued and no hand-out is spent.
func TestLaneReworkCannotPushIsNotHandedOut(t *testing.T) {
	s, hub := laneReworkTestServer(t, func(login string) bool { return login != laneReworkOther })
	other := laneReworkScanner(hub, laneReworkOther)

	msg, filtered := hub.selectLaneReworkTask(other, laneReworkLate)
	if msg != nil {
		t.Fatalf("a relay that cannot push was handed #%d", msg.Number)
	}
	if filtered[filterReworkCannotPush] != 2 {
		t.Fatalf("filtered = %v, want %s: 2", filtered, filterReworkCannotPush)
	}
	if len(hub.fixQueue().Queued("")) != 0 || len(hub.fixQueue().InFlight("")) != 0 {
		t.Fatal("a row nobody asking can push must not enter the fix queue")
	}
	for _, n := range []int{oneFixerPR, oneFixerOther} {
		if rq := laneReworkRecord(t, s, n).ReworkRequeue; rq.Count != 0 || !rq.At.IsZero() {
			t.Fatalf("#%d spent a hand-out on a relay that cannot push: %+v", n, rq)
		}
	}
	// The same rows go to a relay that can.
	if msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), laneReworkLate); msg == nil {
		t.Fatalf("a relay that can push got nothing (filtered %v)", filtered)
	}
}

// Pacing is the stage record's, and both limits are settings: a head handed
// out inside contribute.rework_requeue_interval waits, and a head that has had
// contribute.relay_rework_max_handouts hand-outs is left alone.
func TestLaneReworkPacingIsConfigurable(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	c := laneReworkScanner(hub, laneReworkAuthor)
	key := stagelabels.Key(oneFixerRepo, oneFixerPR)
	otherKey := stagelabels.Key(oneFixerRepo, oneFixerOther)
	now := laneReworkLate
	spent := stagelabels.ReworkRequeue{Head: "bbb", Count: config.DefaultRelayReworkMaxHandouts, At: now.Add(-time.Hour), PushChecked: true}
	s.stageStore.SetReworkRequeue(otherKey, spent)

	s.stageStore.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "aaa", Count: 1, At: now.Add(-config.DefaultReworkRequeueInterval / 2), PushChecked: true})
	msg, filtered := hub.selectLaneReworkTask(c, now)
	if msg != nil {
		t.Fatalf("handed #%d inside the hand-out interval or past the cap", msg.Number)
	}
	if filtered[filterReworkCooldown] != 1 || filtered[filterReworkHandoutsSpent] != 1 {
		t.Fatalf("filtered = %v, want %s: 1 and %s: 1", filtered, filterReworkCooldown, filterReworkHandoutsSpent)
	}

	// The lost-delivery budget (3 by default) is NOT the lane's cap: a head
	// that spent it is still handed out.
	s.stageStore.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "aaa", Count: config.DefaultReworkRequeueMax, At: now.Add(-time.Hour), PushChecked: true})
	if hub.takeFixRecovery(key, "aaa", now) {
		t.Fatal("the lost-delivery requeue must stay refused at its own budget")
	}
	msg, filtered = hub.selectLaneReworkTask(c, now)
	if msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("a head past the requeue budget but under the lane cap got %+v (filtered %v)", msg, filtered)
	}
	if rq := laneReworkRecord(t, s, oneFixerPR).ReworkRequeue; rq.Count != config.DefaultReworkRequeueMax+1 {
		t.Fatalf("hand-out count = %d, want %d", rq.Count, config.DefaultReworkRequeueMax+1)
	}

	// Raising the cap releases the spent head.
	s.stageStore.SetReworkRequeue(otherKey, spent)
	s.deps.Config.Contribute.RelayReworkMaxHandouts = config.DefaultRelayReworkMaxHandouts + 1
	d := laneReworkScanner(hub, laneReworkAuthor)
	msg, filtered = hub.selectLaneReworkTask(d, now)
	if msg == nil || msg.Number != oneFixerOther {
		t.Fatalf("with a raised cap got %+v (filtered %v), want #%d", msg, filtered, oneFixerOther)
	}
}

// contribute.rework_requeue_max and contribute.rework_requeue_interval pace
// the lost-delivery requeue; they were compile-time constants.
func TestFixRecoveryBudgetReadsSettings(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	key := stagelabels.Key(oneFixerRepo, oneFixerPR)
	now := laneReworkLate

	s.deps.Config.Contribute.ReworkRequeueMax = 1
	s.deps.Config.Contribute.ReworkRequeueInterval = "2m"
	if hub.reworkRequeueMax() != 1 || hub.reworkRequeueInterval() != 2*time.Minute {
		t.Fatalf("settings not read: max=%d interval=%s", hub.reworkRequeueMax(), hub.reworkRequeueInterval())
	}
	if !hub.takeFixRecovery(key, "aaa", now) {
		t.Fatal("first requeue refused")
	}
	if hub.takeFixRecovery(key, "aaa", now.Add(time.Minute)) {
		t.Fatal("requeued inside the configured interval")
	}
	if hub.takeFixRecovery(key, "aaa", now.Add(3*time.Minute)) {
		t.Fatal("requeued past the configured budget of 1")
	}
	if rq := laneReworkRecord(t, s, oneFixerPR).ReworkRequeue; !fixRecoveryExhaustedAt(rq, "aaa", hub.reworkRequeueMax()) {
		t.Fatalf("budget of 1 not read as exhausted: %+v", rq)
	}
	s.deps.Config.Contribute.ReworkRequeueMax = 2
	if !hub.takeFixRecovery(key, "aaa", now.Add(3*time.Minute)) {
		t.Fatal("a raised budget must allow the next requeue")
	}
	// Unset: the defaults, which are the old constants.
	s.deps.Config.Contribute = config.ContributeConfig{}
	if hub.reworkRequeueMax() != fixRecoverMaxRequeues || hub.reworkRequeueInterval() != fixRecoverInterval {
		t.Fatalf("defaults changed: max=%d interval=%s", hub.reworkRequeueMax(), hub.reworkRequeueInterval())
	}
	bare := &ContributeWSHub{}
	if bare.reworkRequeueMax() != fixRecoverMaxRequeues || bare.reworkRequeueInterval() != fixRecoverInterval || bare.relayReworkMaxHandouts() != config.DefaultRelayReworkMaxHandouts {
		t.Fatal("a hub with no config must keep the defaults")
	}
}

// The idle answer names PR rework that was filtered, and only a "nothing for
// you" answer is ever replaced by work.
func TestLaneReworkIdleAnswer(t *testing.T) {
	s, hub := laneReworkTestServer(t, func(login string) bool { return login != laneReworkOther })
	other := laneReworkScanner(hub, laneReworkOther)

	got := hub.withLaneRework(other, hub.taskUnavailable(taskUnavailableQueueEmpty))
	if got.Type != "task_unavailable" || got.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("answer = %s/%s, want task_unavailable/%s: rework rows exist", got.Type, got.Reason, taskUnavailableNoMatchingWork)
	}
	if got.Filtered[filterReworkCannotPush] != 2 {
		t.Fatalf("filtered = %v, want %s: 2", got.Filtered, filterReworkCannotPush)
	}
	// Issue filters already counted are kept beside the rework ones.
	base := hub.taskUnavailable(taskUnavailableNoMatchingWork)
	base.Filtered = map[string]int{filterCooldown: 3}
	if got := hub.withLaneRework(other, base); got.Filtered[filterCooldown] != 3 || got.Filtered[filterReworkCannotPush] != 2 {
		t.Fatalf("filtered = %v, want the issue count kept and the rework count added", got.Filtered)
	}

	author := laneReworkScanner(hub, laneReworkAuthor)
	// A policy refusal is returned unchanged and hands out nothing.
	for _, reason := range []string{taskUnavailableTierDisabled, taskUnavailableConcurrencyLimit, taskUnavailableFailureStreak, taskUnavailableContributionSuspended} {
		refusal := hub.taskUnavailable(reason)
		if got := hub.withLaneRework(author, refusal); got != refusal || got.Reason != reason || got.Filtered != nil {
			t.Fatalf("refusal %s was changed: %+v", reason, got)
		}
	}
	if hub.withLaneRework(author, nil) != nil {
		t.Fatal("a nil selection result must stay nil")
	}
	if n := len(hub.fixQueue().InFlight("")); n != 0 {
		t.Fatalf("a refused relay was handed %d fixes", n)
	}
	// The setting off: the answer is untouched and nothing is handed out.
	off := false
	s.deps.Config.Contribute.RelayLaneRework = &off
	empty := hub.taskUnavailable(taskUnavailableQueueEmpty)
	if got := hub.withLaneRework(author, empty); got != empty || got.Reason != taskUnavailableQueueEmpty || got.Filtered != nil {
		t.Fatalf("relay_lane_rework off, yet the answer changed: %+v", got)
	}
	// Default (on): the same relay is handed the row.
	s.deps.Config.Contribute.RelayLaneRework = nil
	if got := hub.withLaneRework(author, hub.taskUnavailable(taskUnavailableNoMatchingWork)); got.Type != "task_assign" || got.Kind != taskKindFixPR {
		t.Fatalf("an idle relay that can push got %+v, want a fix-pr task", got)
	}
}

// Only a relay that holds an issue-lane role, still permitted, and that
// understands fix-pr tasks is offered lane rework.
func TestLaneReworkOnlyForGrantedIssueLaneRelays(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)

	noRole := laneReworkScanner(hub, laneReworkAuthor)
	noRole.role = ""
	oldRelay := laneReworkScanner(hub, laneReworkAuthor)
	oldRelay.capabilities = fixCaps()
	reviewer := laneReworkScanner(hub, laneReworkAuthor)
	reviewer.role = "reviewer"
	ungranted := laneReworkScanner(hub, "mallory")
	for name, c := range map[string]*ContributorConnection{"no role": noRole, "no fix-pr capability": oldRelay, "review-queue role": reviewer, "no grant": ungranted} {
		if msg, filtered := hub.selectLaneReworkTask(c, laneReworkLate); msg != nil || filtered != nil {
			t.Fatalf("%s: got %+v / %v, want nothing", name, msg, filtered)
		}
	}
	// A repository outside the relay's acknowledged scope is counted, not handed out.
	scoped := laneReworkScanner(hub, laneReworkAuthor)
	scoped.repoScope = &contributorRepoScope{mode: repoScopeModeSelected, repos: map[string]struct{}{repoScopeID(repoScopeDefaultForge, s.deps.Config.GitHub.Forge(), "hivecommons/elsewhere"): {}}}
	msg, filtered := hub.selectLaneReworkTask(scoped, laneReworkLate)
	if msg != nil || filtered[filterReworkOutOfScope] != 2 {
		t.Fatalf("out-of-scope relay got %+v / %v, want %s: 2", msg, filtered, filterReworkOutOfScope)
	}
	// An operator hold on the PR is counted too.
	held := laneReworkScanner(hub, laneReworkAuthor)
	s.deps.Config.Hub.ContributeQueueHold = []string{"hivecommons/hive#25724", "hivecommons/hive#25813"}
	msg, filtered = hub.selectLaneReworkTask(held, laneReworkLate)
	if msg != nil || filtered[filterReworkOperatorHold] != 2 {
		t.Fatalf("held rows: got %+v / %v, want %s: 2", msg, filtered, filterReworkOperatorHold)
	}
}

// End to end through selectTask: with no queued fix and no admissible issue, a
// `ready` from an idle scanner relay is answered with lane rework instead of
// "no work"; a relay that may take none of it is told what was filtered.
func TestSelectTaskFallsBackToLaneRework(t *testing.T) {
	s, hub := laneReworkTestServer(t, func(login string) bool { return login != laneReworkOther })
	// The measured state: every returned head has spent its lost-delivery
	// requeues, so the fix queue is empty and stays empty.
	for _, rec := range s.stageStore.ByStage(stagelabels.ReturnedToContributor) {
		s.stageStore.SetReworkRequeue(rec.Key, stagelabels.ReworkRequeue{Head: rec.Record.NudgeHead, Count: fixRecoverMaxRequeues, At: laneReworkEntered, PushChecked: true})
	}
	author := laneReworkScanner(hub, laneReworkAuthor)
	if msg := hub.selectFixTask(author); msg != nil {
		t.Fatalf("precondition: the fix queue must have nothing for the relay, got %+v", msg)
	}

	got := hub.selectTask(author)
	if got == nil || got.Type != "task_assign" || got.Kind != taskKindFixPR {
		t.Fatalf("selectTask = %+v, want a fix-pr task for a lane rework row", got)
	}
	if n := len(got.FixPRs); n != 1 {
		t.Fatalf("the task carries %d PRs, want the one lane row", n)
	}
	refused := hub.selectTask(laneReworkScanner(hub, laneReworkOther))
	if refused == nil || refused.Type != "task_unavailable" || refused.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("selectTask = %+v, want task_unavailable/%s", refused, taskUnavailableNoMatchingWork)
	}
	if refused.Filtered[filterReworkCannotPush] != 1 {
		t.Fatalf("filtered = %v, want %s: 1 (the other row is in flight)", refused.Filtered, filterReworkCannotPush)
	}
}

// The board names the contributor whose relay holds the rework, not only the
// author it was first asked of.
func TestStageTrackerReworkNamesTheWorker(t *testing.T) {
	now := laneReworkLate
	it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: oneFixerPR, Author: laneReworkAuthor, Head: "aaa"}
	rec := stagelabels.Record{Stage: stagelabels.ReturnedToContributor, EnteredAt: laneReworkEntered}
	lookup := func(worker string) func(string, string, int) (StageTrackerFixWork, bool) {
		return func(string, string, int) (StageTrackerFixWork, bool) {
			return StageTrackerFixWork{InFlight: true, DispatchedAt: now, Mode: "boundary", Worker: worker}, true
		}
	}
	rw := stageTrackerReworkFor(it, laneReworkAuthor, stagelabels.ReturnedToContributor, rec, true, lookup(laneReworkOther), now)
	if rw == nil || rw.State != reworkStateInProgress || rw.Actor != laneReworkOther {
		t.Fatalf("rework = %+v, want in progress with actor %q", rw, laneReworkOther)
	}
	if own := stageTrackerReworkFor(it, laneReworkAuthor, stagelabels.ReturnedToContributor, rec, true, lookup(""), now); own == nil || own.Actor != laneReworkAuthor {
		t.Fatalf("an unknown worker must leave the author as actor: %+v", own)
	}

	it.Rework = rw
	it.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: laneReworkAuthor, Source: claimantSourceAuthor}
	stageTrackerReworkWorkerClaimant(&it)
	if c := it.Claimant; c == nil || c.Login != laneReworkOther || c.Source != claimantSourceFixQueue || c.Kind != claimantKindClanker {
		t.Fatalf("claimant = %+v, want the working contributor from the fix queue", it.Claimant)
	}
	// The author working their own PR keeps the author-derived holder.
	own := StageTrackerItem{Author: laneReworkAuthor, Rework: &StageTrackerRework{State: reworkStateInProgress, Evidence: reworkEvidenceClaim, Actor: laneReworkAuthor},
		Claimant: &StageTrackerClaimant{Login: laneReworkAuthor, Source: claimantSourceAuthor}}
	stageTrackerReworkWorkerClaimant(&own)
	if own.Claimant.Source != claimantSourceAuthor {
		t.Fatalf("an author working their own PR was re-attributed: %+v", own.Claimant)
	}
	// A claim-ledger holder wins, and a row not in progress is left alone.
	ledger := StageTrackerItem{Author: laneReworkAuthor, Rework: &StageTrackerRework{State: reworkStateInProgress, Evidence: reworkEvidenceClaim, Actor: laneReworkOther},
		Claimant: &StageTrackerClaimant{Login: "zoe", Source: claimantSourceClaimLedger}}
	stageTrackerReworkWorkerClaimant(&ledger)
	if ledger.Claimant.Login != "zoe" {
		t.Fatalf("a ledger holder was overwritten: %+v", ledger.Claimant)
	}
	queued := StageTrackerItem{Author: laneReworkAuthor, Rework: &StageTrackerRework{State: reworkStateRequested, Evidence: reworkEvidenceQueued, Actor: laneReworkOther}}
	stageTrackerReworkWorkerClaimant(&queued)
	stageTrackerReworkWorkerClaimant(nil)
	if queued.Claimant != nil {
		t.Fatalf("a queued row has no worker yet: %+v", queued.Claimant)
	}

	if got := fixDispatchWorker(fixqueue.Dispatch{Holder: "danathar", Lease: &fixqueue.Lease{Owner: "Danathar"}}); got != "Danathar" {
		t.Fatalf("worker = %q, want the lease owner", got)
	}
	if got := fixDispatchWorker(fixqueue.Dispatch{Holder: "danathar"}); got != "danathar" {
		t.Fatalf("worker = %q, want the booked holder", got)
	}
}

// The hand-out follows the lane's priority order (hivecommons/hive#26224): an
// owner's star moves a rework row to the head of what an idle relay is handed,
// and without one the lane's ordinary order decides.
func TestLaneReworkFollowsLanePriorityOrder(t *testing.T) {
	_, plain := laneReworkTestServer(t, nil)
	first, filtered := plain.selectLaneReworkTask(laneReworkScanner(plain, laneReworkAuthor), laneReworkLate)
	if first == nil {
		t.Fatalf("baseline: nothing handed out (filtered %v)", filtered)
	}
	other := oneFixerOther
	if first.Number == oneFixerOther {
		other = oneFixerPR
	}

	s, hub := laneReworkTestServer(t, nil)
	starAs(t, s, "Olive", config.RoleOwner, fmt.Sprintf("%s#%d", oneFixerRepo, other))
	s.laneSnapshots().invalidate()
	starred, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), laneReworkLate)
	if starred == nil || starred.Number != other {
		t.Fatalf("with #%d starred by an owner the relay got %+v (filtered %v), want the starred row first", other, starred, filtered)
	}
}
