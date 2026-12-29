package dashboard

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// autoActionFixture is a simple-workflow hive with the hive's own pull request
// testorg/testrepo#8 in the fixing stage, as the mock serves it.
type autoActionFixture struct {
	s     *Server
	mock  *repoItemDecisionMock
	store *stagelabels.Store
	it    StageTrackerItem
	at    time.Time
}

func newAutoActionFixture(t *testing.T, mock *repoItemDecisionMock) *autoActionFixture {
	t.Helper()
	s := newDelegatedServer(t, mock)
	simpleMode(s, true)
	s.operatorActionStore = newOperatorActionStore("")
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	it := StageTrackerItem{Kind: "pr", Repo: "testorg/testrepo", Number: 8, Head: midFlightHead,
		Stage: stagelabels.Fixing.Number(), Reason: "check-failing:unit"}
	store.Observe(stagelabels.Key(it.Repo, it.Number), stagelabels.Fixing, it.Reason)
	// Later than anything another test recorded for this pull request.
	return &autoActionFixture{s: s, mock: mock, store: store, it: it, at: time.Now().Add(time.Hour)}
}

// sweep spends the workers' turns on the head, which is when the simple
// workflow asks its owner, and runs one sweep a minute after the last.
func (f *autoActionFixture) sweep() int {
	f.at = f.at.Add(time.Minute)
	f.store.SetReworkRequeue(stagelabels.Key(f.it.Repo, f.it.Number),
		stagelabels.ReworkRequeue{Head: f.it.Head, Count: config.SimpleWorkflowMaxUnmovedTurns, At: f.at, PushChecked: true})
	return f.s.applyStallFallbackItems(context.Background(), []StageTrackerItem{f.it}, f.store, f.at)
}

// decisions are the decision comments the hive posted as the owner's delegate
// (the reply that confirms a recorded direction quotes the decision and is not
// one); asked says whether it put needs-human on the pull request.
func (f *autoActionFixture) decisions() (posted []string, asked bool) {
	f.mock.mu.Lock()
	defer f.mock.mu.Unlock()
	for _, c := range f.mock.comments {
		if strings.Contains(c, delegatedecision.MarkerPrefix) {
			posted = append(posted, c)
		}
	}
	return posted, slices.Contains(f.mock.added, config.DefaultNeedsHumanLabel)
}

func (f *autoActionFixture) ledgerKinds() []string {
	var kinds []string
	for _, a := range f.s.operatorActions().List(f.it.Repo, f.it.Number) {
		if kind, ok := autoActionKindOf(a); ok {
			kinds = append(kinds, kind+":"+a.Outcome)
		}
	}
	return kinds
}

// The owner's case: the workers could not move a red pull request, and "Let
// hive decide" would only send it back to get CI green. The hive does that
// itself, records it, and does not ask.
func TestHiveSendsBackToMakeCIGreenInsteadOfAsking(t *testing.T) {
	f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true})
	if n := f.sweep(); n != 1 {
		t.Fatalf("sweep acted on %d items, want 1", n)
	}
	posted, asked := f.decisions()
	if asked || len(posted) != 1 || !strings.Contains(posted[0], "make CI green") {
		t.Fatalf("asked the owner = %v, decision comments = %v, want one send-back to make CI green and no ask", asked, posted)
	}
	if got := f.ledgerKinds(); !slices.Equal(got, []string{string(delegatedecision.AutoActionCIGreen) + ":" + operatorActionOutcomeApplied}) {
		t.Fatalf("ledger = %v, want one applied ci-green step", got)
	}
	last := f.s.operatorActions().List(f.it.Repo, f.it.Number)[0]
	if last.Actor != "h1" || last.HeadSHA != f.it.Head || last.Rule != "fix-then-merge" || !strings.Contains(last.Note, "Hive: sent back to make CI green") {
		t.Fatalf("ledger entry = %+v, want the hive's own send-back on this head", last)
	}
	if !slices.Contains(decisionAuditActions(f.s), auditAutoAction) {
		t.Fatalf("audit actions = %v, want %s", decisionAuditActions(f.s), auditAutoAction)
	}
	// The row says what the hive did, and how often it may still do it.
	items := []StageTrackerItem{f.it}
	f.s.applyAutoActions(items)
	a := items[0].AutoAction
	if a == nil || a.Kind != string(delegatedecision.AutoActionCIGreen) || a.Reason != "auto-action:ci-green" || a.Count != 1 ||
		a.Max != config.DefaultCIRerunMaxPerHead || a.Text != "Hive: sent back to make CI green" || a.Head != f.it.Head {
		t.Fatalf("row auto_action = %+v, want the ci-green send-back, 1 of %d", a, config.DefaultCIRerunMaxPerHead)
	}
	// A new head has had no step yet.
	items[0].Head, items[0].AutoAction = "0000000000000000000000000000000000000000", nil
	f.s.applyAutoActions(items)
	if items[0].AutoAction != nil {
		t.Fatalf("row auto_action on another head = %+v, want none", items[0].AutoAction)
	}
}

// Nobody pressed a button, so what the hive posts names no requester and
// mentions nobody for the decision: the hive's ID is not a GitHub login.
func TestHiveStepNamesNoRequesterAndMentionsNobody(t *testing.T) {
	f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true})
	f.sweep()
	posted, asked := f.decisions()
	if asked || len(posted) != 1 {
		t.Fatalf("asked the owner = %v, decision comments = %v, want one send-back and no ask", asked, posted)
	}
	if !strings.Contains(posted[0], "Decided by the hive as the owner's delegate") || strings.Contains(posted[0], "'s request") {
		t.Fatalf("decision comment names a requester: %s", posted[0])
	}
	f.mock.mu.Lock()
	defer f.mock.mu.Unlock()
	reply := ""
	for _, c := range f.mock.comments {
		if strings.Contains(c, "@h1") {
			t.Fatalf("a comment mentions the hive's ID as if it were a login: %s", c)
		}
		if strings.Contains(c, "Direction recorded by the hive for") {
			reply = c
		}
	}
	if reply == "" || !strings.Contains(reply, "Nobody was asked") || strings.Contains(reply, "recorded by @") || strings.Contains(reply, "from the hive dashboard") {
		t.Fatalf("reply to the recorded direction = %q, want the hive named as the one that decided, with nobody asked", reply)
	}
}

// The step is a write nobody asked for: a repository whose write-back mode is
// off gets none, and the owner is asked as before.
func TestHiveStepIsRefusedByTheWriteBackGate(t *testing.T) {
	f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true})
	f.s.deps.GHClient.SetWritebackGate(writeback.New(writeback.Config{
		PerRepo: map[string]writeback.RepoOverride{f.it.Repo: {Mode: writeback.RepoModeOff}},
	}, writeback.Deps{}, ""))
	f.sweep()
	if got := f.ledgerKinds(); len(got) != 0 {
		t.Fatalf("ledger = %v, want no step on a repository whose write-back is off", got)
	}
	if posted, _ := f.decisions(); len(posted) != 0 {
		t.Fatalf("decision comments = %v, want none", posted)
	}
}

// A worker said the head needs no change, only a re-run, and GitHub refuses
// the hive that re-run (the App has no Actions write). Sending it back to
// "make CI green" would only cost another worker's turn: the owner is asked.
// Where the re-run is not refused, the same report is answered by the hive.
func TestHiveAsksWhenOnlyARerunItMayNotDoWouldHelp(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		asks         bool
	}{
		{"the re-run was refused", prstage.StageReasonUnauthorizedPrefix + prstage.UnauthorizedStepRerunCI, true},
		{"nothing refused the re-run", "check-failing:unit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true})
			f.it.Reason = tc.reason
			if !f.s.clankerLaneClaims().recordNoWork(f.it.Repo, f.it.Number, clankerLaneNoWork{HeadSHA: f.it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded,
				Reason: "build-and-test failed only on a schema download and needs a re-run", Seen: &clankerLaneHeadSignals{}}) {
				t.Fatal("setup: record refused")
			}
			f.sweep()
			posted, asked := f.decisions()
			if asked != tc.asks || (len(posted) == 0) != tc.asks {
				t.Fatalf("asked the owner = %v, decision comments = %v, want asked = %v", asked, posted, tc.asks)
			}
		})
	}
}

// A cancelled check gave no verdict, so there is nothing to push: the owner is
// asked, and no worker is sent to "make CI green".
func TestHiveDoesNotSendAWorkerForACancelledCheck(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		checks      map[string]string
		asks        bool
	}{
		{"only a cancelled check", "unstable", map[string]string{"branch-protection": "cancelled"}, true},
		{"a failed check beside it", "unstable", map[string]string{"branch-protection": "cancelled", "unit": "failure"}, false},
		{"only a failed check", "unstable", map[string]string{"unit": "failure"}, false},
		{"cancelled and conflicting", "dirty", map[string]string{"branch-protection": "cancelled"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: tc.state, prChecks: tc.checks})
			f.sweep()
			posted, asked := f.decisions()
			if asked != tc.asks || (len(posted) == 0) != tc.asks {
				t.Fatalf("asked the owner = %v, decision comments = %v, want asked = %v", asked, posted, tc.asks)
			}
		})
	}
}

// A conflict the workers could not resolve goes back to be rebased.
func TestHiveSendsBackToRebaseInsteadOfAsking(t *testing.T) {
	f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "dirty"})
	f.sweep()
	posted, asked := f.decisions()
	if asked || len(posted) != 1 || !strings.Contains(posted[0], "rebase onto the base branch") {
		t.Fatalf("asked the owner = %v, decision comments = %v, want one send-back to rebase and no ask", asked, posted)
	}
	if got := f.ledgerKinds(); !slices.Equal(got, []string{string(delegatedecision.AutoActionRebase) + ":" + operatorActionOutcomeApplied}) {
		t.Fatalf("ledger = %v, want one applied rebase step", got)
	}
}

// The bound: a head gets max_per_head steps. The next time the owner is
// asked, as before, and nothing more is sent back.
func TestHiveAsksOnceItsStepsOnAHeadAreSpent(t *testing.T) {
	f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true})
	for i := 1; i <= config.DefaultCIRerunMaxPerHead; i++ {
		f.sweep()
		if posted, asked := f.decisions(); asked || len(posted) != i {
			t.Fatalf("step %d: asked the owner = %v, %d decision comments, want %d and no ask", i, asked, len(posted), i)
		}
	}
	f.sweep()
	posted, asked := f.decisions()
	if !asked || len(posted) != config.DefaultCIRerunMaxPerHead {
		t.Fatalf("past the bound: asked the owner = %v, %d decision comments, want the ask and still %d", asked, len(posted), config.DefaultCIRerunMaxPerHead)
	}
}

// What is not on the closed list still asks: a plan that adopts another
// author's pull request, a pull request a person holds, and everything with
// the setting off.
func TestHiveStillAsksWhereItMayNotAct(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name string
		mock *repoItemDecisionMock
		edit func(*autoActionFixture)
	}{
		{"the plan is to adopt a contributor's pull request", &repoItemDecisionMock{prForeign: true, prMergeState: "blocked", prRedCI: true}, nil},
		{"a person put do-not-merge on it", &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true}, func(f *autoActionFixture) {
			f.it.Labels = []string{"do-not-merge/hold"}
		}},
		{"the setting is off", &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true}, func(f *autoActionFixture) {
			f.s.deps.Config.AutoMerge.CIRerun.BeforeAsking = &off
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoActionFixture(t, tc.mock)
			if tc.edit != nil {
				tc.edit(f)
			}
			f.sweep()
			posted, asked := f.decisions()
			if !asked || len(posted) != 0 {
				t.Fatalf("asked the owner = %v, decision comments = %v, want the ask and no decision", asked, posted)
			}
			if got := f.ledgerKinds(); len(got) != 0 {
				t.Fatalf("ledger = %v, want no step", got)
			}
		})
	}
}

// A person's own ledger entries, and the hive's on another head, are not
// counted against a head's bound.
func TestAutoActionsOnHead(t *testing.T) {
	auto := func(head string) OperatorAction {
		return OperatorAction{Action: operatorActionLetHiveDecide, Actor: "h1", HeadSHA: head, Note: autoActionNotePrefix + "rebase: Hive: sent back to rebase onto the base"}
	}
	actions := []OperatorAction{
		auto("aaa"),
		{Action: operatorActionLetHiveDecide, Actor: "owner", HeadSHA: "aaa", Note: "decide:delegate"},
		{Action: operatorActionGiveDirection, Actor: "owner", HeadSHA: "aaa", Note: autoActionNotePrefix + "rebase"},
		auto("bbb"),
		auto("AAA"),
	}
	if got := autoActionsOnHead(actions, "aaa"); len(got) != 2 {
		t.Fatalf("steps on the head = %d, want 2", len(got))
	}
	if got := autoActionsOnHead(actions, ""); len(got) != 0 {
		t.Fatalf("steps on an unknown head = %d, want 0", len(got))
	}
	if kind, ok := autoActionKindOf(auto("aaa")); !ok || kind != "rebase" {
		t.Fatalf("kind = %q, %v, want rebase", kind, ok)
	}
}

func cutOffListed(labels []string, running bool, conclusions map[string]string) ghpkg.PullRequest {
	a := &ghpkg.PRCIActivity{Head: parkedHead, Source: "test"}
	for name, conclusion := range conclusions {
		state := "completed"
		if conclusion == "" {
			state = "in_progress"
		}
		a.Checks = append(a.Checks, ghpkg.PRActivityCheck{Name: name, State: state, Conclusion: conclusion, Head: parkedHead})
	}
	return ghpkg.PullRequest{Repo: "myorg/repo1", Number: 7, HeadSHA: parkedHead, Labels: labels, CIActivity: a, CIChecksRunning: running}
}

// The stage pass is pointed only at heads whose red checks were all cut off.
func TestPRRedOnlyCutOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		pr   ghpkg.PullRequest
		want bool
	}{
		{"one check cancelled beside green ones", cutOffListed(nil, false, map[string]string{"unit": "success", "semgrep": "cancelled"}), true},
		{"timed out and stale", cutOffListed(nil, false, map[string]string{"unit": "timed_out", "lint": "stale"}), true},
		{"cancelled beside the check needs-human keeps red", cutOffListed([]string{"needs-human"}, false, map[string]string{"semgrep": "cancelled", ghpkg.NativeQueuePolicyCheck: "failure"}), true},
		{"a check failed too", cutOffListed(nil, false, map[string]string{"unit": "failure", "semgrep": "cancelled"}), false},
		{"a run waits for a maintainer's approval", cutOffListed(nil, false, map[string]string{"unit": "action_required", "semgrep": "cancelled"}), false},
		{"all green", cutOffListed(nil, false, map[string]string{"unit": "success"}), false},
		{"a check still runs", cutOffListed(nil, false, map[string]string{"unit": "", "semgrep": "cancelled"}), false},
		{"checks are running again", cutOffListed(nil, true, map[string]string{"semgrep": "cancelled"}), false},
		{"the checks were not read", ghpkg.PullRequest{HeadSHA: parkedHead}, false},
	} {
		if got := prRedOnlyCutOff(tc.pr); got != tc.want {
			t.Errorf("%s: only cut off = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The sweep publishes those heads for the stage pass, and none with the
// setting off.
func TestPublishCutOffHeads(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	t.Cleanup(func() { ghpkg.PublishCutOffHeads(nil) })
	status := minimalPayload()
	status.Repos = []FrontendRepo{{Name: "repo1", Full: "myorg/repo1", OpenPrs: []any{
		FrontendPR{PullRequest: cutOffListed(nil, false, map[string]string{"unit": "success", "semgrep": "cancelled"})},
	}}}
	s.publishCutOffHeads(status)
	if !ghpkg.CutOffReportedAt("myorg/repo1", 7, parkedHead) {
		t.Fatal("the cut-off head is not published")
	}
	off := false
	s.deps.Config.AutoMerge.CIRerun.BeforeAsking = &off
	s.publishCutOffHeads(status)
	if ghpkg.CutOffReportedAt("myorg/repo1", 7, parkedHead) {
		t.Fatal("the head is still published with the setting off")
	}
}

// A worker said "nothing to change" on a head whose only red is a check that
// was cut off. The status does not count that check, and the owner is still
// not asked while the re-run the worker asked for has its time.
func TestSimpleParkWaitsForTheRerunOfACutOffCheck(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	s.stageStore = stagelabels.NewStore("", nil)
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: parkedHead,
		Stage: stagelabels.ReturnedToContributor.Number(), Reason: "check-cancelled"}
	pr := cutOffListed(nil, false, map[string]string{"unit": "success", "semgrep": "cancelled"})
	pr.CIStatus = "success"
	setListedPR(s, pr)
	seen := clankerLaneHeadSignalsOf(pr)
	if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded, Seen: &seen}) {
		t.Fatal("setup: record refused")
	}
	now := time.Now()
	if !s.simpleAwaitsCIRerun(it, now.Add(time.Minute)) {
		t.Fatal("just reported: the owner would be asked before the re-run had its time")
	}
	if s.simpleAwaitsCIRerun(it, now.Add(simpleCIRerunWait+time.Minute)) {
		t.Fatal("an hour later with no re-run: still waiting")
	}
}
