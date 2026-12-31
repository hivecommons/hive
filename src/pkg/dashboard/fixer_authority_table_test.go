package dashboard

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// What every caller answers to "is someone already fixing this pull request",
// for one table of situations (hivecommons/hive#28120). whoIsFixing gives the one
// answer; where a caller answers differently, the row says why.

const (
	authorityHeld = "held"
	authorityFree = "free"
	// authorityAbsent: the lane does not list the pull request at all.
	authorityAbsent = "absent"

	authorityHolder = "holderbot"
	authorityOther  = "otherbot"
	// authorityNewHead is the head the holder's push made.
	authorityNewHead = "aaa2"
	authorityIssue   = 26980
	authorityTask    = "fix-earlierhub-1"
)

// authorityWorld is one pull request (oneFixerPR), the relay that may hold it
// and a second relay that asks for it.
type authorityWorld struct {
	s      *Server
	hub    *ContributeWSHub
	holder *ContributorConnection
	other  *ContributorConnection
	head   string
}

func newAuthorityWorld(t *testing.T) *authorityWorld {
	t.Helper()
	// Its own disk: the claim ledger outlives a server.
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	s, hub := oneFixerTestServer(t)
	residentFixerTestState(t)
	hub.stageStore = s.stageStore
	now := time.Now()
	return &authorityWorld{
		s: s, hub: hub, head: residentFixerHead,
		holder: fixConn(hub, authorityHolder, fixCaps(capFixPRInterrupt), now.Add(-time.Second)),
		other:  fixConn(hub, authorityOther, fixCaps(capFixPRInterrupt), now),
	}
}

func (w *authorityWorld) item() fixqueue.Item {
	return fixqueue.Item{
		Repo: oneFixerRepo, Number: oneFixerPR, HeadSHA: w.head, Title: "fix", URL: "https://x/1",
		OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build", Signature: "unit"}, Author: "clubanderson",
	}
}

// handOut gives the holder's relay the fix task and returns its id.
func (w *authorityWorld) handOut(t *testing.T) string {
	t.Helper()
	w.hub.fixQueue().Enqueue("", w.item())
	msg := w.hub.dispatchFixes([]*ContributorConnection{w.holder}, false)
	if msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("setup: the holder was handed %+v, want #%d", msg, oneFixerPR)
	}
	return msg.TaskID
}

// leaves072 takes the task out of the queue the way a push does. The relay is
// not told.
func (w *authorityWorld) leaves072() {
	w.hub.fixQueue().RemoveFor("", oneFixerRepo, oneFixerPR, fixRemoveLeftStage072)
}

func (w *authorityWorld) goQuiet() {
	w.holder.mu.Lock()
	w.holder.lastPong = time.Now().Add(-w.hub.presenceWindow() - time.Minute)
	w.holder.mu.Unlock()
}

// authorityCallers are the callers of the question, in the table's column
// order. Each asks through the code path production uses.
var authorityCallers = []struct {
	name string
	ask  func(t *testing.T, w *authorityWorld) string
}{
	{"relay hand-out", func(_ *testing.T, w *authorityWorld) string {
		w.hub.fixQueue().Enqueue("", w.item())
		return heldWord(w.hub.dispatchFixes([]*ContributorConnection{w.other}, false) == nil)
	}},
	{"relay booking", func(_ *testing.T, w *authorityWorld) string {
		sched := w.hub.fixQueue()
		sched.Enqueue("", w.item())
		next := sched.Queued("")
		return heldWord(len(next) == 0 || w.hub.bookFixDispatch(sched, w.hub.fixCapacity(w.other), true, next, nil, fixerAsker{relay: w.other, idle: true}) == nil)
	}},
	{"lane claim", func(t *testing.T, w *authorityWorld) string {
		code, body := oneFixerLaneClaim(t, w.s, oneFixerWorker, oneFixerPR)
		switch {
		case code == http.StatusOK && body["status"] == "claimed":
			return authorityFree
		case code == http.StatusConflict && body["status"] == "held":
			if body["held_by"] == "" || body["expires_at"] == nil {
				t.Errorf("a held answer names no holder or no expiry: %v", body)
			}
			return authorityHeld
		}
		t.Errorf("lane claim = %d %v", code, body)
		return ""
	}},
	{"lane listing", func(_ *testing.T, w *authorityWorld) string {
		items, _, _, _, _ := w.s.clankerUnclaimedItems(context.Background(), "scanner", 0)
		for _, it := range items {
			if it.Number == oneFixerPR {
				return heldWord(it.ClaimedBy != "" && it.ClaimExpiresAt.After(time.Now()))
			}
		}
		return authorityAbsent
	}},
	// The review planner, every hive agent's kick and the rebase
	// follow-through ask ReviewFixerHeld; the fix kick asks again as it is
	// sent.
	{"hive fixer", func(t *testing.T, w *authorityWorld) string {
		_, held := w.s.ReviewFixerHeld(oneFixerRepo, oneFixerPR)
		done, _, ok := w.s.ReserveResidentFix(oneFixerRepo, oneFixerPR, w.head, "scanner")
		done(false)
		if ok == held {
			t.Errorf("the plan says held=%v and the kick itself says held=%v", held, !ok)
		}
		return heldWord(held)
	}},
	{"simple workflow", func(_ *testing.T, w *authorityWorld) string {
		return heldWord(!w.s.simpleReworkUnheld(StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: oneFixerPR, Head: w.head}, time.Now()))
	}},
	{"draft's issue", func(_ *testing.T, w *authorityWorld) string {
		_, held := w.hub.draftFixStores(time.Now()).draftFixHolder(oneFixerRepo, oneFixerPR)
		return heldWord(held)
	}},
}

func heldWord(held bool) string {
	if held {
		return authorityHeld
	}
	return authorityFree
}

// authoritySituation is one row: how the world gets there and what each caller
// answers, in authorityCallers' order.
type authoritySituation struct {
	name string
	set  func(t *testing.T, w *authorityWorld)
	// source is whoIsFixing's one answer; empty is "nobody".
	source fixerSource
	// answers is what each caller does with it.
	answers string
}

var authoritySituations = []authoritySituation{
	{
		name:    "nobody has it",
		set:     func(*testing.T, *authorityWorld) {},
		answers: "free free free free free free free",
	},
	{
		name: "the task waits in the queue",
		set:  func(_ *testing.T, w *authorityWorld) { w.hub.fixQueue().Enqueue("", w.item()) },
		// Waiting is not fixing. The simple workflow asks more: it does not
		// park a pull request that is about to be handed out.
		answers: "free free free free free held free",
	},
	{
		name:    "a relay has the task and its lease",
		set:     func(t *testing.T, w *authorityWorld) { w.handOut(t) },
		source:  fixerSourceQueue,
		answers: "held held held held held held held",
	},
	{
		name: "the pull request left 072 while the relay still works",
		set: func(t *testing.T, w *authorityWorld) {
			w.handOut(t)
			w.leaves072()
		},
		source:  fixerSourceRelayTask,
		answers: "held held held held held held held",
	},
	{
		name: "a second head was pushed and is queued while the relay still works",
		set: func(t *testing.T, w *authorityWorld) {
			w.handOut(t)
			w.leaves072()
			w.head = authorityNewHead
			w.hub.fixQueue().Enqueue("", w.item())
		},
		source:  fixerSourceRelayTask,
		answers: "held held held held held held held",
	},
	{
		name: "the relay's lease ran out and it is still connected",
		set: func(t *testing.T, w *authorityWorld) {
			id := w.handOut(t)
			var d fixqueue.Dispatch
			for _, f := range w.hub.fixQueue().InFlight("") {
				if f.ID == id {
					d = f
				}
			}
			w.leaves072()
			if !w.hub.fixQueue().Restore(d, w.holder.connID, -time.Minute) {
				t.Fatal("setup: the dispatch was not put back with an expired lease")
			}
		},
		// The relay has not been told to stop, so it is still a second worker.
		// The next lease sweep tells it and frees the pull request.
		source:  fixerSourceRelayTask,
		answers: "held held held held held held held",
	},
	{
		name: "the relay with the task went quiet",
		set: func(t *testing.T, w *authorityWorld) {
			w.handOut(t)
			w.goQuiet()
		},
		// Nobody. The queue itself hands the task out again after its sweep.
		answers: "held held free free free free free",
	},
	{
		name: "the pull request left 072 and the relay went quiet",
		set: func(t *testing.T, w *authorityWorld) {
			w.handOut(t)
			w.leaves072()
			w.goQuiet()
		},
		answers: "free free free free free free free",
	},
	{
		name: "the pull request left 072 and the hand-out is over an hour old",
		set: func(t *testing.T, w *authorityWorld) {
			id := w.handOut(t)
			w.leaves072()
			w.holder.mu.Lock()
			w.holder.fixTasksAt[id] = time.Now().Add(-fixHeldAfterLeaveTTL - time.Minute)
			w.holder.mu.Unlock()
		},
		answers: "free free free free free free free",
	},
	{
		name: "a worker of another role holds a lane claim",
		set: func(t *testing.T, w *authorityWorld) {
			if _, status, _ := w.s.clankerLaneClaims().Claim("ci-maintainer", oneFixerRepo, oneFixerPR, string(clankerLaneCIQueue), "carol#ci-1"); status != "claimed" {
				t.Fatalf("setup: lane claim = %q", status)
			}
		},
		source:  fixerSourceLaneClaim,
		answers: "held held held held held held held",
	},
	{
		name: "the hive's own fixer is on it",
		set: func(t *testing.T, w *authorityWorld) {
			residentFixerTestState(t, residentFixerPending(oneFixerPR, "scanner"))
		},
		// The hive's own fixer is not kept from its own work, and the draft's
		// issue does not know the head that bounds this hold.
		source:  fixerSourceResident,
		answers: "held held held held free held free",
	},
	{
		name: "a rebase then merge is under way",
		set: func(t *testing.T, w *authorityWorld) {
			f := rebasemerge.Arm(oneFixerRepo, oneFixerPR, "clubanderson", "main", w.head, false, time.Now())
			f.Kicked(time.Now(), "fixer")
			if err := useRebaseMergeStore(t).Put(f); err != nil {
				t.Fatalf("setup: %v", err)
			}
		},
		// The follow-through pushes nothing itself: whoever is sent to rebase
		// shows up through one of the other sources.
		answers: "free free free free free free free",
	},
	{
		name: "the hive restarted and the relay has not come back yet",
		set: func(_ *testing.T, w *authorityWorld) {
			w.hub.persistTaskLedgers = true
			w.hub.leaseMu.Lock()
			w.hub.leasesLoadedAt = time.Now()
			w.hub.leaseMu.Unlock()
			w.hub.recordFixTask("earlierbot", "s1", &fixqueue.Dispatch{ID: authorityTask, Holder: "earlierbot", At: time.Now().Add(-time.Minute), Items: []fixqueue.Item{w.item()}})
			// This hub did not book it: the one before the restart did.
			w.hub.fixRecordsMu.Lock()
			delete(w.hub.fixRecords, authorityTask)
			w.hub.fixRecordsMu.Unlock()
		},
		// The relay may still be working; the hold ends five minutes after the
		// restart, as the relay hand-out's always did.
		source:  fixerSourceEarlierHub,
		answers: "held held held held held held held",
	},
	{
		name: "a relay works the issue this draft covers",
		set: func(_ *testing.T, w *authorityWorld) {
			w.s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
				return ghpkg.IssueClaim{Repo: oneFixerRepo, Issue: authorityIssue, PRRepo: oneFixerRepo, PRNumber: oneFixerPR,
					PRState: ghpkg.PRStateOpen, Closing: true, NeverMerges: true}, number == authorityIssue
			}
			w.holder.mu.Lock()
			w.holder.currentTask = &WSTaskAssign{TaskID: "ct-draft-issue", Kind: "issue", Repo: oneFixerRepo, Number: authorityIssue}
			w.holder.lastLeaseRenew = time.Now()
			w.holder.mu.Unlock()
		},
		// The issue itself is the one-issue rule's business.
		source:  fixerSourceDraftIssue,
		answers: "held held held held held held free",
	},
	{
		name: "a hand-out was booked five minutes ago and nobody has the task",
		set: func(t *testing.T, w *authorityWorld) {
			key := stagelabels.Key(w.hub.canonicalRepoKey(oneFixerRepo), oneFixerPR)
			if !w.s.stageStore.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: w.head, Count: 1, At: time.Now().Add(-5 * time.Minute), PushChecked: true}) {
				t.Fatal("setup: no stage record")
			}
		},
		// The record outlives the relay's report, so it names nobody for sure.
		// Only the hive's own fixer waits for it, as before.
		answers: "free free free free held free free",
	},
}

func authorityAnswers(t *testing.T, row authoritySituation) string {
	t.Helper()
	got := make([]string, len(authorityCallers))
	for i, caller := range authorityCallers {
		// A world each: asking for the pull request can take it.
		w := newAuthorityWorld(t)
		row.set(t, w)
		got[i] = caller.ask(t, w)
	}
	return strings.Join(got, " ")
}

func TestWhoIsFixingAnswersPerCaller(t *testing.T) {
	names := make([]string, len(authorityCallers))
	for i, caller := range authorityCallers {
		names[i] = caller.name
	}
	columns := strings.Join(names, ", ")
	for _, row := range authoritySituations {
		t.Run(row.name, func(t *testing.T) {
			if got := authorityAnswers(t, row); got != row.answers {
				t.Errorf("answers of [%s]\n got %s\nwant %s", columns, got, row.answers)
			}
			w := newAuthorityWorld(t)
			row.set(t, w)
			hold, held := w.whoIsFixing(fixerAsker{})
			if held != (row.source != "") || hold.source != row.source {
				t.Fatalf("whoIsFixing = %q %v, want %q", hold.source, held, row.source)
			}
			if held && (hold.claim.Holder == "" || !hold.claim.ExpiresAt.After(time.Now())) {
				t.Errorf("the hold names no holder or no expiry: %+v", hold.claim)
			}
		})
	}
}

func (w *authorityWorld) whoIsFixing(asker fixerAsker) (fixerHold, bool) {
	e := w.s.fixerStoresOn(w.hub, oneFixerRepo, oneFixerPR, asker, time.Now())
	e.readLive()
	return e.whoIsFixing(oneFixerRepo, oneFixerPR, w.head)
}

// Nobody is kept from a pull request by their own hold.
func TestWhoIsFixingLeavesTheAskerItsOwnWork(t *testing.T) {
	t.Run("the relay that holds the task", func(t *testing.T) {
		w := newAuthorityWorld(t)
		id := w.handOut(t)
		for name, asker := range map[string]fixerAsker{"relay": {relay: w.holder}, "task": {taskID: id}} {
			if hold, held := w.whoIsFixing(asker); held {
				t.Errorf("%s: its own queued task is held against it: %+v", name, hold)
			}
		}
		w.leaves072()
		for name, asker := range map[string]fixerAsker{"relay": {relay: w.holder}, "task": {taskID: id}} {
			if hold, held := w.whoIsFixing(asker); held {
				t.Errorf("%s: the task it still works is held against it: %+v", name, hold)
			}
		}
		if _, held := w.whoIsFixing(fixerAsker{relay: w.other}); !held {
			t.Error("another relay is not kept off")
		}
	})
	t.Run("the lane worker that renews", func(t *testing.T) {
		w := newAuthorityWorld(t)
		for _, want := range []string{"claimed", "renewed"} {
			if code, body := oneFixerLaneClaim(t, w.s, oneFixerWorker, oneFixerPR); code != http.StatusOK || body["status"] != want {
				t.Fatalf("lane claim = %d %v, want %s", code, body, want)
			}
		}
	})
}

// After a restart the relay gets its own task back although its record, and an
// old socket of the same relay, still name it.
func TestRestoredFixTaskIsNotHeldAgainstItsRelay(t *testing.T) {
	_, _, task := runningFix(t)
	next := restartedHub(t)
	if _, revoked := reportFix(t, next, "alice", task); revoked {
		t.Fatal("the relay's own record kept its running fix task from it")
	}
}
