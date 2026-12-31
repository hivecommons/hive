package dashboard

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// simpleTakeoverServer is a simple-workflow hive with the default retries and
// findingPR on record.
func simpleTakeoverServer(t *testing.T, fake *stallFallbackGH) (*Server, StageTrackerItem, string) {
	t.Helper()
	directionStore(t)
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	s.deps.Config.Hub.PRTakeoverLimit = nil
	s.stageStore = stagelabels.NewStore("", nil)
	it := findingPR()
	key := stagelabels.Key(it.Repo, it.Number)
	s.stageStore.ObserveHead(key, it.Head, stagelabels.ReturnedToContributor, it.Reason)
	return s, it, key
}

func spendTurns(s *Server, key, head string, at time.Time) {
	s.stageStore.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: head, Count: config.SimpleWorkflowMaxUnmovedTurns, At: at, PushChecked: true})
}

// retryRounds is a hive on a clock of its own, with one failing pull request.
type retryRounds struct {
	s    *Server
	it   StageTrackerItem
	key  string
	fake *stallFallbackGH
	at   time.Time
}

func newRetryRounds(t *testing.T) *retryRounds {
	t.Helper()
	r := &retryRounds{fake: &stallFallbackGH{}, at: time.Now()}
	r.s, r.it, r.key = simpleTakeoverServer(t, r.fake)
	r.s.clankerLaneClaims().now = func() time.Time { return r.at }
	return r
}

// fails lets login take the pull request and report that it changed nothing.
func (r *retryRounds) fails(t *testing.T, login, note string) {
	t.Helper()
	r.s.openFixAttempt(r.it.Repo, r.it.Number, r.it.Head, login, "", r.at)
	r.at = r.at.Add(10 * time.Minute)
	if !r.s.clankerLaneClaims().recordNoWork(r.it.Repo, r.it.Number, clankerLaneNoWork{HeadSHA: r.it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded, Holder: login + "#1", Reason: note}) {
		t.Fatal("report refused")
	}
	r.s.closeFixAttempt(r.it.Repo, r.it.Number, r.it.Head, login, clankerLaneOutcomeNoWorkNeeded, note, r.at)
	r.sweep()
}

func (r *retryRounds) sweep() {
	r.at = r.at.Add(time.Minute)
	r.s.applyStallFallbackItems(context.Background(), []StageTrackerItem{r.it}, r.s.stageStore, r.at)
}

func (r *retryRounds) offered() bool {
	return r.s.simpleReworkLaneVerdict(r.it, r.s.clankerLaneClaims()).admitted
}

// row is the pull request's row as the board draws it.
func (r *retryRounds) row() StageTrackerItem {
	items := []StageTrackerItem{r.it}
	items[0].Work = &StageTrackerWork{Idle: workIdleNobody, LastProgressAt: &r.at}
	r.s.applyFixAttemptHistory(items)
	r.s.stageTrackerApplyWorkerFindings(items, r.at)
	resp := StageTrackerResponse{Items: items, GeneratedAt: r.at}
	r.s.stageTrackerApplyConsistency(&resp)
	return resp.Items[0]
}

// The owner's rule: a pull request workers cannot move is offered to them again
// and again with growing pauses, every attempt stays on its history, and he is
// never asked about it.
func TestAFailingPullRequestIsRetriedAndNeverAsked(t *testing.T) {
	r := newRetryRounds(t)
	pauses := []time.Duration{0, time.Hour, 2 * time.Hour, 4 * time.Hour}
	for i, login := range []string{"ada", "bob", "cyd", "dee"} {
		if !r.offered() {
			t.Fatalf("round %d is not on offer", i+1)
		}
		r.fails(t, login, "the "+login+" way does not work")
		if row := r.row(); row.Simple.NeedsDecision || row.DecisionNeeded != nil || row.Simple.Stage != simpleStagePR {
			t.Fatalf("after round %d the row asks: %+v", i+1, *row.Simple)
		}
		if pauses[i] == 0 {
			continue
		}
		r.at = r.at.Add(pauses[i] / 2)
		if r.sweep(); r.offered() {
			t.Fatalf("round %d was offered again before its pause of %s", i+1, pauses[i])
		}
		row := r.row()
		if w := row.PRWait; w == nil || w.State != prWaitStuck || !strings.Contains(w.For, plural(i+1, "attempt")+" failed") || !strings.Contains(w.For, login) || !strings.Contains(w.Then, "offered to workers again") {
			t.Fatalf("between rounds pr_wait = %+v, want how often it failed, the last worker, and when it goes on", w)
		}
		if said := stageTrackerWaitingFor(row, 0, r.at); !strings.HasPrefix(said, "its next round: ") || strings.Contains(said, "someone to push") {
			t.Fatalf("between rounds the hover waits for %q, want the next round", said)
		}
		r.at = r.at.Add(pauses[i])
		r.sweep()
	}
	if !r.offered() {
		t.Fatal("a fifth round is not on offer after the pause")
	}
	// It last moved long ago, but this offer is new: it does not go ahead of
	// work nobody has tried, until this offer too has waited its limit.
	old := r.it
	moved := r.at.Add(-24 * time.Hour)
	old.UpdatedAt = &moved
	if r.s.stageTrackerOfferPastLimit(old, r.at) || !r.s.stageTrackerOfferPastLimit(old, r.at.Add(config.DefaultPRWaitOfferLimit+time.Minute)) {
		t.Fatal("a retried offer must count its limit from when it went on offer again")
	}
	row := r.row()
	if len(row.ActionHistory) < 4 {
		t.Fatalf("history = %+v, want four attempts", row.ActionHistory)
	}
	var said []string
	for _, e := range row.ActionHistory {
		if e.Action == fixAttemptAction {
			said = append(said, e.By+": "+e.Note)
		}
	}
	if len(said) != 4 || said[0] != "ada: nothing to change: the ada way does not work" || !strings.HasPrefix(said[3], "dee: ") {
		t.Fatalf("attempts = %q, want four with their logins and outcomes", said)
	}
	if title := r.s.takeoverTitle(r.it, "Fix it"); !strings.Contains(title, "the dee way does not work") || !strings.Contains(title, "the bob way does not work") || !strings.HasSuffix(title, "Fix it") {
		t.Fatalf("the next worker is told %q, want the earlier reports", title)
	}
	if r.s.ownCannotPushRefusal(r.it.Repo, r.it.Number, r.it.Head, "dee") == "" || r.s.ownCannotPushRefusal(r.it.Repo, r.it.Number, r.it.Head, "eve") != "" {
		t.Fatal("a login that had not tried must go first")
	}
	if got := r.fake.record(); len(got) != 0 {
		t.Fatalf("forge writes = %v, want no label and no comment", got)
	}
	if n, over := r.s.countFailing([]StageTrackerItem{r.it}, r.at); n != 1 || over != config.DefaultPRRetryPauseMax {
		t.Fatalf("failing pull requests = %d over %s, want this one", n, over)
	}
}

// A security flag is a person's however often workers failed.
func TestAFlaggedFailingPullRequestStillAsks(t *testing.T) {
	r := newRetryRounds(t)
	r.fails(t, "ada", "done nothing")
	r.it.SentinelAlert = true
	if how, _ := r.s.simpleTakeoverComing(r.it, r.s.clankerLaneClaims()); how != takeoverNone {
		t.Fatalf("takeover = %d, want none", how)
	}
	row := StageTrackerSimple{NeedsDecision: true, Stage: simpleStagePR, Fact: simpleFactStuck}
	if r.s.loneAskComing(r.it, row) {
		t.Fatal("a security flag must not be decided by the hive")
	}
}

// Five workers that leave no commit are one round, and nobody is asked after
// the second either.
func TestSpentTurnsGoToAnotherWorkerAndNeverToTheOwner(t *testing.T) {
	r := newRetryRounds(t)
	spendTurns(r.s, r.key, r.it.Head, r.at)
	if row := r.row(); row.Simple.NeedsDecision {
		t.Fatalf("row before the sweep asks: %+v", *row.Simple)
	}
	r.sweep()
	rec, _ := r.s.stageStore.Get(r.key)
	if !r.offered() || rec.ReworkRequeue.Count != 0 || rec.WorkerTakeover.Count != 1 {
		t.Fatalf("after the first round: offered = %v, turns = %d, takeovers = %d; want on offer, 0 and 1", r.offered(), rec.ReworkRequeue.Count, rec.WorkerTakeover.Count)
	}
	spendTurns(r.s, r.key, r.it.Head, r.at.Add(time.Minute))
	r.at = r.at.Add(2 * time.Minute)
	r.sweep()
	if r.offered() || len(r.fake.record()) != 0 {
		t.Fatalf("after the second round: offered = %v, forge writes = %v; want a pause and no ask", r.offered(), r.fake.record())
	}
	r.at = r.at.Add(2 * time.Hour)
	if r.sweep(); !r.offered() {
		t.Fatal("not on offer again after the pause")
	}
}

// What the board sees ends the turns nobody reported on, and a full round of
// commits that stay red pauses like one without a commit.
func TestFixAttemptsSettleFromTheBoard(t *testing.T) {
	r := newRetryRounds(t)
	settle := func(head, state string, failing ...string) {
		r.at = r.at.Add(5 * time.Minute)
		r.it.Head = head
		r.it.CIActivity = &StageTrackerActivity{Head: head, State: state, ChecksTotal: 2, ChecksPassed: 2 - len(failing), ChecksFailed: len(failing), ChecksFailing: failing}
		r.s.settleFixAttempts([]StageTrackerItem{r.it}, r.s.stageStore, r.at)
	}
	last := func() string {
		rec, _ := r.s.stageStore.Get(r.key)
		return fixAttemptWords(rec.FixAttempts[len(rec.FixAttempts)-1])
	}
	r.s.openFixAttempt(r.it.Repo, r.it.Number, r.it.Head, "ada", "", r.at)
	settle(r.it.Head, "failing", "unit")
	if got := last(); got != "ended without a commit" {
		t.Fatalf("a turn that left nothing reads %q", got)
	}
	for i := range 2 * config.SimpleWorkflowMaxUnmovedTurns {
		r.s.openFixAttempt(r.it.Repo, r.it.Number, r.it.Head, "bob", "", r.at)
		settle("red"+string(rune('a'+i)), "failing", "unit")
	}
	if got := last(); got != "pushed, still red on unit" {
		t.Fatalf("a red push reads %q", got)
	}
	if at := r.s.redPushRetryAt(r.it); !at.After(r.at) {
		t.Fatalf("offered again at %s, want a pause after two rounds of red commits", at)
	}
	r.s.openFixAttempt(r.it.Repo, r.it.Number, r.it.Head, "cyd", "", r.at)
	settle("green", "passing")
	if got := last(); got != "pushed, and its checks passed" {
		t.Fatalf("a green push reads %q", got)
	}
	if run := r.s.failingAttempts(r.it.Repo, r.it.Number); len(run) != 0 {
		t.Fatalf("failing run after a fix = %+v, want none", run)
	}
}

// A worker's late report lands on the turn the board already ended as a push
// when the head moved, so the same turn is not kept twice
// (hivecommons/hive#28361).
func TestALateReportEndsTheTurnTheBoardSettledAsPushed(t *testing.T) {
	r := newRetryRounds(t)
	handed := r.it.Head
	r.s.openFixAttempt(r.it.Repo, r.it.Number, handed, "ada", "", r.at)
	r.at = r.at.Add(5 * time.Minute)
	r.it.Head = "def456" // somebody pushed; CI has not judged the new head yet
	r.s.settleFixAttempts([]StageTrackerItem{r.it}, r.s.stageStore, r.at)
	rec, _ := r.s.stageStore.Get(r.key)
	if len(rec.FixAttempts) != 1 || rec.FixAttempts[0].Outcome != stagelabels.FixAttemptPushed || rec.FixAttempts[0].Pushed != "def456" {
		t.Fatalf("attempts = %+v, want the open turn settled as a push", rec.FixAttempts)
	}
	r.s.closeFixAttempt(r.it.Repo, r.it.Number, handed, "ada", clankerLaneOutcomeBlocked, "waits on myorg/other#2", r.at)
	rec, _ = r.s.stageStore.Get(r.key)
	if len(rec.FixAttempts) != 1 || rec.FixAttempts[0].Outcome != clankerLaneOutcomeBlocked || rec.FixAttempts[0].Note == "" {
		t.Fatalf("attempts = %+v, want the one turn carrying the late report", rec.FixAttempts)
	}
	if said := fixAttemptWords(rec.FixAttempts[0]); !strings.Contains(said, "waits on myorg/other#2") {
		t.Fatalf("the turn reads %q, want the report's note", said)
	}
}

// Red pushes cut from the list before a person's decision no longer lengthen
// the pauses after it (hivecommons/hive#28361).
func TestDroppedRedPushesBeforeADecisionDoNotLengthenThePauses(t *testing.T) {
	r := newRetryRounds(t)
	handed := r.it.Head
	base := r.at.Add(-time.Hour)
	// Five red pushes, then a person's decision, then twenty more: the first
	// five fall off the capped list, with the decision between them and the
	// twenty the list keeps.
	r.s.stageStore.EditFixAttempts(r.key, func([]stagelabels.FixAttempt) []stagelabels.FixAttempt {
		var l []stagelabels.FixAttempt
		for i := range stagelabels.FixAttemptsMax + 5 {
			at := base.Add(time.Duration(i) * time.Minute)
			l = append(l, stagelabels.FixAttempt{At: at, EndedAt: at, By: "sam", Head: handed, Outcome: stagelabels.FixAttemptRed})
		}
		return l
	})
	_ = repoItemDecisionChangeRequests().Record(review.HumanChangeRequest{Repo: r.it.Repo, Number: r.it.Number, HeadSHA: handed,
		Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maintainer", Body: "looked at it", RecordedAt: base.Add(4*time.Minute + 30*time.Second)})
	at := r.s.redPushRetryAt(r.it)
	newest := base.Add(time.Duration(stagelabels.FixAttemptsMax+4) * time.Minute)
	if !at.Equal(newest.Add(4 * time.Hour)) {
		t.Fatalf("offered again at %s, want four hours after the newest red: the five before the decision are left out", at)
	}
}

// Which reports another worker may answer, and which stay a person's.
func TestTakeoverStopsWhereAPersonHasToAct(t *testing.T) {
	report := func(outcome string) func(*Server, *StageTrackerItem) {
		return func(s *Server, it *StageTrackerItem) {
			if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: outcome}) {
				panic("record refused")
			}
		}
	}
	fork := func(editable bool) func(*Server, *StageTrackerItem) {
		return func(s *Server, it *StageTrackerItem) {
			report(clankerLaneOutcomeNotWritable)(s, it)
			it.FromFork, it.MaintainerCanModify = true, editable
		}
	}
	unmoved := report(clankerLaneOutcomeUnmoved)
	for _, tc := range []struct {
		name string
		edit func(*Server, *StageTrackerItem)
		want simpleTakeover
	}{
		{"spent turns", unmoved, takeoverWorkers},
		{"nothing I can change, and it still conflicts", report(clankerLaneOutcomeNoWorkNeeded), takeoverWorkers},
		{"cannot push, a branch of the repository", report(clankerLaneOutcomeNotWritable), takeoverWorkers},
		{"cannot push, an editable fork", fork(true), takeoverFork},
		{"cannot push, a locked fork", fork(false), takeoverNone},
		{"cannot push, a fork that changes a workflow", func(s *Server, it *StageTrackerItem) { fork(true)(s, it); it.WorkflowPath = true }, takeoverNone},
		{"cannot push, a fork, and the policy asks first", func(s *Server, it *StageTrackerItem) {
			fork(true)(s, it)
			s.deps.Config.Governor.Labels.Stage.Adoption.MaintainerPolicy = config.AdoptionMaintainerPolicyAsk
		}, takeoverNone},
		{"already done elsewhere", report(clankerLaneOutcomeSuperseded), takeoverNone},
		{"waits on something else", report(clankerLaneOutcomeBlocked), takeoverNone},
		{"nothing I can change under a person's instruction", func(s *Server, it *StageTrackerItem) {
			report(clankerLaneOutcomeNoWorkNeeded)(s, it)
			_ = repoItemDecisionChangeRequests().Record(review.HumanChangeRequest{Repo: it.Repo, Number: it.Number, HeadSHA: it.Head,
				Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maintainer", Body: "rename it", RecordedAt: time.Now().Add(-time.Hour)})
		}, takeoverNone},
		{"on hold", func(s *Server, it *StageTrackerItem) { unmoved(s, it); it.OnHold = true }, takeoverNone},
		{"a security alert", func(s *Server, it *StageTrackerItem) { unmoved(s, it); it.SentinelAlert = true }, takeoverNone},
		{"owner only", func(s *Server, it *StageTrackerItem) {
			unmoved(s, it)
			it.Labels = []string{delegatedecision.LabelNeedsOwner}
		}, takeoverNone},
		{"a person's needs-human", func(s *Server, it *StageTrackerItem) { unmoved(s, it); it.Labels = []string{"needs-human"} }, takeoverNone},
		{"the review asks a person", func(s *Server, it *StageTrackerItem) {
			unmoved(s, it)
			it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: reviewStateHumanDecision}
		}, takeoverNone},
		{"a note that asks something", func(s *Server, it *StageTrackerItem) {
			s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded, Reason: "should the old flag stay or go?"})
		}, takeoverNone},
		{"switched off", func(s *Server, it *StageTrackerItem) {
			unmoved(s, it)
			off := -1
			s.deps.Config.Hub.PRTakeoverLimit = &off
		}, takeoverNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, it, _ := simpleTakeoverServer(t, &stallFallbackGH{})
			tc.edit(s, &it)
			if got, _ := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != tc.want {
				t.Fatalf("takeover = %d, want %d", got, tc.want)
			}
		})
	}
}

// A worker that reported it cannot push is not the one that takes over
// (hivecommons/hive#28233), also when another report came after its own.
func TestATakeoverIsNotForTheWorkerThatCannotPush(t *testing.T) {
	for _, later := range []string{"", clankerLaneOutcomeUnmoved} {
		s, it, _ := simpleTakeoverServer(t, &stallFallbackGH{})
		claims, now := s.clankerLaneClaims(), time.Now()
		claims.recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNotWritable, Holder: "bob#1"})
		if later != "" {
			claims.recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: later})
		}
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
		if v := s.simpleReworkLaneVerdict(it, claims); !v.admitted {
			t.Fatalf("later report %q: verdict = %+v, want on offer to the others", later, v)
		}
		if s.ownCannotPushRefusal(it.Repo, it.Number, it.Head, "bob") == "" || s.ownCannotPushRefusal(it.Repo, it.Number, it.Head, "alice") != "" {
			t.Fatalf("later report %q: want bob refused and alice not", later)
		}
	}
}

// No worker may push to the fork, so the hive asks its adoption engine to open
// its own pull request, and tries again later when nothing came of that.
func TestAForkNobodyMayPushToIsTakenOverByTheHive(t *testing.T) {
	fake := &stallFallbackGH{}
	s, it, key := simpleTakeoverServer(t, fake)
	it.FromFork, it.MaintainerCanModify = true, true
	report := clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNotWritable}
	if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, report) {
		t.Fatal("setup: record refused")
	}
	now := time.Now()
	if !s.simpleTakeOver(context.Background(), it, report, takeoverFork, s.stageStore, now) {
		t.Fatal("the takeover was not requested")
	}
	rec, _ := s.stageStore.Get(key)
	if by, _ := rec.AdoptionForced(); by != stagelabels.AdoptForcedByAbandoned || !slices.Equal(fake.record(), []string{"labels"}) {
		t.Fatalf("forced by %q, forge writes = %v; want the hive's own request and its label only", by, fake.record())
	}
	if got, _ := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != takeoverRunning {
		t.Fatalf("takeover while the engine works = %d, want %d", got, takeoverRunning)
	}
	// The engine tried and opened nothing.
	s.stageStore.ClearAdoptionForced(key)
	if got, at := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != takeoverPaused || !at.After(now) {
		t.Fatalf("takeover after a failed one = %d at %s, want another after a pause", got, at)
	}
	// It opened its copy.
	s.stageStore.MarkAdopted(key, it.Head, 99, now)
	if got, _ := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != takeoverRunning {
		t.Fatalf("takeover with the copy open = %d, want %d", got, takeoverRunning)
	}
}

// A park from before this rule stands on the very head nobody took over. The
// hive takes its own needs-human off once and offers the head again.
func TestAnOldParkOnTheSameHeadIsTakenOverOnce(t *testing.T) {
	forge := &liftForge{}
	s, _, _ := liftServer(t, forge)
	directionStore(t)
	simpleMode(s, true)
	s.deps.Config.Hub.PRTakeoverLimit = nil
	s.stageStore = stagelabels.NewStore("", nil)
	key := stagelabels.Key("myorg/repo1", 7)
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: parkedHead, Stage: stagelabels.NeedsDecision.Number(),
		Reason: "label:needs-human", Labels: []string{"needs-human", "stage/085-needs-decision"}, Modifiers: []string{modNeedsHuman}}
	s.stageStore.ObserveHead(key, it.Head, stagelabels.NeedsDecision, it.Reason)
	s.stageStore.NoteStallFallback(key, simpleUnmovedReason, it.Head, stagelabels.StallActionNeedsHuman, clankerLaneOutcomeUnmoved, 5, lift305StallAt)
	setListedPR(s, listedHead(parkedHead, "failure", []string{"unit"}, map[string]string{"unit": "failure"}))
	if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeUnmoved, Asked: true}) {
		t.Fatal("setup: record refused")
	}
	for range 2 {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, lift305StallAt.Add(2*time.Hour))
	}
	rec, _ := s.stageStore.Get(key)
	if got := forge.removals(); got != 1 || rec.WorkerTakeover.Count != 1 {
		t.Fatalf("needs-human removals = %d, takeovers = %d; want one of each", got, rec.WorkerTakeover.Count)
	}
	if _, standing := s.clankerLaneClaims().noWorkAtHead(it.Repo, it.Number, it.Head); standing {
		t.Fatal("the answered report still keeps the head off the lanes")
	}
}

// The contributor's relay is offline. The row asks nobody while workers are
// offered the pull request or the engine's own takeover is due.
func TestAnOfflineContributorIsNotTheOwnersQuestion(t *testing.T) {
	now := time.Now()
	offlineRow := func(it StageTrackerItem) StageTrackerItem {
		it.Author, it.AuthorKind = "zed", authorKindClanker
		it.Takeover = &StageTrackerTakeover{GraceElapsed: true}
		it.Adoption = &StageTrackerAdoption{Author: "zed", Due: true}
		it.DecisionNeeded = &StageTrackerDecision{Question: "zed is offline; take the PR over?", Options: []StageTrackerDecisionOption{{Action: decisionActionAdoptNow, Enabled: true}}}
		return it
	}
	strangersFork := func(s *Server, it *StageTrackerItem, key string) {
		it.FromFork, it.MaintainerCanModify = true, true
		it.Adoption.BlockedBy = stagelabels.AdoptBlockedForkRehomeRefused
		s.stageStore.MarkNudged(key, it.Head, 1, false, now.Add(-20*time.Minute))
		s.stageStore.MarkForkRehomeRefused(key, it.Head)
		s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
			return automerge.ContributorPresence{Registered: true, LastSeen: now.Add(-time.Hour)}, true
		}
	}
	for _, tc := range []struct {
		name string
		at   time.Time
		edit func(*Server, *StageTrackerItem, string)
		asks bool
	}{
		{name: "a branch workers may push to", at: now},
		{name: "an outside fork the hive takes over at its clock", at: now, edit: strangersFork},
		{name: "that takeover is long overdue: the engine still tries", at: now.Add(3 * time.Hour), edit: strangersFork},
		{name: "a fork that is locked", at: now, asks: true, edit: func(s *Server, it *StageTrackerItem, key string) {
			strangersFork(s, it, key)
			it.MaintainerCanModify = false
		}},
		{name: "a fork the policy asks about", at: now, asks: true, edit: func(s *Server, it *StageTrackerItem, key string) {
			it.FromFork, it.MaintainerCanModify = true, true
			it.Adoption.BlockedBy = stagelabels.AdoptBlockedAuthorMaintainer
		}},
		{name: "a security alert", at: now, asks: true, edit: func(_ *Server, it *StageTrackerItem, _ string) { it.SentinelAlert = true }},
		{name: "switched off", at: now, asks: true, edit: func(s *Server, _ *StageTrackerItem, _ string) {
			off := -1
			s.deps.Config.Hub.PRTakeoverLimit = &off
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, base, key := simpleTakeoverServer(t, &stallFallbackGH{})
			it := offlineRow(base)
			if tc.edit != nil {
				tc.edit(s, &it, key)
			}
			items := []StageTrackerItem{it}
			s.stageTrackerCoverAbandoned(items, s.stageStore, tc.at)
			stageTrackerWaitingOnHuman(items)
			row, _ := stageTrackerResolveRow(items[0])
			if asks := items[0].DecisionNeeded != nil; asks != tc.asks || items[0].WaitingOnYou != tc.asks || !tc.asks && (row.NeedsDecision || row.Stage != simpleStagePR) {
				t.Fatalf("asks = %v, waiting on you = %v, row = %+v; want asks = %v", asks, items[0].WaitingOnYou, row, tc.asks)
			}
		})
	}
}
