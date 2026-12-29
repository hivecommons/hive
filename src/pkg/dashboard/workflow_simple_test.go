package dashboard

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The simple workflow (hub.workflow_mode: simple). Every removed hold has one
// case here that shows the item on offer in simple mode and still held in
// detailed mode.

func simpleMode(s *Server, on bool) {
	s.deps.Config.Hub.WorkflowMode = config.WorkflowModeDetailed
	// The guard tests read what the hive does where it does not offer a failing
	// pull request again (simple_takeover_test.go turns that on).
	off := -1
	s.deps.Config.Hub.PRTakeoverLimit = &off
	if on {
		s.deps.Config.Hub.WorkflowMode = config.WorkflowModeSimple
	}
	s.laneSnapshots().invalidate()
}

// simplePR is an owner-authored pull request returned for a red check.
func simplePR(edit func(*StageTrackerItem)) StageTrackerItem {
	it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: oneFixerPR, Head: "aaa", Author: laneReworkAuthor,
		Stage: stagelabels.ReturnedToContributor.Number(), Reason: "check-failing:unit"}
	if edit != nil {
		edit(&it)
	}
	return it
}

func TestSimpleWorkflowOffersPullRequests(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	pushedAt := time.Now().Add(-time.Hour)
	pushed := &StageTrackerPush{State: pushStatePushed, Since: &pushedAt}
	ci := func(state string, failed int) *StageTrackerActivity {
		return &StageTrackerActivity{Head: "aaa", State: state, ChecksTotal: 2, ChecksFailed: failed}
	}
	const offered, notLaneWork = "offered", "not lane work"
	answer := func(it StageTrackerItem) string {
		v := s.authorOwnedReworkLaneVerdict(it, "scanner", s.stageTrackerPresence(), s.clankerLaneClaims())
		switch {
		case v.admitted:
			return offered
		case v.skip:
			return notLaneWork
		}
		return v.withheldReason
	}
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		// detailed "" leaves the detailed answer to that lane's own tests.
		detailed, simple string
	}{
		{"the author's own clanker is online", func(it *StageTrackerItem) { it.Author = "castrojo" }, withheldReasonOwnerWorking, offered},
		{"another contributor's branch in this repository", func(it *StageTrackerItem) { it.Author = "stranger" }, notLaneWork, offered},
		{"needs-author", func(it *StageTrackerItem) { it.Stage = stagelabels.NeedsAuthor.Number() }, notLaneWork, offered},
		{"conflicting while in review", func(it *StageTrackerItem) {
			it.Stage, it.Reason, it.Modifiers = stagelabels.ReviewPending.Number(), "", []string{modNeedsRebase}
		}, notLaneWork, offered},
		{"conflicting with a push on record", func(it *StageTrackerItem) {
			it.Push, it.Reason = pushed, stagelabels.LaneReasonConflicting
		}, "", offered},
		{"pushed head is red", func(it *StageTrackerItem) { it.Push, it.CIActivity = pushed, ci("failing", 1) }, "", offered},
		{"pushed head is green", func(it *StageTrackerItem) { it.Push, it.CIActivity = pushed, ci("passing", 0) }, "", withheldReasonInFlight},
		{"checks still running", func(it *StageTrackerItem) { it.CIActivity = ci("running", 0) }, withheldReasonInFlight, withheldReasonInFlight},
		{"hive pull request labelled blocked", func(it *StageTrackerItem) {
			it.Author, it.AuthorKind, it.Modifiers = hiveReworkBot, authorKindHive, []string{modBlocked}
		}, notLaneWork, offered},
		{"deferred to an incident", func(it *StageTrackerItem) {
			it.Author, it.AuthorKind, it.Deferral = hiveReworkBot, authorKindHive, &StageTrackerDeferral{Head: "aaa"}
		}, withheldReasonInFlight, offered},
		{"a worker holds it", func(it *StageTrackerItem) {
			it.Rework = &StageTrackerRework{State: reworkStateInProgress, Actor: "bob"}
		}, withheldReasonInFlight, withheldReasonInFlight},
		{"on hold", func(it *StageTrackerItem) { it.Modifiers = []string{modHold} }, withheldReasonInFlight, contributorAdmissionReasonHeld},
		{"needs a decision", func(it *StageTrackerItem) { it.Modifiers = []string{modNeedsHuman} }, "", notLaneWork},
		{"sentinel flag", func(it *StageTrackerItem) { it.SentinelAlert = true }, "", notLaneWork},
		{"a stranger's fork", func(it *StageTrackerItem) {
			it.Author, it.FromFork, it.MaintainerCanModify = "stranger", true, true
		}, notLaneWork, withheldReasonInFlight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := simplePR(tc.edit)
			simpleMode(s, false)
			if got := answer(it); tc.detailed != "" && got != tc.detailed {
				t.Errorf("detailed = %q, want %q", got, tc.detailed)
			}
			simpleMode(s, true)
			if got := answer(it); got != tc.simple {
				t.Errorf("simple = %q, want %q", got, tc.simple)
			}
		})
	}
}

// A recorded nothing-to-push or superseded report withholds the head in both
// modes; in simple mode it asks the owner (worker_finding_test.go).
func TestSimpleWorkflowNoWorkReports(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	for outcome, reason := range map[string]string{
		clankerLaneOutcomeNoWorkNeeded: withheldReasonPRNoWorkNeeded,
		clankerLaneOutcomeSuperseded:   withheldReasonPRSuperseded,
	} {
		if !s.clankerLaneClaims().recordNoWork(oneFixerRepo, oneFixerPR, clankerLaneNoWork{HeadSHA: "aaa", Outcome: outcome}) {
			t.Fatal("no record")
		}
		for simple, want := range map[bool]string{false: reason, true: completionVerdictNeedsDecision} {
			simpleMode(s, simple)
			if v := s.authorOwnedReworkLaneVerdict(simplePR(nil), "scanner", s.stageTrackerPresence(), s.clankerLaneClaims()); v.withheldReason != want {
				t.Fatalf("simple=%v %s = %+v, want %s", simple, outcome, v, want)
			}
		}
	}
}

// The relay's hand-out interval, its author-first window, the takeover switch,
// the round-robin and the merge train front wait.
func TestSimpleWorkflowHandOutLimits(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	laneReworkScanner(hub, laneReworkAuthor) // the author's own relay is online
	now := laneReworkEntered.Add(time.Minute)
	justHandedOut := stagelabels.ReworkRequeue{Head: "aaa", Count: 1, At: now, PushChecked: true}
	rec := stagelabels.Record{EnteredAt: laneReworkEntered}

	simpleMode(s, false)
	if got := hub.laneReworkHandoutRefusal(justHandedOut, "aaa", now); got != filterReworkCooldown {
		t.Errorf("detailed hand-out = %q, want %q", got, filterReworkCooldown)
	}
	if !hub.laneReworkAuthorFirst(laneReworkAuthor, rec, now) {
		t.Error("detailed must keep the author's first refusal")
	}
	if _, on := s.rotationConfig(); !on || !s.handoutPolicy().Enabled {
		t.Error("detailed must keep the round-robin and the merge train policy")
	}

	simpleMode(s, true)
	if got := hub.laneReworkHandoutRefusal(justHandedOut, "aaa", now); got != "" {
		t.Errorf("simple hand-out refused: %q", got)
	}
	if hub.laneReworkAuthorFirst(laneReworkAuthor, rec, now) {
		t.Error("simple must not keep rework for its author")
	}
	if _, on := s.rotationConfig(); on || s.handoutPolicy().Enabled {
		t.Error("simple must switch the round-robin and the merge train policy off")
	}
	spent := justHandedOut
	spent.Count = config.SimpleWorkflowMaxUnmovedTurns
	if got := hub.laneReworkHandoutRefusal(spent, "aaa", now); got != filterReworkHandoutsSpent {
		t.Errorf("spent head = %q, want %q", got, filterReworkHandoutsSpent)
	}
	if got := hub.laneReworkHandoutRefusal(spent, "new", now); got != "" {
		t.Errorf("a new commit must start the count over, got %q", got)
	}
}

func TestSimpleWorkflowIssueCooldowns(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo", map[string]any{"number": float64(1), "title": "x"}))
	hub := s.contributeHub
	const key = "acme/repo#1"
	hub.completedMu.Lock()
	hub.completedTasks[key] = time.Now()
	hub.completedTaskCooldown[key] = time.Hour
	hub.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: time.Now(), SuppressHours: 1}
	hub.completedMu.Unlock()
	hub.recordTaskFailureKey(key, false)
	hub.bookReclaimCooldown("alice", key)
	holds := func() []bool {
		return []bool{
			hub.isTaskInCooldownKey(key),
			hub.isSuppressedByNoWorkVerdictKey(key, time.Now().Add(-time.Hour)),
			hub.isTaskInFailureCooldownKey(key),
			hub.inReclaimCooldown("alice", key),
		}
	}
	if got := holds(); slices.Contains(got, false) {
		t.Fatalf("detailed holds (completion, no-work, failure, reclaim) = %v, want all", got)
	}
	simpleMode(s, true)
	if got := holds(); !slices.Equal(got, []bool{false, false, true, false}) {
		t.Fatalf("simple holds (completion, no-work, failure, reclaim) = %v, want only the worker's standing report", got)
	}
	hub.clearNoWorkVerdict("acme/repo", 1)
	if got := holds(); slices.Contains(got, true) {
		t.Fatalf("simple holds (completion, no-work, failure, reclaim) = %v, want none", got)
	}
}

func TestSimpleWorkflowOffersIssuesWithOpenDependencies(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo"))
	for name, candidate := range map[string]contributorAdmissionCandidate{
		"external": {repoFull: "acme/repo", repoName: "repo",
			ref:       worksource.Ref{Repo: "acme/repo", SourceType: "linear", ExternalID: "ENG-2"},
			dependsOn: []ghpkg.IssueDependency{{Key: "acme/repo!ENG-1"}}},
		"github": {repoFull: "acme/repo", repoName: "repo", number: 2,
			dependsOn: []ghpkg.IssueDependency{{Key: "acme/repo#1"}}},
	} {
		simpleMode(s, false)
		if d := s.contributeHub.evaluateContributorNeutralAdmission(nil, candidate); d.admitted {
			t.Errorf("%s: detailed admitted an issue with an open dependency", name)
		}
		simpleMode(s, true)
		if d := s.contributeHub.evaluateContributorNeutralAdmission(nil, candidate); !d.admitted {
			t.Errorf("%s: simple withheld it: %+v", name, d)
		}
	}
}

// A churning issue is a decision for the owner in both modes, and the board
// row carries the control that ends it.
func TestSimpleWorkflowChurnIsADecision(t *testing.T) {
	hub, s := withheldHub(t, nil)
	s.deps.IssueChurn = churnedIssue(601)
	simpleMode(s, true)
	d := hub.evaluateContributorNeutralAdmission(nil, contributorAdmissionCandidate{
		repoFull: "projectbluefin/dakota", repoName: "dakota", number: 601,
	})
	if d.admitted || d.reason != contributorAdmissionReasonIssueChurn {
		t.Fatalf("churn = %+v, want issue_churn", d)
	}
	if got := decisionForIssueChurn(StageTrackerItem{Kind: "issue", issueChurnReason: "2 merged"}, false); got == nil || len(got.Options) == 0 {
		t.Fatal("a churning issue has no decision control")
	}
}

func TestSimpleWorkflowUmbrellaWithoutOpenChildrenIsWork(t *testing.T) {
	s := newQueueServer(t, statusWith("acme/repo"))
	umbrella := map[string]any{"title": "x", "labels": []any{"umbrella"}}
	parent := map[string]any{"title": "x", "labels": []any{"umbrella"}, "children": map[string]any{"total": float64(2), "completed": float64(1)}}
	exclusion := func(issue map[string]any) string {
		reason, _ := s.contributeHub.contributorExclusion("acme/repo", issue)
		return reason
	}
	if got := exclusion(umbrella); got != withheldReasonUmbrella {
		t.Fatalf("detailed = %q, want %q", got, withheldReasonUmbrella)
	}
	simpleMode(s, true)
	if got := exclusion(umbrella); got != "" {
		t.Fatalf("simple = %q, want it on offer", got)
	}
	if got := exclusion(parent); got != withheldReasonUmbrella {
		t.Fatalf("simple with an open child = %q, want %q: its children are the work", got, withheldReasonUmbrella)
	}
}

// A reason that spent its stall budget asks a person in detailed mode and
// changes nothing in simple mode.
func TestSimpleWorkflowDoesNotEscalateStalls(t *testing.T) {
	const reason = "some-unmapped-reason"
	for _, simple := range []bool{false, true} {
		fake := &stallFallbackGH{}
		s := stallFallbackServer(t, fake)
		simpleMode(s, simple)
		store := stagelabels.NewStore("", nil)
		key := stagelabels.Key("myorg/repo1", 7)
		for range 3 {
			store.Observe(key, stagelabels.Fixing, reason)
			store.Observe(key, stagelabels.ReviewPending, reason)
		}
		it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Stage: stagelabels.ReviewPending.Number(), Reason: reason}
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, time.Now())
		if wrote := len(fake.record()) > 0; wrote == simple {
			t.Errorf("simple=%v: forge writes %v", simple, fake.record())
		}
	}
}

// The loop guard: turns that moved nothing send the item to Needs decision
// once, and an item the owner sends back starts over.
func TestSimpleWorkflowParksWhatWorkersCannotMove(t *testing.T) {
	fake := &stallFallbackGH{}
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	key := stagelabels.Key("myorg/repo1", 7)
	store.Observe(key, stagelabels.Fixing, "check-failing:unit")
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: "abc123", Stage: stagelabels.Fixing.Number(), Reason: "check-failing:unit"}
	turns := func(n int) {
		store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "abc123", Count: n, At: time.Now(), PushChecked: true})
	}
	sweep := func() int {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, time.Now())
		return len(fake.record())
	}

	turns(config.SimpleWorkflowMaxUnmovedTurns - 1)
	if n := sweep(); n != 0 {
		t.Fatalf("parked before the cap: %v", fake.record())
	}
	turns(config.SimpleWorkflowMaxUnmovedTurns)
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); v.withheldReason != completionVerdictNeedsDecision {
		t.Fatalf("spent head = %+v, want %s", v, completionVerdictNeedsDecision)
	}
	if sweep(); !slices.Equal(fake.record(), []string{"labels", "comment"}) {
		t.Fatalf("writes = %v, want the needs-human label and one comment", fake.record())
	}
	it.Labels = []string{"needs-human"}
	sweep()
	it.Labels = nil
	sweep()
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); !v.admitted {
		t.Fatalf("sent back = %+v, want it on offer again", v)
	}
	if n := sweep(); n != 2 {
		t.Fatalf("parked twice: %v", fake.record())
	}
}

// A lane claim is one turn, and it is the live claim that keeps the next
// worker off, not a wait after it.
func TestSimpleWorkflowCountsLaneClaims(t *testing.T) {
	s, _ := laneReworkTestServer(t, nil)
	simpleMode(s, true)
	for turn := 1; turn <= config.SimpleWorkflowMaxUnmovedTurns; turn++ {
		code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR)
		if code != http.StatusOK || body["status"] != "claimed" {
			t.Fatalf("turn %d: claim = %d %v", turn, code, body)
		}
		if got := laneReworkRecord(t, s, oneFixerPR).ReworkRequeue.Count; got != turn {
			t.Fatalf("turn %d: count = %d", turn, got)
		}
		if code, body := oneFixerLaneClaim(t, s, "farm-w2", oneFixerPR); code == http.StatusOK {
			t.Fatalf("turn %d: a second worker claimed a held item: %v", turn, body)
		}
		if rec := roleWorkPost(t, s, "/api/contribute/role-work/release", oneFixerFarm, map[string]any{
			"role": "scanner", "repo": oneFixerRepo, "number": oneFixerPR, "instance": oneFixerWorker,
			"outcome": "completed", "reason": clankerLaneReleaseNoHead,
		}); rec.Code != http.StatusOK {
			t.Fatalf("turn %d: release = %d %s", turn, rec.Code, rec.Body.String())
		}
	}
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); code == http.StatusOK {
		t.Fatalf("claimable past the cap: %v", body)
	}
}

func TestSimpleWorkflowDeadHolderBackoff(t *testing.T) {
	st := newClankerLaneClaimStore()
	now := time.Now()
	st.deadHolders["k"] = clankerLaneDeadHolder{Attempts: 2, At: now, NotBefore: now.Add(time.Minute)}
	if _, held := st.deadHolderBackoffLocked(now, "k"); !held {
		t.Fatal("detailed must keep the backoff")
	}
	st.backoffOff = func() bool { return true }
	if _, held := st.deadHolderBackoffLocked(now, "k"); held {
		t.Fatal("simple must not hold an item nobody claims")
	}
}

func TestHubSettingsWorkflowMode(t *testing.T) {
	s, deps := apiServer(t)
	if settings, _ := hubSettingsFromGet(t, s); settings["workflow_mode"] != config.WorkflowModeDetailed {
		t.Fatalf("default = %v", settings["workflow_mode"])
	}
	if rec := doPut(s, governorHubPath, map[string]any{"workflow_mode": " Simple "}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !deps.Config.Hub.SimpleWorkflow() {
		t.Fatalf("stored %q", deps.Config.Hub.WorkflowMode)
	}
	if rec := doPut(s, governorHubPath, map[string]any{"workflow_mode": "easy"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad value: %d", rec.Code)
	}
	if !deps.Config.Hub.SimpleWorkflow() {
		t.Fatal("a rejected PUT changed the mode")
	}
}

func TestHubSettingsSimpleParkedFix(t *testing.T) {
	s, deps := apiServer(t)
	if settings, _ := hubSettingsFromGet(t, s); settings["simple_parked_fix"] != false {
		t.Fatalf("detailed mode = %v, want false: the setting belongs to the simple workflow", settings["simple_parked_fix"])
	}
	if rec := doPut(s, governorHubPath, map[string]any{"workflow_mode": config.WorkflowModeSimple}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if settings, _ := hubSettingsFromGet(t, s); settings["simple_parked_fix"] != true {
		t.Fatalf("simple mode default = %v, want true", settings["simple_parked_fix"])
	}
	if rec := doPut(s, governorHubPath, map[string]any{"simple_parked_fix": false}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if deps.Config.Hub.SimpleParkedFixEnabled() || !deps.Config.Hub.SimpleWorkflow() {
		t.Fatalf("stored %v, want off with the mode unchanged", deps.Config.Hub.SimpleParkedFix)
	}
}
