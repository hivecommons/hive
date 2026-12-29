package dashboard

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	parkedHead = "aebb41cd4f6cb046dd1e4a38243e5c6dd56a21a8"
	movedHead  = "acc9e00d011839ef339ecf2c3ba4ad73b0ce5704"
)

// setListedPR makes pr the only pull request the hive has listed, without
// starting the background passes UpdateStatus starts.
func setListedPR(s *Server, pr ghpkg.PullRequest) {
	status := minimalPayload()
	status.Repos = []FrontendRepo{{Name: "repo1", Full: "myorg/repo1", OpenPrs: []any{FrontendPR{PullRequest: pr}}}}
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
}

// listedHead is myorg/repo1#7 at head with these check conclusions beside the
// red native-queue-policy that needs-human causes.
func listedHead(head, ciStatus string, failing []string, conclusions map[string]string) ghpkg.PullRequest {
	a := &ghpkg.PRCIActivity{Head: head, Source: "test", RequiredKnown: true, RequiredSource: "branch", Required: []string{ghpkg.NativeQueuePolicyCheck},
		Checks: []ghpkg.PRActivityCheck{{Name: ghpkg.NativeQueuePolicyCheck, State: "completed", Conclusion: "failure", Head: head}}}
	for name, conclusion := range conclusions {
		a.Checks = append(a.Checks, ghpkg.PRActivityCheck{Name: name, State: "completed", Conclusion: conclusion, Head: head})
	}
	return ghpkg.PullRequest{Repo: "myorg/repo1", Number: 7, HeadSHA: head, Labels: []string{"needs-human"}, CIStatus: ciStatus,
		FailingChecks: append([]string{ghpkg.NativeQueuePolicyCheck}, failing...), CIActivity: a}
}

type settledPark struct {
	forge *liftForge
	it    StageTrackerItem
	pr    ghpkg.PullRequest
	rec   stagelabels.Record
	// report is a "nothing to change" record standing when the sweep runs.
	report *clankerLaneNoWork
}

// hivecommons/hive#27141: parked at aebb41cd for a cancelled check, green and
// approved at acc9e00d, and still wearing the needs-human the hive added.
func TestSimpleParkIsLiftedWhenItsFindingIsGone(t *testing.T) {
	labeled := func(login, kind string, after time.Duration) map[string]any {
		return map[string]any{"event": "labeled", "created_at": lift305StallAt.Add(after).Format(time.RFC3339),
			"label": map[string]any{"name": "needs-human"}, "actor": map[string]any{"login": login, "type": kind}}
	}
	green := map[string]string{"unit": "success", "semgrep": "success"}
	for _, tc := range []struct {
		name string
		edit func(*settledPark)
		want int
	}{
		{"the head moved and is green", func(*settledPark) {}, 1},
		{"same head, the red check is green now", func(p *settledPark) {
			p.it.Head, p.it.CIActivity.Head, p.pr = parkedHead, parkedHead, listedHead(parkedHead, "failure", nil, green)
			p.report = &clankerLaneNoWork{HeadSHA: parkedHead, Outcome: clankerLaneOutcomeNoWorkNeeded, Asked: true,
				Seen: &clankerLaneHeadSignals{Checks: []string{"failure", "unit"}}}
		}, 1},
		{"same head, the report still stands", func(p *settledPark) {
			p.it.Head, p.it.CIActivity.Head, p.pr = parkedHead, parkedHead, listedHead(parkedHead, "failure", nil, green)
			p.report = &clankerLaneNoWork{HeadSHA: parkedHead, Outcome: clankerLaneOutcomeNoWorkNeeded, Asked: true,
				Seen: &clankerLaneHeadSignals{Checks: []string{"success"}}}
		}, 1},
		{"same head, the report still stands and a person's instruction does too", func(p *settledPark) {
			p.it.Head, p.it.CIActivity.Head, p.pr = parkedHead, parkedHead, listedHead(parkedHead, "failure", nil, green)
			p.report = &clankerLaneNoWork{HeadSHA: parkedHead, Outcome: clankerLaneOutcomeNoWorkNeeded, Asked: true,
				Seen: &clankerLaneHeadSignals{Checks: []string{"success"}}}
			_ = repoItemDecisionChangeRequests().Record(review.HumanChangeRequest{Repo: "myorg/repo1", Number: 7, HeadSHA: parkedHead,
				Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maintainer", Body: "rename it", RecordedAt: lift305StallAt.Add(-time.Hour)})
		}, 0},
		{"same head, a check is red", func(p *settledPark) {
			p.it.Head, p.it.CIActivity.Head = parkedHead, parkedHead
			p.pr = listedHead(parkedHead, "failure", []string{"unit"}, map[string]string{"unit": "failure"})
		}, 0},
		{"same head, the branch conflicts", func(p *settledPark) {
			p.it.Head, p.it.CIActivity.Head, p.pr = parkedHead, parkedHead, listedHead(parkedHead, "failure", nil, green)
			p.pr.MergeableState = "dirty"
		}, 0},
		{"a worker already reported on the new head", func(p *settledPark) {
			p.pr = listedHead(movedHead, "failure", []string{"unit"}, map[string]string{"unit": "failure"})
			p.report = &clankerLaneNoWork{HeadSHA: movedHead, Outcome: clankerLaneOutcomeUnmoved, Asked: true}
		}, 0},
		{"a person labeled needs-human again", func(p *settledPark) {
			p.forge.timeline = []map[string]any{labeled("maintainer", "User", time.Hour)}
		}, 0},
		{"an agent labeled needs-human through the relay", func(p *settledPark) {
			p.forge.timeline = []map[string]any{labeled(lift305App, "Bot", time.Hour)}
		}, 0},
		{"needs-human was never the hive's", func(p *settledPark) { p.rec.StallAction = "" }, 0},
		{"another reason of the stall ledger", func(p *settledPark) { p.rec.StallReason = "ci-in-flight:unit" }, 0},
		// A new head with work left on it is a worker's or the review's, not a
		// person's: the question was about the old one.
		{"a check is red", func(p *settledPark) {
			p.pr = listedHead(movedHead, "failure", []string{"unit"}, map[string]string{"unit": "failure"})
		}, 1},
		{"a check was cancelled", func(p *settledPark) {
			p.pr = listedHead(movedHead, "failure", nil, map[string]string{"unit": "success", "semgrep": "cancelled"})
		}, 1},
		{"CI still runs", func(p *settledPark) { p.pr.CIChecksRunning = true }, 1},
		{"the branch conflicts", func(p *settledPark) { p.pr.MergeableState = "dirty" }, 1},
		{"a reviewer asks for changes", func(p *settledPark) {
			p.pr.Protection = &ghpkg.ProtectionFacts{ChangesRequestedBy: []string{"maintainer"}}
		}, 1},
		{"the hive review asks for changes", func(p *settledPark) {
			p.it.ReviewActivity = &StageTrackerActivity{Head: movedHead, State: "changes_requested"}
		}, 1},
		{"a review perspective asks a person", func(p *settledPark) {
			p.it.ReviewActivity = &StageTrackerActivity{Head: movedHead, Perspectives: []StageTrackerPerspective{{Name: "security", Verdict: "requires_human"}}}
		}, 0},
		{"the review asks a person though every perspective approves", func(p *settledPark) {
			p.it.ReviewActivity = &StageTrackerActivity{Head: movedHead, State: "human_decision", Perspectives: []StageTrackerPerspective{{Name: "security", Verdict: "approve"}}}
		}, 0},
		{"every perspective approves", func(p *settledPark) {
			p.it.ReviewActivity = &StageTrackerActivity{Head: movedHead, State: "approved", Perspectives: []StageTrackerPerspective{{Name: "security", Verdict: "approve"}}}
		}, 1},
		{"a person sent it to a human while the label was on", func(p *settledPark) {
			p.forge.comments = []map[string]any{{"id": 1, "body": ghpkg.ReviewLoopHandOffMarker + "\n## Sent to a human", "user": map[string]any{"login": lift305App, "type": "Bot"}}}
		}, 0},
		{"a supersession question is open", func(p *settledPark) { p.it.Labels = append(p.it.Labels, prstage.SupersessionPendingLabel) }, 0},
		{"the adjudicator handed it off", func(p *settledPark) { p.it.Labels = append(p.it.Labels, "reviewer-handoff") }, 0},
		{"parked for another reason", func(p *settledPark) { p.it.Reason = "sentinel-decision" }, 0},
		{"on hold", func(p *settledPark) { p.it.OnHold = true }, 0},
		// A green head does not answer these two: only a person can.
		{"the report asked whether to close it", func(p *settledPark) { p.rec.StallOutcome = clankerLaneOutcomeSuperseded }, 0},
		{"the report waits on another item", func(p *settledPark) { p.rec.StallOutcome = clankerLaneOutcomeBlocked }, 0},
		// Waiting for red checks to be fixed elsewhere is: with a new commit.
		{"the report waited for a CI fix and the head moved", func(p *settledPark) { p.rec.StallOutcome = simpleParkBlockedOnCI }, 1},
		{"the report waited for a CI fix and the head is the same", func(p *settledPark) {
			p.it.Head, p.it.CIActivity.Head, p.pr = parkedHead, parkedHead, listedHead(parkedHead, "failure", nil, green)
			p.rec.StallOutcome = simpleParkBlockedOnCI
		}, 0},
		{"the park predates the recorded outcome", func(p *settledPark) { p.rec.StallOutcome = "" }, 0},
		// The excuse is for the red the label keeps red, not for any check
		// carrying the name: a passing check of that name is counted like
		// any other check.
		{"the check needs-human keeps red passed on this head", func(p *settledPark) {
			p.pr = listedHead(movedHead, "success", nil, nil)
			p.pr.CIActivity.Checks = []ghpkg.PRActivityCheck{{Name: ghpkg.NativeQueuePolicyCheck, State: "completed", Conclusion: "success", Head: movedHead}}
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := settledPark{forge: &liftForge{}, pr: listedHead(movedHead, "failure", nil, green),
				it: StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: movedHead, Stage: stagelabels.NeedsDecision.Number(),
					Reason: "label:needs-human", Labels: []string{"needs-human", "stage/085-needs-decision"}, Modifiers: []string{modNeedsHuman},
					CIActivity: &StageTrackerActivity{Head: movedHead, State: "unknown"}},
				rec: stagelabels.Record{StallReason: simpleUnmovedReason, StallAction: stagelabels.StallActionNeedsHuman,
					StallOutcome: clankerLaneOutcomeNoWorkNeeded}}
			directionStore(t)
			tc.edit(&p)
			s, _, _ := liftServer(t, p.forge)
			simpleMode(s, true)
			s.stageStore = stagelabels.NewStore("", nil)
			key := stagelabels.Key("myorg/repo1", 7)
			s.stageStore.ObserveHead(key, p.it.Head, stagelabels.NeedsDecision, p.it.Reason)
			s.stageStore.NoteStallFallback(key, p.rec.StallReason, parkedHead, p.rec.StallAction, p.rec.StallOutcome, 5, lift305StallAt)
			setListedPR(s, p.pr)
			if p.report != nil && !s.clankerLaneClaims().recordNoWork("myorg/repo1", 7, *p.report) {
				t.Fatal("setup: record refused")
			}
			for range 2 { // the second sweep must not write again
				s.applyStallFallbackItems(context.Background(), []StageTrackerItem{p.it}, s.stageStore, lift305StallAt.Add(2*time.Hour))
			}
			if got := p.forge.removals(); got != tc.want {
				t.Fatalf("needs-human removals = %d, want %d", got, tc.want)
			}
			if rec, _ := s.stageStore.Get(key); tc.want == 1 && rec.StallAction != stagelabels.StallActionNeedsHumanLifted {
				t.Fatalf("ledger StallAction = %q, want %q", rec.StallAction, stagelabels.StallActionNeedsHumanLifted)
			}
		})
	}
}

// A cancelled check does not make the CI status red, so a re-run that turned it
// green used to leave the report about it standing.
func TestNoWorkRecordLiftsWhenACancelledCheckTurnsGreen(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	cancelled := listedHead(parkedHead, "failure", nil, map[string]string{"semgrep": "cancelled"})
	seen := clankerLaneHeadSignalsOf(cancelled)
	setListedPR(s, cancelled)
	claims := s.clankerLaneClaims()
	if !claims.recordNoWork("myorg/repo1", 7, clankerLaneNoWork{HeadSHA: parkedHead, Outcome: clankerLaneOutcomeNoWorkNeeded, Seen: &seen}) {
		t.Fatal("setup: record refused")
	}
	if _, stands := s.standingNoWork(claims, "myorg/repo1", 7, parkedHead); !stands {
		t.Fatal("nothing changed yet: record stands = false, want true")
	}
	setListedPR(s, listedHead(parkedHead, "failure", nil, map[string]string{"semgrep": "success"}))
	if _, stands := s.standingNoWork(claims, "myorg/repo1", 7, parkedHead); stands {
		t.Fatal("the cancelled check is green now: record stands = true, want false")
	}
}

// needs-human stops the automatic CI re-run, so the owner is asked only after
// the re-run had its time.
func TestSimpleParkWaitsForTheAutomaticCIRerun(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name    string
		rerun   *bool // auto_merge.ci_rerun.enabled; nil is not set
		running bool  // one check is red again while the others still run
		after   time.Duration
		parks   bool
	}{
		{"re-runs on, just reported", &on, false, time.Minute, false},
		{"re-runs on, the re-run is going", &on, true, 30 * time.Minute, false},
		{"re-runs on, an hour later", &on, false, 61 * time.Minute, true},
		// A re-run that is going is not cut off by needs-human: each re-run
		// the head may get has its hour.
		{"re-runs on, still going an hour later", &on, true, 61 * time.Minute, false},
		{"re-runs on, still going when every re-run had its hour", &on, true, 181 * time.Minute, true},
		// Not set, the re-run a worker asked for is on: the owner is not
		// asked, and needs-human is not put on, while it has its time
		// (hivecommons/hive#27632).
		{"setting not set, just reported", nil, false, time.Minute, false},
		{"setting not set, the re-run is going", nil, true, 30 * time.Minute, false},
		{"setting not set, an hour later", nil, false, 61 * time.Minute, true},
		{"re-runs switched off", &off, false, time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &stallFallbackGH{}
			s := stallFallbackServer(t, fake)
			simpleMode(s, true)
			s.deps.Config.AutoMerge.CIRerun.Enabled = tc.rerun
			s.stageStore = stagelabels.NewStore("", nil)
			it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: parkedHead,
				Stage: stagelabels.ReturnedToContributor.Number(), Reason: "check-failing:unit"}
			s.stageStore.ObserveHead(stagelabels.Key(it.Repo, it.Number), it.Head, stagelabels.ReturnedToContributor, it.Reason)
			pr := ghpkg.PullRequest{Repo: it.Repo, Number: it.Number, HeadSHA: it.Head, CIStatus: "failure", FailingChecks: []string{"unit"}}
			setListedPR(s, pr)
			seen := clankerLaneHeadSignalsOf(pr)
			if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded, Seen: &seen}) {
				t.Fatal("setup: record refused")
			}
			pr.CIChecksRunning = tc.running
			setListedPR(s, pr)
			now := time.Now().Add(tc.after)
			items := []StageTrackerItem{it}
			s.stageTrackerApplyWorkerFindings(items, now)
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
			var want []string
			if tc.parks {
				want = []string{"labels", "comment"}
			}
			if got := fake.record(); !slices.Equal(got, want) {
				t.Fatalf("forge writes = %v, want %v", got, want)
			}
			if asks := items[0].DecisionNeeded != nil; asks != tc.parks {
				t.Fatalf("the row asks the owner = %v, want %v", asks, tc.parks)
			}
			if tc.parks {
				// The park records the report's outcome with itself, so the
				// settled lift can tell what a new green head answers.
				rec, _ := s.stageStore.Get(stagelabels.Key(it.Repo, it.Number))
				if rec.StallOutcome != clankerLaneOutcomeNoWorkNeeded {
					t.Fatalf("ledger StallOutcome = %q, want %q", rec.StallOutcome, clankerLaneOutcomeNoWorkNeeded)
				}
			}
		})
	}
}

// The loop guard's park records the outcome it asked about too, so the
// settled lift can tell a green head answers "could not move it". The
// adjudicator's lift over the same ledger entry is covered by
// simple_park_lift_test.go, which this change may not edit.
func TestLoopGuardParkRecordsItsOutcome(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: "401eb890",
		Stage: stagelabels.Fixing.Number(), Reason: "check-failing:unit"}
	key := stagelabels.Key(it.Repo, it.Number)
	store.Observe(key, stagelabels.Fixing, it.Reason)
	parkedAt := time.Now()
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: config.SimpleWorkflowMaxUnmovedTurns, At: parkedAt, PushChecked: true})
	if n := s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, parkedAt); n != 1 {
		t.Fatalf("parked %d items, want 1", n)
	}
	rec, _ := store.Get(key)
	if rec.StallOutcome != clankerLaneOutcomeUnmoved {
		t.Fatalf("ledger outcome = %q, want %q: the loop guard's park records what it asked about", rec.StallOutcome, clankerLaneOutcomeUnmoved)
	}
}

// checksCutOff separates a head it did not read from one it read with nothing
// cut off: newSignal reads exactly that difference.
func TestChecksCutOffSeparatesUnreadFromNone(t *testing.T) {
	read := ghpkg.PullRequest{HeadSHA: parkedHead, CIActivity: &ghpkg.PRCIActivity{Head: parkedHead}}
	if got := checksCutOff(read); got == nil || len(got) != 0 {
		t.Fatalf("checksCutOff on a read head with no checks = %v, want empty", got)
	}
	stale := read
	stale.CIActivity = &ghpkg.PRCIActivity{Head: movedHead}
	if got := checksCutOff(stale); got != nil {
		t.Fatalf("checksCutOff on a head it did not read = %v, want nil", got)
	}
}

// hivecommons/hive#27632: where no re-run is coming the owner is asked at once,
// and the wait grows only once CI really ran again.
func TestSimpleParkAsksAtOnceWhenNoRerunComes(t *testing.T) {
	for reason, over := range map[string]bool{
		"check-failing:unit":                                                    false,
		prstage.StageReasonCIRerunRunning:                                       false,
		prstage.StageReasonCIRerunExhaustedPrefix + "CI":                        true,
		prstage.StageReasonCIRerunCancelledPrefix + "CI":                        true,
		prstage.StageReasonUnauthorizedPrefix + prstage.UnauthorizedStepRerunCI: true,
	} {
		if got := simpleCIRerunOver(reason); got != over {
			t.Errorf("%s: no re-run is coming = %v, want %v", reason, got, over)
		}
	}
	const perHead = 2
	if got := simpleCIRerunWaitFor(false, perHead); got != simpleCIRerunWait {
		t.Errorf("before CI ran again: wait %v, want %v", got, simpleCIRerunWait)
	}
	if got := simpleCIRerunWaitFor(true, perHead); got != (1+perHead)*simpleCIRerunWait {
		t.Errorf("once CI ran again: wait %v, want %v", got, (1+perHead)*simpleCIRerunWait)
	}
	reported := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)
	before, after := reported.Add(-time.Minute), reported.Add(time.Minute)
	head := ghpkg.PullRequest{HeadSHA: parkedHead}
	if simpleCIRerunStarted(head, reported) {
		t.Error("no checks read: CI is said to have run again")
	}
	head.CIActivity = &ghpkg.PRCIActivity{Head: parkedHead, Checks: []ghpkg.PRActivityCheck{{Name: "unit", Since: &before}}}
	if simpleCIRerunStarted(head, reported) {
		t.Error("a check from before the report counts as a re-run")
	}
	head.CIActivity.Checks = append(head.CIActivity.Checks, ghpkg.PRActivityCheck{Name: "unit", Since: &after})
	if !simpleCIRerunStarted(head, reported) {
		t.Error("a check that started after the report is not seen")
	}
	if !simpleCIRerunStarted(ghpkg.PullRequest{HeadSHA: parkedHead, CIChecksRunning: true}, reported) {
		t.Error("running checks are not seen")
	}
}

// Only a "blocked" report on a head with nothing wrong but red checks waited
// for CI (hivecommons/hive#27998).
func TestSimpleParkOutcomeTellsAWaitForCI(t *testing.T) {
	red := clankerLaneHeadSignals{Checks: []string{"failure", "unit"}}
	conflicting, asked := red, red
	conflicting.Conflict, asked.ChangesRequestedBy = true, []string{"ann"}
	for name, tc := range map[string]struct {
		outcome string
		seen    *clankerLaneHeadSignals
		want    string
	}{
		"red":                        {clankerLaneOutcomeBlocked, &red, simpleParkBlockedOnCI},
		"red while others still ran": {clankerLaneOutcomeBlocked, &clankerLaneHeadSignals{FailedSoFar: []string{"unit"}}, simpleParkBlockedOnCI},
		"green":                      {clankerLaneOutcomeBlocked, &clankerLaneHeadSignals{Checks: []string{"success"}}, clankerLaneOutcomeBlocked},
		"red and conflicting":        {clankerLaneOutcomeBlocked, &conflicting, clankerLaneOutcomeBlocked},
		"red and changes requested":  {clankerLaneOutcomeBlocked, &asked, clankerLaneOutcomeBlocked},
		"nothing seen":               {clankerLaneOutcomeBlocked, nil, clankerLaneOutcomeBlocked},
		"another report":             {clankerLaneOutcomeSuperseded, &red, clankerLaneOutcomeSuperseded},
	} {
		if got := simpleParkOutcome(clankerLaneNoWork{Outcome: tc.outcome, Seen: tc.seen}); got != tc.want {
			t.Errorf("%s: outcome %q, want %q", name, got, tc.want)
		}
	}
}
