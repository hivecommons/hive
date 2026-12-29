package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26253: scanner workers are offered the hive's own pull
// requests in rework (stage 070 and 072), one worker per pull request, the
// resident fixer included.

const (
	hiveReworkBot = "hive-bot[bot]"
	// The hive-authored rows of hiveReworkTestServer.
	hiveReworkConflict = 26001 // 070, conflicting only (base-only rework)
	hiveReworkRedCheck = 26002 // 070, a failing check
	hiveReworkChanges  = 26003 // 072, changes requested
	hiveReworkHealthy  = 26004 // 070, no defect a push repairs
	hiveReworkForged   = 26005 // author/hive label on a stranger's PR
	hiveReworkFork     = 26006 // hive PR on a fork the hive cannot push
)

func hiveReworkHead(number int) string {
	return map[int]string{
		hiveReworkConflict: "h26001", hiveReworkRedCheck: "h26002", hiveReworkChanges: "h26003",
		hiveReworkHealthy: "h26004", hiveReworkForged: "h26005", hiveReworkFork: "h26006",
	}[number]
}

// hiveReworkTestServer is laneReworkTestServer (two owner-authored 072 rows,
// a real hub, two contributors with the scanner grant) plus the measured
// shape: the hive's own PRs waiting at 070 and 072, a stranger's PR wearing
// the hive's author label, and a hive PR nobody can push.
func hiveReworkTestServer(t *testing.T, canPush func(login string) bool) (*Server, *ContributeWSHub) {
	t.Helper()
	s, hub := laneReworkTestServer(t, canPush)
	// These rows are hours old by design (age orders them); a limit that long
	// keeps them off the offer-past-limit first slot (hivecommons/hive#27710).
	// A test about that slot resets the limit.
	s.deps.Config.Hub.PRWaitOfferLimit = "9999h"
	if s.deps.GHClient == nil {
		s.deps.GHClient = ghpkg.NewClientForTest("http://127.0.0.1:1", "hivecommons", []string{"hive"}, s.logger)
	}
	s.deps.GHClient.SetAppBotLogin(hiveReworkBot)
	// The dispatch state is a file: an empty one, so no test reads the
	// machine's own.
	residentFixerTestState(t)

	fixing, returned := stagelabels.Fixing.Label(), stagelabels.ReturnedToContributor.Label()
	pr := func(number int, title, author string, labels ...string) FrontendPR {
		return FrontendPR{PullRequest: ghpkg.PullRequest{
			Number: number, Title: title, Author: author, HeadSHA: hiveReworkHead(number), Labels: labels,
			// The lower the number the older the PR: #26001 is the oldest.
			CreatedAt: laneReworkEntered.Add(-time.Duration(hiveReworkFork-number+1) * time.Hour),
		}}
	}
	fork := pr(hiveReworkFork, "fork the hive cannot push", hiveReworkBot, fixing, "author/hive")
	fork.FromFork = true
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	repo := status.Repos[0]
	repo.OpenPrs = append(append([]any{}, repo.OpenPrs...),
		pr(hiveReworkConflict, "conflicting with the base", hiveReworkBot, fixing, "author/hive", "needs-rebase"),
		pr(hiveReworkRedCheck, "unit tests red", hiveReworkBot, fixing, "author/hive"),
		pr(hiveReworkChanges, "reviewer asked for changes", hiveReworkBot, returned, "author/hive"),
		pr(hiveReworkHealthy, "nothing to repair", hiveReworkBot, fixing, "author/hive"),
		pr(hiveReworkForged, "a stranger's branch", "stranger", fixing, "author/hive"),
		fork,
	)
	status.Repos[0] = repo
	for number, entry := range map[int]struct {
		stage  stagelabels.Stage
		reason string
	}{
		hiveReworkConflict: {stagelabels.Fixing, stagelabels.LaneReasonConflicting},
		hiveReworkRedCheck: {stagelabels.Fixing, "check-failing:unit"},
		hiveReworkChanges:  {stagelabels.ReturnedToContributor, stagelabels.LaneReasonChangesRequested},
		hiveReworkHealthy:  {stagelabels.Fixing, "awaiting-review"},
		hiveReworkForged:   {stagelabels.Fixing, "check-failing:unit"},
		hiveReworkFork:     {stagelabels.Fixing, "check-failing:unit"},
	} {
		s.stageStore.Observe(stagelabels.Key(oneFixerRepo, number), entry.stage, entry.reason)
	}
	hiveReworkSkipSweeps(s)
	s.UpdateStatus(status)
	s.laneSnapshots().invalidate()
	return s, hub
}

// hiveReworkSkipSweeps marks the background sweeps a status update starts on a
// server with a GitHub client (stall fallback, review-question auto-decide,
// closed rows) as having just run. They build the board from the config, the
// claim store and the stage records while the test changes those next, and none
// of them is what these tests are about.
func hiveReworkSkipSweeps(s *Server) {
	now := time.Now()
	s.stallFallbackMu.Lock()
	s.stallFallbackLastAt = now
	s.stallFallbackMu.Unlock()
	s.reviewQuestionAuto.mu.Lock()
	s.reviewQuestionAuto.lastAt = now
	s.reviewQuestionAuto.mu.Unlock()
	s.closedSweep.mu.Lock()
	s.closedSweep.lastAt = now
	s.closedSweep.mu.Unlock()
}

// hiveReworkLane lists the scanner lane's offered rows and its withheld rows
// by PR number.
func hiveReworkLane(t *testing.T, s *Server) (map[int]clankerRoleWorkItem, map[int]clankerRoleWorkWithheld, []int) {
	t.Helper()
	s.laneSnapshots().invalidate()
	items, withheld, _ := s.clankerUnclaimedLane(context.Background(), "scanner")
	byNumber, held, order := map[int]clankerRoleWorkItem{}, map[int]clankerRoleWorkWithheld{}, []int{}
	for _, it := range items {
		byNumber[it.Number] = it
		order = append(order, it.Number)
	}
	for _, w := range withheld {
		held[w.Number] = w
	}
	return byNumber, held, order
}

// hiveReworkRefreshBoard makes the next lane build read a board built from
// the current state: the tracker payload is memoised, and a lane snapshot is
// kept per role.
func hiveReworkRefreshBoard(s *Server) {
	// A lane read prefers a stale board to waiting for a rebuild, so the old
	// body is dropped rather than marked stale.
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{}
	s.stageTrackerCacheMu.Unlock()
	s.laneSnapshots().invalidate()
}

func hiveReworkSetting(s *Server, on bool) {
	s.deps.Config.Contribute.HiveAuthoredRework = &on
	s.laneSnapshots().invalidate()
}

// The offer: a hive-authored PR at 070 or 072 with a defect a push repairs is
// a rework row on the lane; a stranger's PR wearing the hive's label, a row
// with nothing to repair and a fork nobody can push are not.
func TestHiveAuthoredReworkIsOfferedOnTheLane(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	items, _, _ := hiveReworkLane(t, s)
	for _, n := range []int{hiveReworkConflict, hiveReworkRedCheck, hiveReworkChanges} {
		row, ok := items[n]
		if !ok {
			t.Fatalf("hive-authored #%d is not offered: %v", n, items)
		}
		if row.Source != clankerLaneSourceRework || !row.HiveAuthored || row.HeadSHA != hiveReworkHead(n) {
			t.Fatalf("#%d = source %q hive_authored %v head %q, want a hive-authored rework row", n, row.Source, row.HiveAuthored, row.HeadSHA)
		}
	}
	if !items[hiveReworkConflict].BaseOnly || items[hiveReworkRedCheck].BaseOnly || items[hiveReworkChanges].BaseOnly {
		t.Fatalf("base_only: conflict %v red %v changes %v, want only the conflicting row", items[hiveReworkConflict].BaseOnly, items[hiveReworkRedCheck].BaseOnly, items[hiveReworkChanges].BaseOnly)
	}
	for n, why := range map[int]string{
		hiveReworkHealthy: "no defect a push repairs",
		hiveReworkForged:  "a stranger's PR must not be admitted by a label",
		hiveReworkFork:    "no worker can push the fork's branch",
	} {
		if _, ok := items[n]; ok {
			t.Fatalf("#%d is offered: %s", n, why)
		}
	}
	// The owner-authored rows the lane already carried are still there, and
	// are not marked as the hive's.
	if row, ok := items[oneFixerPR]; !ok || row.HiveAuthored {
		t.Fatalf("owner-authored #%d = %+v (listed %v), want it offered and not hive_authored", oneFixerPR, row, ok)
	}
	// The claim-time re-check agrees with the listing.
	for n, want := range map[int]bool{hiveReworkConflict: true, hiveReworkHealthy: false, hiveReworkForged: false} {
		if _, got, _ := s.claimInAuthorOwnedReworkLane(context.Background(), "scanner", oneFixerRepo, n); got != want {
			t.Fatalf("claim-time admission of #%d = %v, want %v", n, got, want)
		}
	}
}

// contribute.hive_authored_rework off restores the lane and the fixer to what
// they were: no hive-authored row, no yield, no hold.
func TestHiveAuthoredReworkSettingOffRestoresToday(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	hiveReworkSetting(s, false)
	items, withheld, _ := hiveReworkLane(t, s)
	for _, n := range []int{hiveReworkConflict, hiveReworkRedCheck, hiveReworkChanges} {
		if _, ok := items[n]; ok {
			t.Fatalf("hive-authored #%d is offered with the setting off", n)
		}
		if _, ok := withheld[n]; ok {
			t.Fatalf("hive-authored #%d is lane work (withheld) with the setting off", n)
		}
	}
	if _, ok := items[oneFixerPR]; !ok {
		t.Fatalf("owner-authored #%d left the lane with the setting off", oneFixerPR)
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkRedCheck); code == http.StatusOK {
		t.Fatalf("a hive-authored PR was claimable with the setting off: %v", body)
	}
	// The resident fixer's half is off too: a worker's claim does not make
	// the planner yield, and a pending fix does not refuse a claim.
	if code, _ := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code != http.StatusOK {
		t.Fatalf("owner-authored claim status %d", code)
	}
	if holder, held := s.ReviewFixerHeld(oneFixerRepo, oneFixerPR); held {
		t.Fatalf("the planner is told %q holds the PR with the setting off", holder)
	}
	residentFixerTestState(t, review.PendingFix{Repo: oneFixerRepo, Number: oneFixerOther, HeadSHA: "bbb", Agent: "scanner", Attempts: 1, Dispatched: time.Now().Add(-time.Minute)})
	if code, body := oneFixerLaneClaim(t, s, "farm-w2", oneFixerOther); code != http.StatusOK {
		t.Fatalf("a pending resident fix refused a claim with the setting off: %d %v", code, body)
	}
	if msg, _ := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate); msg != nil && msg.Number >= hiveReworkConflict && msg.Number <= hiveReworkFork {
		t.Fatalf("a relay was handed hive-authored #%d with the setting off", msg.Number)
	}
}

// Worker first: a lane worker's claim on a hive-authored PR makes the planner
// yield, by name, and the PR returns to the fixer when the claim is released
// or lapses.
func TestHiveAuthoredReworkWorkerClaimMakesTheFixerYield(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	if _, held := s.ReviewFixerHeld(oneFixerRepo, hiveReworkRedCheck); held {
		t.Fatal("an unclaimed PR reads as held")
	}
	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkRedCheck)
	if code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("lane claim on a hive-authored PR = %d %v, want claimed", code, body)
	}
	holder, held := s.ReviewFixerHeld(oneFixerRepo, hiveReworkRedCheck)
	if !held || holder != oneFixerFarm+"#"+oneFixerWorker {
		t.Fatalf("ReviewFixerHeld = %q, %v; want the lane worker", holder, held)
	}
	// A second worker is refused the same PR by name.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", oneFixerFarm,
		map[string]any{"role": "scanner", "repo": oneFixerRepo, "number": hiveReworkRedCheck, "instance": "farm-w2"})
	if rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), `"held"`) {
		t.Fatalf("a second worker was given the same PR: %s", rec.Body.String())
	}
	// Lapse: the holder died without releasing. The claim's expiry is its
	// only bound, and past it the PR is the fixer's again.
	claims := s.clankerLaneClaims()
	base := time.Now()
	claims.now = func() time.Time { return base.Add(claims.claimTTL() + time.Second) }
	if holder, held := s.ReviewFixerHeld(oneFixerRepo, hiveReworkRedCheck); held {
		t.Fatalf("a lapsed claim still holds the PR for %q", holder)
	}
}

// Fixer first: a PR the resident fixer is working (a delivered fix kick on
// the current head, inside its window) is refused to a lane worker and not
// handed to a relay; a kick for an older head, or one past its window, holds
// nothing, so the PR returns to the workers.
func TestHiveAuthoredReworkFixerWorkingWithholdsFromWorkers(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	relay := laneReworkScanner(hub, laneReworkOther)
	pending := func(head string, age time.Duration) review.PendingFix {
		return review.PendingFix{Repo: oneFixerRepo, Number: hiveReworkRedCheck, HeadSHA: head, Agent: "scanner", Attempts: 1, Dispatched: time.Now().Add(-age)}
	}

	residentFixerTestState(t, pending(hiveReworkHead(hiveReworkRedCheck), time.Minute))
	// The board already shows the fixer on the head, so the lane withholds
	// the row and the refused claim says who has it.
	code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkRedCheck)
	reason, _ := body["reason"].(string)
	if code == http.StatusOK || body["ok"] != false || !strings.Contains(reason, "resident fixer") || !strings.Contains(reason, "scanner") {
		t.Fatalf("claim on a PR the fixer is working = %d %v, want a refusal naming the resident fixer and its agent", code, body)
	}
	if _, held := s.clankerLaneClaims().liveClaim("scanner", oneFixerRepo, hiveReworkRedCheck); held {
		t.Fatal("a refused claim was written to the ledger")
	}
	// The exclusion lock's own read agrees, for a kick newer than the board's
	// last build: held, by the fixer agent.
	fixer, _, unlock := s.lockLaneFixClaim(clankerLaneIssues, "scanner", oneFixerRepo, hiveReworkRedCheck, oneFixerFarm+"#"+oneFixerWorker)
	unlock()
	if fixer == nil || fixer.Source != fixerHolderSourceResidentFixer || fixer.Holder != "scanner" {
		t.Fatalf("lockLaneFixClaim = %+v, want the resident fixer as the holder", fixer)
	}
	s.laneSnapshots().invalidate()
	// Every other row is claimed away, so the fixer-held row is the only one
	// the relay could have been handed.
	for i, n := range []int{hiveReworkConflict, hiveReworkChanges, oneFixerPR, oneFixerOther} {
		if code, body := oneFixerLaneClaim(t, s, fmt.Sprintf("farm-w%d", i+2), n); code != http.StatusOK {
			t.Fatalf("claim #%d = %d %v", n, code, body)
		}
	}
	s.laneSnapshots().invalidate()
	msg, filtered := hub.selectLaneReworkTask(relay, laneReworkLate)
	if msg != nil {
		t.Fatalf("a relay was handed #%d while the fixer works the only free row", msg.Number)
	}
	if filtered[filterReworkResidentFixer] != 1 {
		t.Fatalf("filtered = %v, want %s: 1 naming the resident fixer", filtered, filterReworkResidentFixer)
	}

	// A kick for an older head is history: the fixer pushed since, or the
	// head moved under it.
	residentFixerTestState(t, pending("an-older-head", time.Minute))
	hiveReworkRefreshBoard(s)
	if msg, filtered := hub.selectLaneReworkTask(relay, laneReworkLate); msg == nil || msg.Number != hiveReworkRedCheck {
		t.Fatalf("with only an old-head kick on the books the relay got %+v (filtered %v), want #%d", msg, filtered, hiveReworkRedCheck)
	}
}

// Lapse on the fixer's side: a kick past the pending-fix TTL with the head
// unchanged no longer holds the PR, and a lane worker may claim it.
func TestHiveAuthoredReworkLapsedFixerKickReturnsThePR(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	head := hiveReworkHead(hiveReworkRedCheck)
	stale := review.PendingFix{Repo: oneFixerRepo, Number: hiveReworkRedCheck, HeadSHA: head, Agent: "scanner", Attempts: 1,
		Dispatched: time.Now().Add(-review.DefaultPendingFixTTL - time.Minute)}
	residentFixerTestState(t, stale)
	if _, held := residentFixOn(s.residentFixState(), oneFixerRepo, hiveReworkRedCheck, head, s.residentFixTTL(), time.Now()); held {
		t.Fatal("a kick past its window still holds the PR")
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkRedCheck); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim after the fixer's kick lapsed = %d %v, want claimed", code, body)
	}
	// A configured window is honoured.
	s.deps.Config.Review.PendingFixTTL = "6h"
	if _, held := residentFixOn(s.residentFixState(), oneFixerRepo, hiveReworkRedCheck, head, s.residentFixTTL(), time.Now()); !held {
		t.Fatal("a kick inside a longer pending-fix TTL does not hold the PR")
	}
}

// Any contributor's relay with the scanner grant is handed hive-authored
// rework, whoever opened the PR, even with contribute.rework_takeover off
// (there is no author relay to keep it for). The hand-out makes the fixer
// yield and refuses a lane worker.
func TestHiveAuthoredReworkRelayOfAnyContributorIsHandedIt(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	off := false
	s.deps.Config.Contribute.ReworkTakeover = &off
	relay := laneReworkScanner(hub, laneReworkOther)
	msg, filtered := hub.selectLaneReworkTask(relay, laneReworkLate)
	if msg == nil || msg.Type != "task_assign" || msg.Kind != taskKindFixPR {
		t.Fatalf("relay got %+v (filtered %v), want a fix-pr task", msg, filtered)
	}
	if msg.Number < hiveReworkConflict || msg.Number > hiveReworkChanges {
		t.Fatalf("relay was handed #%d, want one of the hive-authored rows (takeover is off, so the owner-authored rows stay with their authors)", msg.Number)
	}
	if d := oneFixerDispatchesFor(hub, msg.Number); d != 1 {
		t.Fatalf("#%d has %d dispatches, want exactly 1", msg.Number, d)
	}
	if _, held := s.ReviewFixerHeld(oneFixerRepo, msg.Number); !held {
		t.Fatalf("the planner is not told a relay holds #%d", msg.Number)
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, msg.Number); code != http.StatusConflict || body["status"] != "held" {
		t.Fatalf("lane claim on the relay's PR = %d %v, want 409 held", code, body)
	}
}

// Restart. Claims are stored: after a hive restart the planner still reads a
// lane worker's claim (the ledger), the fixer's own pending fix (the dispatch
// state file) and a relay's hand-out (the stage record), although the fix
// queue's dispatch is gone from memory.
func TestHiveAuthoredReworkExclusivitySurvivesRestart(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	ledger := t.TempDir() + "/lane-claims.json"
	s.clankerLaneClaims().setLedgerPath(ledger)

	// A lane worker holds one PR, a relay another.
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkChanges); code != http.StatusOK {
		t.Fatalf("lane claim = %d %v", code, body)
	}
	s.laneSnapshots().invalidate()
	now := time.Now()
	msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), now)
	if msg == nil {
		t.Fatalf("relay got nothing (filtered %v)", filtered)
	}
	relayPR := msg.Number

	// The restart: a new claim store over the same ledger, and a new hub with
	// an empty fix queue over the same stage store.
	fresh := newClankerLaneClaimStore()
	fresh.ttlSource = s.clankerLaneClaims().ttlSource
	fresh.setLedgerPath(ledger)
	s.clankerLaneStore = fresh
	restarted := NewContributeWSHub(s.logger, s)
	t.Cleanup(restarted.Close)
	restarted.stageStore = s.stageStore
	s.contributeHub = restarted
	if d := oneFixerDispatchesFor(restarted, relayPR); d != 0 {
		t.Fatalf("the restarted fix queue still carries %d dispatches", d)
	}

	if holder, held := s.ReviewFixerHeld(oneFixerRepo, hiveReworkChanges); !held || holder != oneFixerFarm+"#"+oneFixerWorker {
		t.Fatalf("after the restart the lane claim reads %q, %v; want the worker from the ledger", holder, held)
	}
	holder, held := s.ReviewFixerHeld(oneFixerRepo, relayPR)
	if !held || holder != laneReworkOther {
		t.Fatalf("after the restart the relay's PR reads %q, %v; want the relay the earlier hub handed it to", holder, held)
	}
	// Past the relays' window to come back, the booked hand-out still holds it.
	restarted.leaseMu.Lock()
	restarted.leasesLoadedAt = now.Add(-leaseHandoverWindow)
	restarted.leaseMu.Unlock()
	holder, held = s.ReviewFixerHeld(oneFixerRepo, relayPR)
	if !held || holder != reviewFixerHeldHandout {
		t.Fatalf("after the window the relay's PR reads %q, %v; want the booked hand-out to hold it", holder, held)
	}
	// The booked hand-out holds only for contribute.rework_requeue_interval.
	key := stagelabels.Key(oneFixerRepo, relayPR)
	rec, _ := s.stageStore.Get(key)
	rq := rec.ReworkRequeue
	rq.At = now.Add(-restarted.reworkRequeueInterval() - time.Minute)
	s.stageStore.SetReworkRequeue(key, rq)
	if holder, held := s.ReviewFixerHeld(oneFixerRepo, relayPR); held {
		t.Fatalf("a hand-out older than the requeue interval still holds the PR for %q", holder)
	}
	// And the fixer's own side is a file a fresh process reads the same way.
	residentFixerTestState(t, review.PendingFix{Repo: oneFixerRepo, Number: hiveReworkRedCheck, HeadSHA: hiveReworkHead(hiveReworkRedCheck), Agent: "scanner", Attempts: 1, Dispatched: time.Now().Add(-time.Minute)})
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkRedCheck); code != http.StatusConflict || body["status"] != "held" {
		t.Fatalf("after the restart a claim on the fixer's PR = %d %v, want 409 held", code, body)
	}
}

// A branch the worker's credential cannot push is not handed over, and the
// reason is visible on both paths: a relay's idle answer counts it, a lane
// claim is refused with the reason, and the caller's next listing withholds
// the row instead of offering it again.
func TestHiveAuthoredReworkCannotPushIsNotOfferedAndSaysWhy(t *testing.T) {
	s, hub := hiveReworkTestServer(t, func(login string) bool { return login != oneFixerFarm && login != laneReworkOther })

	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", oneFixerFarm,
		map[string]any{"role": "scanner", "repo": oneFixerRepo, "number": hiveReworkRedCheck, "instance": oneFixerWorker})
	body := rec.Body.String()
	if rec.Code == http.StatusOK || !strings.Contains(body, "not_in_lane") || !strings.Contains(body, filterReworkCannotPush) || !strings.Contains(body, "cannot push") {
		t.Fatalf("claim by a login that cannot push = %d %s, want not_in_lane naming %s", rec.Code, body, filterReworkCannotPush)
	}
	if _, held := s.clankerLaneClaims().liveClaim("scanner", oneFixerRepo, hiveReworkRedCheck); held {
		t.Fatal("a refused claim was written to the ledger")
	}
	// The listing for that caller: a row the push-access cache knows as
	// denied is withheld, with the reason; an uncached row stays offered.
	hub.rememberFixPushFacts(fixqueue.Key(oneFixerRepo, hiveReworkRedCheck), fixPushFactsEntry{
		author: hiveReworkBot, headRepo: oneFixerRepo, headOwner: "hivecommons", headSHA: hiveReworkHead(hiveReworkRedCheck), at: time.Now(),
	})
	hub.fixPushLevelsMu.Lock()
	if hub.fixPushLevels == nil {
		hub.fixPushLevels = map[string]fixPushLevelEntry{}
	}
	hub.fixPushLevels[strings.ToLower(oneFixerRepo)+"\x00"+strings.ToLower(oneFixerFarm)] = fixPushLevelEntry{canPush: false, level: "read", at: time.Now()}
	hub.fixPushLevelsMu.Unlock()
	s.laneSnapshots().invalidate()
	lane, _, _ := s.clankerUnclaimedLane(context.Background(), "scanner")
	kept, withheld := s.withoutUnpushableHiveRework(oneFixerFarm, lane, nil)
	for _, it := range kept {
		if it.Number == hiveReworkRedCheck {
			t.Fatalf("#%d is still offered to a caller known not to be able to push it", hiveReworkRedCheck)
		}
	}
	if len(withheld) != 1 || withheld[0].Number != hiveReworkRedCheck || withheld[0].Filtered != filterReworkCannotPush || withheld[0].Detail != hiveReworkWithheldCannotPush {
		t.Fatalf("withheld = %+v, want #%d withheld as %s with the reason", withheld, hiveReworkRedCheck, filterReworkCannotPush)
	}
	if again, w := s.withoutUnpushableHiveRework(laneReworkAuthor, lane, nil); len(again) != len(lane) || len(w) != 0 {
		t.Fatalf("another caller's page lost rows (%d of %d, withheld %d)", len(again), len(lane), len(w))
	}

	// The relay path: same credential question, answered in the idle reason.
	hub.fixPushAccessHook = func(login, _ string, _ int) fixAccess {
		if login == laneReworkOther {
			return fixAccessDenied
		}
		return fixAccessAllowed
	}
	msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate)
	if msg != nil {
		t.Fatalf("a relay that cannot push was handed #%d", msg.Number)
	}
	if filtered[filterReworkCannotPush] == 0 {
		t.Fatalf("filtered = %v, want %s to name the rows it could not push", filtered, filterReworkCannotPush)
	}
}

// Order: priority first, then rework with a defect of its own, then base-only
// rework; the base-only rule is a setting.
func TestHiveAuthoredReworkOrderPriorityThenDefectThenBaseOnly(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	position := func(order []int) map[int]int {
		at := map[int]int{}
		for i, n := range order {
			at[n] = i
		}
		return at
	}
	_, _, order := hiveReworkLane(t, s)
	at := position(order)
	// #26001 is the OLDEST of the hive-authored rows and conflicting only:
	// by age alone it would lead them, and it must come after both rows
	// that have a defect of their own.
	if at[hiveReworkConflict] < at[hiveReworkRedCheck] || at[hiveReworkConflict] < at[hiveReworkChanges] {
		t.Fatalf("order %v: base-only #%d is ahead of rework with a real defect", order, hiveReworkConflict)
	}
	// Priority first, everywhere: a high-priority label puts the same
	// base-only row ahead of ordinary rework (the shared classifier of
	// hivecommons/hive#26224 arranges the lane, not an order of this change).
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{Labels: []string{"needs-rebase"}}
	if !s.priorityClassifier().Active() {
		t.Fatal("the priority classifier is not active with a labels rule")
	}
	_, _, order = hiveReworkLane(t, s)
	at = position(order)
	if at[hiveReworkConflict] > at[hiveReworkRedCheck] || at[hiveReworkConflict] > at[hiveReworkChanges] {
		t.Fatalf("order %v: a priority item (#%d) is behind ordinary rework", order, hiveReworkConflict)
	}
	s.deps.Config.Hub.PriorityItems = nil

	// The setting off: age decides again, and the oldest row leads.
	off := false
	s.deps.Config.Contribute.ReworkBaseOnlyLast = &off
	items, _, order := hiveReworkLane(t, s)
	at = position(order)
	if items[hiveReworkConflict].BaseOnly {
		t.Fatal("base_only is still marked with contribute.rework_base_only_last off")
	}
	if at[hiveReworkConflict] > at[hiveReworkRedCheck] || at[hiveReworkConflict] > at[hiveReworkChanges] {
		t.Fatalf("order %v with the setting off: the oldest row #%d must lead by age", order, hiveReworkConflict)
	}
}

// The shared comparator itself: base-only loses only inside one priority
// class, never against it.
func TestUnclaimedLessBaseOnlyIsTheLastKeyBeforeAge(t *testing.T) {
	defect := unclaimedRank{PriorityTier: prPriorityTier, AgeMinutes: 10}
	baseOnly := unclaimedRank{PriorityTier: prPriorityTier, AgeMinutes: 900, BaseOnly: true}
	if !unclaimedLess(defect, baseOnly) || unclaimedLess(baseOnly, defect) {
		t.Fatal("a younger row with a real defect must be offered before an older base-only row")
	}
	higher := baseOnly
	higher.PriorityTier = 0
	if !unclaimedLess(higher, defect) {
		t.Fatal("a higher priority tier must win over the base-only key")
	}
	endUser := baseOnly
	endUser.EndUser = true
	if !unclaimedLess(endUser, defect) {
		t.Fatal("an end-user item must win over the base-only key")
	}
	older := baseOnly
	older.AgeMinutes = 1000
	if !unclaimedLess(older, baseOnly) {
		t.Fatal("two base-only rows are ordered oldest first")
	}
}

// The merge-train hook (hivecommons/hive#26263): when it withholds a row,
// the lane reports the row as withheld with the hook's words and both paths
// leave it alone.
func TestHiveAuthoredReworkTrainHookWithholds(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	orig := reworkTrainWithhold
	t.Cleanup(func() { reworkTrainWithhold = orig })
	const words = "waiting behind the front of its merge train: only the front gets a new head"
	reworkTrainWithhold = func(it StageTrackerItem, d reworkDefects) string {
		if it.Number == hiveReworkConflict && d.baseOnly() {
			return words
		}
		return ""
	}
	items, withheld, _ := hiveReworkLane(t, s)
	if _, ok := items[hiveReworkConflict]; ok {
		t.Fatalf("#%d is offered although the train hook withholds it", hiveReworkConflict)
	}
	if w, ok := withheld[hiveReworkConflict]; !ok || w.Reason != withheldReasonInFlight || w.Detail != words {
		t.Fatalf("withheld[#%d] = %+v (found %v), want the hook's words", hiveReworkConflict, w, ok)
	}
	if _, ok := items[hiveReworkRedCheck]; !ok {
		t.Fatalf("#%d left the lane: the hook withheld only the base-only row", hiveReworkRedCheck)
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkConflict); code == http.StatusOK {
		t.Fatalf("a row the train hook withholds was claimable: %v", body)
	}
	for i := 0; i < 3; i++ {
		msg, _ := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate)
		if msg != nil && msg.Number == hiveReworkConflict {
			t.Fatalf("a relay was handed #%d although the train hook withholds it", hiveReworkConflict)
		}
	}
}

// What the row asks a worker to repair, read from the tracker row.
func TestStageTrackerReworkDefects(t *testing.T) {
	head := "abc"
	cases := []struct {
		name string
		it   StageTrackerItem
		want reworkDefects
	}{
		{"conflict by reason", StageTrackerItem{Head: head, Reason: stagelabels.LaneReasonConflicting}, reworkDefects{Conflicting: true}},
		{"conflict by label", StageTrackerItem{Head: head, Labels: []string{"needs-rebase"}}, reworkDefects{Conflicting: true}},
		{"needs-rebase reason", StageTrackerItem{Head: head, Reason: reworkReasonNeedsRebaseLabel}, reworkDefects{Conflicting: true}},
		{"red check by reason", StageTrackerItem{Head: head, Reason: "required-check-failing:build"}, reworkDefects{CheckFailing: true}},
		{"red check on this head", StageTrackerItem{Head: head, CIActivity: &StageTrackerActivity{Head: head, State: "failing"}}, reworkDefects{CheckFailing: true}},
		{"red check on an older head is not an ask", StageTrackerItem{Head: head, CIActivity: &StageTrackerActivity{Head: "old", State: "failing"}}, reworkDefects{}},
		{"changes requested by reason", StageTrackerItem{Head: head, Reason: stagelabels.LaneReasonChangesRequested}, reworkDefects{ChangesRequested: true}},
		{"changes requested on this head", StageTrackerItem{Head: head, ReviewActivity: &StageTrackerActivity{Head: head, State: "changes_requested"}}, reworkDefects{ChangesRequested: true}},
		// hivecommons/hive#26470: a person's change request the stage pass
		// recorded on a commit the PR has since replaced waits on that
		// person's re-review; one on the head is still the author's turn.
		{"human change request recorded on this head", StageTrackerItem{Head: head, ReasonHead: head, Reason: stagelabels.LaneReasonHumanChangesRequested}, reworkDefects{ChangesRequested: true}},
		{"human change request recorded on an older head is not an ask", StageTrackerItem{Head: head, ReasonHead: "old", Reason: stagelabels.LaneReasonHumanChangesRequested}, reworkDefects{}},
		{"re-review requested is not an ask", StageTrackerItem{Head: head, ReasonHead: head, Reason: "re-review-requested:maint"}, reworkDefects{}},
		{"older-head change request with a red check on this head", StageTrackerItem{Head: head, ReasonHead: "old", Reason: stagelabels.LaneReasonHumanChangesRequested, CIActivity: &StageTrackerActivity{Head: head, State: "failing"}}, reworkDefects{CheckFailing: true}},
		{"conflict and a red check", StageTrackerItem{Head: head, Labels: []string{"needs-rebase"}, Reason: "check-failing:unit"}, reworkDefects{Conflicting: true, CheckFailing: true}},
		{"nothing a push repairs", StageTrackerItem{Head: head, Reason: "awaiting-review"}, reworkDefects{}},
	}
	for _, tc := range cases {
		got := stageTrackerReworkDefects(tc.it)
		if got != tc.want {
			t.Errorf("%s: defects = %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if !(reworkDefects{Conflicting: true}).baseOnly() || (reworkDefects{Conflicting: true, CheckFailing: true}).baseOnly() || (reworkDefects{CheckFailing: true}).baseOnly() {
		t.Fatal("base-only is a conflict with no failing check and no changes requested")
	}
}

// The hive verdict's holds: the fixer on the head, the hive's rebase loop, a
// maintainer's rebase-then-merge, a deferred head and a person's gate each
// keep the row from workers, by name where it is lane work.
func TestHiveAuthoredReworkLaneVerdictHolds(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	base := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 27000, Author: hiveReworkBot, AuthorKind: authorKindHive,
		Head: "abc", Stage: stagelabels.Fixing.Number(), Reason: "check-failing:unit"}
	verdict := func(mutate func(*StageTrackerItem)) authorOwnedLaneVerdict {
		it := base
		mutate(&it)
		return s.authorOwnedReworkLaneVerdict(it, "scanner", s.stageTrackerPresence(), s.clankerLaneClaims())
	}
	if v := verdict(func(*StageTrackerItem) {}); !v.admitted {
		t.Fatalf("the plain row is not admitted: %+v", v)
	}
	since := time.Now().Add(-time.Minute)
	for name, tc := range map[string]struct {
		mutate func(*StageTrackerItem)
		detail string
	}{
		"fixer kick on the head": {func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "scanner", Kind: remediationKindKick, Source: "fix-dispatch", Since: &since}
		}, hiveReworkHeldResidentFixer + " (agent scanner)"},
		"working agent on the PR": {func(it *StageTrackerItem) {
			it.Remediation = &StageTrackerRemediation{Actor: "scanner", Kind: remediationKindKick, Source: "agent-now", Since: &since}
		}, hiveReworkHeldResidentFixer + " (agent scanner)"},
		"rebase handed to the fixer":  {func(it *StageTrackerItem) { it.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true} }, hiveReworkHeldRebaseLoop},
		"rebase only queued is not a": {func(it *StageTrackerItem) { it.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2} }, "admitted"},
		"rebase-then-merge armed":     {func(it *StageTrackerItem) { it.RebaseMerge = &StageTrackerRebaseMerge{State: "rebasing"} }, hiveReworkHeldRebaseMerge},
		"deferred to an incident":     {func(it *StageTrackerItem) { it.Deferral = &StageTrackerDeferral{Head: "abc"} }, hiveReworkHeldDeferred},
		"operator hold on the row":    {func(it *StageTrackerItem) { it.Modifiers = []string{modHold} }, ""},
		"checks still running":        {func(it *StageTrackerItem) { it.CIActivity = &StageTrackerActivity{Head: "abc", State: "running"} }, stageTrackerAdoptHeldCI},
		"exhausted rebase is not a":   {func(it *StageTrackerItem) { it.Rebase = &StageTrackerRebase{Attempt: 2, Max: 2, Exhausted: true} }, "admitted"},
	} {
		v := verdict(tc.mutate)
		if tc.detail == "admitted" {
			if !v.admitted {
				t.Errorf("%s: %+v, want admitted", name, v)
			}
			continue
		}
		if v.admitted || v.withheldReason != withheldReasonInFlight || (tc.detail != "" && v.detail != tc.detail) {
			t.Errorf("%s: verdict %+v, want withheld in_flight with %q", name, v, tc.detail)
		}
	}
	// A claim-ledger kick record is history, not a holder.
	if v := verdict(func(it *StageTrackerItem) {
		it.Remediation = &StageTrackerRemediation{Actor: "scanner", Kind: remediationKindKick, Source: claimantSourceKickHistory, Since: &since}
	}); !v.admitted {
		t.Errorf("a kick-history record withheld the row: %+v", v)
	}
	// hivecommons/hive#26470: the head moved past a person's change request
	// and its checks are green, so the row waits on that person's re-review
	// and the lane does not offer it; a request on the head still is.
	if v := verdict(func(it *StageTrackerItem) {
		it.Reason, it.ReasonHead = stagelabels.LaneReasonHumanChangesRequested, "old"
		it.CIActivity = &StageTrackerActivity{Head: "abc", State: "passing"}
	}); !v.skip {
		t.Errorf("a change request on an older head with a green head: verdict %+v, want skip", v)
	}
	if v := verdict(func(it *StageTrackerItem) {
		it.Reason, it.ReasonHead = stageengineprstage.ReReviewRequestedReason([]string{"maint"}), "abc"
		it.CIActivity = &StageTrackerActivity{Head: "abc", State: "passing"}
	}); !v.skip {
		t.Errorf("a re-review-requested row: verdict %+v, want skip", v)
	}
	if v := verdict(func(it *StageTrackerItem) {
		it.Reason, it.ReasonHead = stagelabels.LaneReasonHumanChangesRequested, "abc"
		it.CIActivity = &StageTrackerActivity{Head: "abc", State: "passing"}
	}); !v.admitted {
		t.Errorf("a change request on the head: verdict %+v, want admitted", v)
	}
	// A person's gate is not lane work at all.
	for _, m := range []string{modNeedsHuman, modNeedsDecision, modBlocked, modDraft} {
		if v := verdict(func(it *StageTrackerItem) { it.Modifiers = []string{m} }); !v.skip {
			t.Errorf("modifier %q: verdict %+v, want skip", m, v)
		}
	}
	// 071 needs-author is not a stage the lane carries for the hive's PRs.
	if v := verdict(func(it *StageTrackerItem) { it.Stage = stagelabels.NeedsAuthor.Number() }); v.admitted {
		t.Errorf("a 071 row was admitted: %+v", v)
	}
}

// Visibility: the row and the roster name the worker holding a hive-authored
// PR, by the live-holder rule every 070/072 row follows.
func TestHiveAuthoredReworkRowNamesTheWorker(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if h := s.stageTrackerLiveHolderOn(oneFixerRepo, hiveReworkRedCheck, status); h != nil {
		t.Fatalf("an unclaimed hive-authored PR names a holder: %+v", h)
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, hiveReworkRedCheck); code != http.StatusOK {
		t.Fatalf("lane claim = %d %v", code, body)
	}
	h := s.stageTrackerLiveHolderOn(oneFixerRepo, hiveReworkRedCheck, status)
	if h == nil || h.Login != oneFixerFarm || h.Instance != oneFixerWorker || h.Role != "scanner" || h.Source != stageTrackerLiveHolderClaimSource {
		t.Fatalf("live holder = %+v, want the lane worker by login, role and instance", h)
	}
	items := []StageTrackerItem{{Kind: "pr", Repo: oneFixerRepo, Number: hiveReworkRedCheck, Author: hiveReworkBot, AuthorKind: authorKindHive,
		Head: hiveReworkHead(hiveReworkRedCheck), Stage: stagelabels.Fixing.Number(), Caption: "Waiting for the fixer"}}
	s.stageTrackerApplyLiveHolderPresentation(items, status, time.Now())
	if items[0].LiveHolder == nil || items[0].Actor != oneFixerFarm || items[0].Caption != stageTrackerRemediatingWord {
		t.Fatalf("row = holder %+v actor %q caption %q, want the worker named as remediating", items[0].LiveHolder, items[0].Actor, items[0].Caption)
	}
	// The lane page names the same holder on the row.
	rows, _, _ := hiveReworkLane(t, s)
	if got := rows[hiveReworkRedCheck].ClaimedBy; got != oneFixerFarm+"#"+oneFixerWorker {
		t.Fatalf("lane row claimed_by = %q, want the worker", got)
	}
}

// hivecommons/hive#26470, the farm lane end to end: a hive PR the stage pass
// read as human-changes-requested on a commit its author has since pushed
// past is not offered as rework (the reviewer looks again), while the same
// reason read on the current head still is.
func TestHiveAuthoredReworkStaleHumanChangeRequestWaitsOnReviewer(t *testing.T) {
	for _, tc := range []struct {
		name         string
		activityHead string
		wantOffered  bool
	}{
		{"request read on an older head", "h-older", false},
		{"request read on the head", hiveReworkHead(hiveReworkChanges), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := hiveReworkTestServer(t, nil)
			key := stagelabels.Key(oneFixerRepo, hiveReworkChanges)
			s.stageStore.Observe(key, stagelabels.Fixing, stagelabels.LaneReasonHumanChangesRequested)
			s.stageStore.NoteActivity(key, stagelabels.Activity{Head: tc.activityHead, Comments: -1, Reviews: -1})
			hiveReworkRefreshBoard(s)
			items, _, _ := hiveReworkLane(t, s)
			if _, offered := items[hiveReworkChanges]; offered != tc.wantOffered {
				t.Fatalf("#%d offered = %v, want %v", hiveReworkChanges, offered, tc.wantOffered)
			}
		})
	}
}

// hivecommons/hive#26470, the relay lane: an idle relay is not handed a hive
// PR whose human-changes-requested reason the stage pass read on a commit its
// author has since pushed past (the path that queued one stale head three
// times in the incident), while the same reason read on the current head is
// still handed out.
func TestHiveAuthoredReworkStaleHumanChangeRequestNotHandedToRelay(t *testing.T) {
	for _, tc := range []struct {
		name         string
		activityHead string
		wantHanded   bool
	}{
		{"request read on an older head", "h-older", false},
		{"request read on the head", hiveReworkHead(hiveReworkChanges), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := hiveReworkTestServer(t, nil)
			key := stagelabels.Key(oneFixerRepo, hiveReworkChanges)
			s.stageStore.Observe(key, stagelabels.Fixing, stagelabels.LaneReasonHumanChangesRequested)
			s.stageStore.NoteActivity(key, stagelabels.Activity{Head: tc.activityHead, Comments: -1, Reviews: -1})
			hiveReworkRefreshBoard(s)
			// Every other offered row is claimed away, so the change-request
			// row is the only one the relay could be handed.
			for i, n := range []int{hiveReworkConflict, hiveReworkRedCheck, oneFixerPR, oneFixerOther} {
				if code, body := oneFixerLaneClaim(t, s, fmt.Sprintf("farm-w%d", i+2), n); code != http.StatusOK {
					t.Fatalf("claim #%d = %d %v", n, code, body)
				}
			}
			s.laneSnapshots().invalidate()
			msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate)
			handed := msg != nil && msg.Number == hiveReworkChanges
			if handed != tc.wantHanded {
				t.Fatalf("relay got %+v (filtered %v); handed #%d = %v, want %v", msg, filtered, hiveReworkChanges, handed, tc.wantHanded)
			}
			if !tc.wantHanded {
				if msg != nil {
					t.Fatalf("relay was handed #%d, want nothing", msg.Number)
				}
				if d := oneFixerDispatchesFor(hub, hiveReworkChanges); d != 0 || oneFixerQueued(hub, hiveReworkChanges) {
					t.Fatalf("the stale-request #%d reached the fix queue (dispatches %d)", hiveReworkChanges, d)
				}
			}
		})
	}
}

// hivecommons/hive#26533 (hivecommons/quorum#333, 2026-12-23): a
// hive-authored PR at 070 whose pushed head went into conflict read
// push.state "pushed" for ten hours, and the lane withheld it as "CI is still
// running on the head". A conflict is not settled by CI or a re-review, so the
// row is rework a free worker should be offered.
func TestHiveAuthoredReworkLaneVerdictOffersAPushedHeadThatConflicts(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	pushedAt := time.Now().Add(-10 * time.Hour)
	base := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 27000, Author: hiveReworkBot, AuthorKind: authorKindHive,
		Head: "abc", Stage: stagelabels.Fixing.Number(), Reason: "label:needs-rebase", Labels: []string{"needs-rebase"},
		Rebase: &StageTrackerRebase{Attempt: 1, Max: 2},
		Push:   &StageTrackerPush{State: pushStatePushed, Login: hiveReworkBot, Sha: "abc", Since: &pushedAt, Next: pushNextCI}}
	verdict := func(mutate func(*StageTrackerItem)) authorOwnedLaneVerdict {
		it := base
		mutate(&it)
		return s.authorOwnedReworkLaneVerdict(it, "scanner", s.stageTrackerPresence(), s.clankerLaneClaims())
	}
	// The incident row: conflicting, pushed ten hours ago, no checks running.
	if v := verdict(func(*StageTrackerItem) {}); !v.admitted {
		t.Fatalf("a pushed head that conflicts with its base was withheld: %+v, want admitted", v)
	}
	// What the lane must keep holding.
	for name, mutate := range map[string]func(*StageTrackerItem){
		"pushed head with a red check and no conflict": func(it *StageTrackerItem) {
			it.Reason, it.Labels, it.Rebase = "check-failing:unit", nil, nil
		},
		"conflicting head whose checks still run": func(it *StageTrackerItem) {
			it.CIActivity = &StageTrackerActivity{Head: "abc", State: "running"}
		},
		"conflicting head with same-head checks running again": func(it *StageTrackerItem) {
			it.Push = &StageTrackerPush{State: pushStateChecking, Sha: "abc", Next: pushNextCI}
		},
	} {
		if v := verdict(mutate); v.admitted || v.withheldReason != withheldReasonInFlight || v.detail != stageTrackerAdoptHeldCI {
			t.Errorf("%s: verdict %+v, want withheld in_flight with %q", name, v, stageTrackerAdoptHeldCI)
		}
	}
}
