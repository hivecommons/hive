package dashboard

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func findingPR() StageTrackerItem {
	return StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: "abc123", BaseRef: "main",
		Stage: stagelabels.ReturnedToContributor.Number(), Reason: stagelabels.LaneReasonConflicting, baseConflict: true, Modifiers: []string{modNeedsRebase}}
}

// hivecommons/crux#222: four workers in an hour reported that they could not
// push, and the row read "PR in progress" the whole time.
func TestOneWorkerReportSendsThePullRequestToNeedsDecision(t *testing.T) {
	for _, tc := range []struct {
		rec  clankerLaneNoWork
		says string
	}{
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeNotWritable}, "A worker could not rebase this: it cannot push to the author's branch. Ask the author to rebase, or adopt it."},
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeSuperseded, SupersededBy: "myorg/repo1#5"}, "could not confirm that all of it is on main"},
		{clankerLaneNoWork{Outcome: clankerLaneOutcomeNoWorkNeeded, Reason: "ask @bob \u2014 done"}, "nothing it could change here: ask bob - done"},
	} {
		t.Run(tc.rec.Outcome, func(t *testing.T) {
			s := stallFallbackServer(t, &stallFallbackGH{})
			simpleMode(s, true)
			it, claims := findingPR(), s.clankerLaneClaims()
			if v := s.simpleReworkLaneVerdict(it, claims); !v.admitted {
				t.Fatalf("before the report = %+v, want on offer", v)
			}
			tc.rec.HeadSHA = it.Head
			if !claims.recordNoWork(it.Repo, it.Number, tc.rec) {
				t.Fatal("not recorded")
			}
			if v := s.simpleReworkLaneVerdict(it, claims); v.admitted || !strings.Contains(v.detail, tc.says) {
				t.Fatalf("after the report = %+v, want withheld saying %q", v, tc.says)
			}
			items := []StageTrackerItem{it}
			s.stageTrackerApplyWorkerFindings(items, time.Now())
			row, _ := stageTrackerResolveRow(items[0])
			if !row.NeedsDecision || !strings.Contains(row.Why, tc.says) || row.Fact != simpleFactStuck || row.stuckOn != simpleFactConflicts || !stageTrackerOffersDecision(items[0].DecisionNeeded) {
				t.Fatalf("row = %+v decision = %+v, want Needs decision with the finding", row, items[0].DecisionNeeded)
			}
			moved := it
			moved.Head = "def456"
			if v := s.simpleReworkLaneVerdict(moved, claims); !v.admitted {
				t.Fatalf("a new head = %+v, want on offer", v)
			}
		})
	}
}

// needs-human alone did not keep a returned pull request off the lanes: the
// guard cleared its count and the head went out for five more turns.
func TestSpentHeadStaysWithTheOwnerUntilTheLabelComesOff(t *testing.T) {
	fake := &stallFallbackGH{}
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	it := findingPR()
	key := stagelabels.Key(it.Repo, it.Number)
	store.Observe(key, stagelabels.ReturnedToContributor, it.Reason)
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: 5, At: time.Now(), PushChecked: true})
	sweep := func() {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, time.Now())
	}
	offered := func() bool { return s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()).admitted }

	sweep()
	sweep() // the listing does not show the label yet
	if got := fake.record(); !slices.Equal(got, []string{"labels", "comment"}) || offered() {
		t.Fatalf("writes = %v offered = %v, want one ask and the head withheld", got, offered())
	}
	it.Labels = []string{"needs-human"}
	sweep()
	if offered() {
		t.Fatal("offered while needs-human is on")
	}
	it.Labels = nil
	sweep()
	if !offered() || len(fake.record()) != 2 {
		t.Fatalf("after the owner took the label off: offered = %v writes = %v", offered(), fake.record())
	}
}

func issueFindingServer(t *testing.T, fake *stallFallbackGH) (*Server, *ContributeWSHub, StageTrackerItem) {
	t.Helper()
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	s.stageStore = stagelabels.NewStore("", nil)
	if s.contributeHub == nil {
		t.Fatal("no contribute hub")
	}
	s.contributeHub.stageStore = s.stageStore
	s.stageStore.Observe(stagelabels.Key("myorg/repo1", 7), stagelabels.Actionable, "")
	return s, s.contributeHub, StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 7, Stage: stagelabels.Actionable.Number()}
}

// hivecommons/quorum#205: sent back at 00:01, parked again at 00:11 on the
// verdict the owner had just answered. Only turns after the decision count.
func TestADecisionStartsTheIssueCountOver(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	const key = "myorg/repo1#7"
	s.UpdateStatus(statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"}))
	now := time.Now()
	old := now.Add(-20 * time.Minute)
	book := func(at time.Time) {
		hub.completedMu.Lock()
		hub.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: at, SuppressHours: 168, NeedsDecision: true, Reason: "who runs the bench"}
		hub.noPRStreaks[key] = noPRStreakRecord{Count: 5, LastAt: at}
		hub.completedMu.Unlock()
		s.stageStore.SetReworkRequeue(stagelabels.Key(it.Repo, it.Number), stagelabels.ReworkRequeue{Count: 5, At: at, PushChecked: true})
	}
	sweep := func() {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
	}
	book(old)
	if !hub.simpleIssueSpent(key, now) {
		t.Fatal("five old turns must count before the decision")
	}
	s.stageStore.NoteDirection(stagelabels.Key(it.Repo, it.Number), now.Add(-10*time.Minute), false)
	if hub.simpleIssueSpent(key, now) {
		t.Fatal("turns from before the decision still count")
	}
	if sweep(); len(fake.record()) != 0 {
		t.Fatalf("parked again: %v", fake.record())
	}
	// One turn after the decision is one turn, not the sixth.
	hub.simpleBookIssueTurn(key, now)
	if hub.simpleIssueSpent(key, now) {
		t.Fatal("one turn after the decision spent the count")
	}
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictIdle, "alice", "")
	hub.completedMu.Lock()
	count := hub.noPRStreaks[key].Count
	hub.completedMu.Unlock()
	if count > 1 {
		t.Fatalf("streak = %d after one new turn, want at most 1", count)
	}
	// The same conclusion after the decision asks again.
	book(now.Add(-5 * time.Minute))
	if sweep(); !slices.Equal(fake.record(), []string{"labels", "comment"}) {
		t.Fatalf("writes = %v, want one ask", fake.record())
	}
}

// Let hive decide on an early-stage issue writes no direction, but the turns
// before it do not count either.
func TestAnEarlyStageMoveStartsTheIssueCountOver(t *testing.T) {
	prevPath := operatorActionsPath
	operatorActionsPath = filepath.Join(t.TempDir(), "actions.json")
	t.Cleanup(func() { operatorActionsPath = prevPath })
	s, hub, it := issueFindingServer(t, &stallFallbackGH{})
	now := time.Now()
	s.stageStore.SetReworkRequeue(stagelabels.Key(it.Repo, it.Number), stagelabels.ReworkRequeue{Count: 5, At: now.Add(-20 * time.Minute), PushChecked: true})
	s.operatorActions().Record(it.Repo, it.Number, OperatorAction{Action: operatorActionLetHiveDecide, Rule: "hive-policy", Outcome: operatorActionOutcomeApplied, At: now.Add(-10 * time.Minute)})
	if !hub.simpleIssueSpent("myorg/repo1#7", now) {
		t.Fatal("a decision that moved nothing must not clear the count")
	}
	s.operatorActions().Record(it.Repo, it.Number, OperatorAction{Action: operatorActionLetHiveDecide, Rule: delegatedecision.RuleStaleClaim, Outcome: operatorActionOutcomeApplied, At: now.Add(-5 * time.Minute)})
	if hub.simpleIssueSpent("myorg/repo1#7", now) {
		t.Fatal("turns from before the claim was released still count")
	}
}

// A worker's sentence cannot put a link into the hive's comment.
func TestWorkerFindingTextDropsLinks(t *testing.T) {
	for raw, want := range map[string]string{
		"see [the fix](https://example.com/x) by @dana.":         "see the fix by dana",
		"see https://example.com/x and <http://example.com> now": "see (link removed) and (link removed) now",
		"[https://example.com](https://example.com) has it":      "(link removed) has it",
		"www.example.com says so":                                "(link removed) says so",
	} {
		if got := workerFindingText(raw); got != want {
			t.Errorf("%q: got %q, want %q", raw, got, want)
		}
	}
}

// hivecommons/crux#209: "nothing left to ship here", and the issue went back on
// offer.
func TestNothingLeftOnAnIssueAsksToCloseIt(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	const key = "myorg/repo1#7"
	hub.markTaskCompletedVerdict(it.Repo, it.Number, "", completionVerdictNoWorkNeeded, "alice", "all of it merged")
	if !hub.isTaskInFailureCooldownKey(key) {
		t.Fatal("still on offer after the worker's report")
	}
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, time.Now())
	row, _ := stageTrackerResolveRow(items[0])
	d := items[0].DecisionNeeded
	if !row.NeedsDecision || !strings.Contains(row.Why, "nothing left to do here: all of it merged") || d == nil || d.Options[0].Action != decisionActionCloseIssue {
		t.Fatalf("row = %+v decision = %+v, want the worker's sentence and Close first", row, d)
	}
	sweep := func(at time.Time) {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, at)
	}
	if sweep(time.Now()); len(fake.record()) != 0 {
		t.Fatalf("asked while the hive still checks the evidence: %v", fake.record())
	}
	later := time.Now().Add(2 * verdictSettleTimeout)
	if sweep(later); !slices.Equal(fake.record(), []string{"labels", "comment"}) {
		t.Fatalf("writes = %v, want one ask", fake.record())
	}
	it.Labels = []string{"needs-human"}
	sweep(later)
	if _, ok := hub.simpleIssueFinding(key, later); !ok {
		t.Fatal("the row lost the worker's sentence while the owner is asked")
	}
	it.Labels = nil
	sweep(later)
	if hub.simpleIssueSpent(key, later) || len(fake.record()) != 2 {
		t.Fatalf("after the label came off: spent = %v writes = %v", hub.simpleIssueSpent(key, later), fake.record())
	}
}

// A lane worker's report on an issue reaches the ledger a relay's does.
func TestLaneReleaseOnAnIssueIsBooked(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo", map[string]any{"number": float64(1), "title": "x"}))
	simpleMode(s, true)
	if got := s.recordLaneIssueOutcome("acme/repo", clankerRoleClaimRequest{Number: 1, Outcome: "completed"}, "bob#1"); got != nil {
		t.Fatalf("an ordinary release was booked: %v", got)
	}
	if got := s.recordLaneIssueOutcome("acme/repo", clankerRoleClaimRequest{Number: 1, Outcome: "blocked", Reason: "needs the owner's tag"}, "bob#1"); got["withheld"] != true {
		t.Fatalf("answer = %v", got)
	}
	rec, ok := s.contributeHub.simpleIssueFinding("acme/repo#1", time.Now())
	if !ok || !rec.Blocked || rec.Reporter != "bob" || !strings.Contains(rec.issueFinding(), "blocked: needs the owner's tag") {
		t.Fatalf("record = %+v ok = %v", rec, ok)
	}
}

// The flow panel's "parked after workers disconnected" number counts the
// loop guard's own parks (simpleKeepUnmoved). Asking moves an issue to 045,
// where a row that is not partly done carries no sentence, so the park is
// marked on the row whatever stage it stands in; a worker's own standing
// conclusion is a question, not a park, and must not carry it
// (hivecommons/hive#28745).
func TestTheRowsCarryingTheLoopGuardPark(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	const key = "myorg/repo1#7"
	now := time.Now()
	parked := it
	parked.Stage = stagelabels.IssueNeedsDecision.Number()
	hub.completedMu.Lock()
	hub.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: now.Add(-time.Hour), NeedsDecision: true, Unmoved: true,
		ParkedAt: now.Add(-time.Hour), Reason: "3 workers in a row could not finish this."}
	hub.completedMu.Unlock()
	items := []StageTrackerItem{parked}
	s.stageTrackerApplyWorkerFindings(items, now)
	if !items[0].workerUnmoved {
		t.Fatal("a row the loop guard parked does not carry the park")
	}
	if items[0].workerFinding != "" {
		t.Fatalf("row = %+v, want no sentence on a row that is not partly done", items[0])
	}
	asked := it
	hub.completedMu.Lock()
	hub.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: now.Add(-time.Hour), NeedsDecision: true, Reason: "which of the two endpoints should go?"}
	hub.completedMu.Unlock()
	items = []StageTrackerItem{asked}
	s.stageTrackerApplyWorkerFindings(items, now)
	if items[0].workerUnmoved {
		t.Fatal("a worker's own standing conclusion carried the loop guard's park")
	}
	if items[0].workerFinding == "" {
		t.Fatal("the worker's conclusion lost its sentence")
	}
}

func TestPartialHoldEndsOnlyWithoutALiveHolder(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo"))
	hub := s.contributeHub
	idle, working := func() bool { return false }, func() bool { return true }
	if hub.simpleEndsPartialHold(claimHoldPartiallyAddressed, idle) {
		t.Fatal("detailed mode must keep the claim")
	}
	simpleMode(s, true)
	if !hub.simpleEndsPartialHold(claimHoldPartiallyAddressed, idle) || hub.simpleEndsPartialHold(claimHoldPartiallyAddressed, working) || hub.simpleEndsPartialHold(claimHoldPRNotMerged, idle) {
		t.Fatal("only a partial hold with nobody working ends")
	}
}

func TestVerifiedSupersededFindingSaysSo(t *testing.T) {
	var rec clankerLaneNoWork
	rec.Outcome, rec.SupersededBy = clankerLaneOutcomeSuperseded, "#5"
	rec.noteSuperseded(ghpkg.FixerSupersededClaim{Action: ghpkg.FixerSupersededActionParked, Verified: true}, time.Now())
	if got := rec.finding(true, "main"); !strings.Contains(got, "found all of it on main") || rec.ParkedAt.IsZero() {
		t.Fatalf("finding = %q parked = %v", got, rec.ParkedAt)
	}
}

// hivecommons/forager#335: workers took it and vanished, one after another.
func TestVanishedWorkersCountAsTurns(t *testing.T) {
	_, hub, _ := issueFindingServer(t, &stallFallbackGH{})
	const key = "myorg/repo1#7"
	hub.server.UpdateStatus(statusWith("myorg/repo1", map[string]any{"number": float64(7), "title": "x"}))
	now := time.Now()
	for range config.SimpleWorkflowMaxIssueTurns {
		if hub.simpleIssueSpent(key, now) {
			t.Fatal("spent too early")
		}
		hub.simpleBookVanishedTurn(key, now)
	}
	if !hub.simpleIssueSpent(key, now) {
		t.Fatal("two vanished workers must send the issue to Needs decision")
	}
}

// A released claim must not come back from an older reading of the hive's own
// claim comment (hivecommons/hive#26155).
func TestReleasedClaimIsNotReadBackFromTheComment(t *testing.T) {
	s := NewServer(0, covBLogger())
	deps := testDeps(t)
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	deps.IssueClaims = ledger
	s.RegisterAPI(deps)
	issue := ghpkg.Issue{Number: 7, ClaimedBy: "alice", ClaimKind: "contributor", ClaimHive: "here"}
	if got := s.dropEndedOwnClaim("myorg/repo1", issue, "here"); got.ClaimedBy != "" {
		t.Fatalf("own released claim = %+v, want dropped", got)
	}
	if got := s.dropEndedOwnClaim("myorg/repo1", issue, "elsewhere"); got.ClaimedBy != "alice" {
		t.Fatal("another hive's claim was dropped")
	}
	assigned := issue
	assigned.ClaimKind = ""
	if got := s.dropEndedOwnClaim("myorg/repo1", assigned, "here"); got.ClaimedBy != "alice" {
		t.Fatal("an assignee was dropped")
	}
	if _, err := ledger.Claim(claims.Request{Repo: "myorg/repo1", Issue: 7, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	if got := s.dropEndedOwnClaim("myorg/repo1", issue, "here"); got.ClaimedBy != "alice" {
		t.Fatal("a claim the ledger holds was dropped")
	}
}

// A conclusion nobody decided on stands past the ledger's own week, and across
// a restart, in the simple workflow only.
func TestAnIssueConclusionHasNoClock(t *testing.T) {
	s, hub, _ := issueFindingServer(t, &stallFallbackGH{})
	now := time.Now()
	rec := noWorkVerdictRecord{RecordedAt: now.Add(-30 * 24 * time.Hour), Blocked: true, Reason: "needs a key"}
	if hub.verdictLapsed(rec, now) {
		t.Fatal("an undecided conclusion lapsed")
	}
	if rec.WrongBase = true; !hub.verdictLapsed(rec, now) {
		t.Fatal("a routing note must keep its own window")
	}
	rec.WrongBase = false
	if simpleMode(s, false); !hub.verdictLapsed(rec, now) {
		t.Fatal("the detailed workflow keeps the window")
	}
}

func TestWorkerFindingTextHasNoLink(t *testing.T) {
	if got := workerFindingText("see [the fix](https://example.test/x)"); strings.Contains(got, "](") {
		t.Fatalf("a link survived: %q", got)
	}
}
