package dashboard

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// forkCarrierFixture is a trusted author's fork that is red and changes a
// workflow file, its author offline: neither the hive nor a worker may push it.
func forkCarrierFixture(t *testing.T) (*autoActionFixture, *func()) {
	t.Helper()
	f := newAutoActionFixture(t, &repoItemDecisionMock{prForeign: true, prFork: true, prMergeState: "blocked", prRedCI: true,
		prHeadSHA: midFlightHead, prFiles: []string{".github/workflows/ci.yml"}})
	f.s.deps.Config.Hub.PRTakeoverLimit = nil
	f.s.contributeHub.fixAckGrace, f.s.contributeHub.asyncActivitySave = 10*time.Millisecond, false
	captureFixDispatch(f.s.contributeHub)
	f.s.contributeHub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) { return fixPRStateOpen, "", nil }
	lapse := new(func())
	f.s.rerouteAfterFunc = func(_ time.Duration, fn func()) { *lapse = fn }
	f.it.Author, f.it.FromFork, f.it.MaintainerCanModify, f.it.laneTakesAuthor = "someone", true, true, true
	return f, lapse
}

// busyCarrier connects a worker that has a task and a fix, so what it is handed waits.
func busyCarrier(f *autoActionFixture, login string, workflows bool) {
	caps := fixCaps(capFixPRInterrupt)
	caps.CanUpdateWorkflows = &workflows
	hub, n := f.s.contributeHub, len(login)+100*int(login[0])
	c := fixConn(hub, login, caps, f.at.Add(24*time.Hour))
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: "busy"}
	c.mu.Unlock()
	hub.fixQueue().Enqueue(login, fixqueue.Item{Repo: "org/other", Number: n, HeadSHA: "x"})
	hub.rememberFixOwner(login, fixqueue.Key("org/other", n))
	hub.dispatchFixes([]*ContributorConnection{c}, false)
}

// The owner's rows hive 28084 and quorum-companion 507: conflicting or red forks
// that change a workflow file. Another worker carries them on, a different one
// each round, and every round is on the row's history.
func TestAForkNobodyMayPushToIsHandedToAnotherWorker(t *testing.T) {
	f, lapse := forkCarrierFixture(t)
	busyCarrier(f, "ada", false)
	busyCarrier(f, "bee2", true)
	busyCarrier(f, "cyd", true)
	busyCarrier(f, "someone", true)
	key := stagelabels.Key(f.it.Repo, f.it.Number)
	for i, login := range []string{"bee2", "cyd"} {
		if !f.s.takeLoneAsk(t.Context(), f.it, f.store, f.at) {
			t.Fatalf("round %d: nothing was done", i+1)
		}
		rec, _ := f.store.Get(key)
		if rec.Rerouted(f.it.Head) != login || !f.s.contributeHub.RerouteQueued(login, f.it.Repo, f.it.Number) {
			t.Fatalf("round %d: rerouted to %q, want %s, who may push workflow files", i+1, rec.RerouteTo, login)
		}
		if n := len(rec.FixAttempts); n != i+1 || !rec.FixAttempts[i].SameWorker(login) {
			t.Fatalf("round %d: attempts = %+v, want this one on record", i+1, rec.FixAttempts)
		}
		(*lapse)()
		rec, _ = f.store.Get(key)
		if rec.RerouteTo != "" || recForced(rec) || rec.FixAttempts[i].Outcome != stagelabels.FixAttemptNotTaken {
			t.Fatalf("round %d lapsed: %+v, want it recorded and nothing adopted in a person's name", i+1, rec)
		}
		f.at = f.at.Add(2 * time.Hour)
	}
	items := []StageTrackerItem{f.it}
	f.s.applyActionHistory(items)
	f.s.applyFixAttemptHistory(items)
	var said []string
	for _, e := range items[0].ActionHistory {
		said = append(said, e.Note)
	}
	if all := strings.Join(said, "; "); !strings.Contains(all, "hand it to bee2") {
		t.Fatalf("history = %q, want who it was handed to", said)
	}
	f.mock.mu.Lock()
	defer f.mock.mu.Unlock()
	if slices.Contains(f.mock.added, delegatedecision.LabelAdoptSupersede) {
		t.Fatal("the hive asked for a copy GitHub refuses it")
	}
	for _, c := range f.mock.comments {
		if _, text, _ := strings.Cut(c, "-->"); strings.Contains(text, "@") {
			t.Fatalf("comment mentions somebody: %q", c)
		}
	}
}

// Nobody is handed a stranger's branch, a flagged one or one on hold, and with
// no worker that may push it the row asks.
func TestAForkIsNotHandedOnWhereAPersonHasToAct(t *testing.T) {
	ask := StageTrackerSimple{NeedsDecision: true, Stage: simpleStagePR, Fact: simpleFactStuck}
	f, _ := forkCarrierFixture(t)
	f.it.WorkflowPath = true
	busyCarrier(f, "ada", false)
	if f.s.loneAskComing(f.it, ask) {
		t.Fatal("no connected worker may push workflow files, so the row must ask")
	}
	busyCarrier(f, "bee2", true)
	if !f.s.loneAskComing(f.it, ask) {
		t.Fatal("bee2 can carry it on, so the row must not ask")
	}
	for name, edit := range map[string]func(*StageTrackerItem){
		"a stranger's":     func(it *StageTrackerItem) { it.laneTakesAuthor = false },
		"a security alert": func(it *StageTrackerItem) { it.SentinelAlert = true },
		"on hold":          func(it *StageTrackerItem) { it.OnHold = true },
	} {
		it := f.it
		edit(&it)
		if f.s.loneAskComing(it, ask) {
			t.Errorf("%s: the hive would hand it on", name)
		}
	}
}

// A head that is red only for want of a CI run the hive may not start goes to a
// worker, whose push starts one.
func TestARefusedRerunIsOfferedToAWorker(t *testing.T) {
	s, it, _ := simpleTakeoverServer(t, &stallFallbackGH{})
	it.Head, it.Reason, it.baseConflict, it.Modifiers = strings.Repeat("c", 40), "check-failing:unit", false, nil
	it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "failing", ChecksFailing: []string{"unit"}, ChecksFailed: 1, ChecksTotal: 9}
	ghpkg.NoteCIRerunRefused(it.Repo, it.Number, it.Head, ghpkg.CIRerunNoWayRequestRefused, 0)
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); !v.admitted {
		t.Fatalf("verdict = %+v, want it on offer", v)
	}
	if title := s.takeoverTitle(it, "Fix it"); !strings.Contains(title, "CI only needs to run again") {
		t.Fatalf("title = %q, want it to say what is owed", title)
	}
	off := -1
	s.deps.Config.Hub.PRTakeoverLimit = &off
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); v.admitted || v.withheldReason != withheldReasonRerunRefused {
		t.Fatalf("switched off: verdict = %+v", v)
	}
}
