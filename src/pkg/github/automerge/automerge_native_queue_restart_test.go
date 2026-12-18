package automerge

// A restart must not hand a head the merge queue already rejected another
// merge-group run. The rejection memory is in process, but the two facts it
// needs survive a restart elsewhere: GitHub keeps the removal event, and the
// mutation journal keeps the hive's own enqueue (the head it pinned and the
// removal it followed). These tests restart the engine over the same queue
// and the same journal directory.

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/convergence/mutation"
	"github.com/hivecommons/hive/pkg/convergence/proof"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// queueJournal opens the mutation boundary a hive keeps under dir, in mode.
// Opening it again over the same dir is what a restarted hive does.
func queueJournal(t *testing.T, dir, mode string) *mutation.Boundary {
	t.Helper()
	ledger, err := mutation.OpenLedger(filepath.Join(dir, "claims.json"), 1)
	if err != nil {
		t.Fatalf("OpenLedger: %v", err)
	}
	journal, err := mutation.OpenJournal(filepath.Join(dir, "journal.json"))
	if err != nil {
		t.Fatalf("OpenJournal: %v", err)
	}
	return &mutation.Boundary{
		Executor: mutation.Executor{Ledger: ledger, Journal: journal, Mode: mode},
		Holder:   "test",
	}
}

// restartedQueueEngine is the engine of a hive that just restarted: nothing
// remembered, GitHub's queue (f) as the last process left it, and the
// mutation journal reopened from dir in mode. An empty mode is a hive that
// keeps no journal.
func restartedQueueEngine(t *testing.T, f *nativeQueueFake, dir, mode string) *Engine {
	t.Helper()
	c := newAutoMergeSweepClient("http://unused.invalid")
	enableNativeQueue(c)
	c.transport = f
	if mode != "" {
		c.mutation = queueJournal(t, dir, mode)
	}
	return c
}

// queueRemoval is one RemovedFromMergeQueueEvent as the queue read returns
// it, with the time GitHub recorded.
func queueRemoval(id, login, typename string, at time.Time) hgithub.NativeMergeQueueRemoval {
	removal := hgithub.NativeMergeQueueRemoval{ID: id, Reason: "failed_checks", CreatedAt: at}
	removal.Actor.Login = login
	removal.Actor.Typename = typename
	return removal
}

// The merge queue rejected the hive's entry for a head, and the hive
// restarted. The first pass after the restart used to queue the same head
// again: the queue-own mark was gone, so the removal GitHub still reports
// was not counted. The journal names the enqueue, whichever lane made it.
func TestNativeQueueRejectionSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	c, f, pr, claim := nativeQueueEngine()
	c.mutation = queueJournal(t, dir, proof.ModeShadow)
	if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 1 {
		t.Fatalf("before the restart: reason=%q enqueues=%d error=%v, want one enqueue", reason, f.enqueues, err)
	}
	removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")

	now := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	restarted := restartedQueueEngine(t, f, dir, proof.ModeShadow)
	restarted.now = func() time.Time { return now }
	// Another lane evaluates the PR after the restart: the lane, the merge
	// method and the actor are not part of the enqueue's identity.
	other := claim
	other.Actor = "another-lane"
	other.Inputs = mergeClaimInputs("merge", "", "sha7", stageLaneTrusted)
	reason, err := restarted.tryNativeQueue(context.Background(), pr, other)
	if err != nil {
		t.Fatal(err)
	}
	if reason != nativeQueueReasonRejected || f.enqueues != 1 {
		t.Fatalf("first pass after the restart: reason=%q enqueues=%d, want %q and no new enqueue", reason, f.enqueues, nativeQueueReasonRejected)
	}
	// Only sha7 is asked about here: a lookup for another head drops the
	// mark (nativeQueueRejection forgets a rejection of a head that moved),
	// so the sha8 side is checked after the last pass below.
	if !restarted.knownNativeQueueRejection(claim.Repo, 7, "sha7") {
		t.Fatal("the rejection must be remembered for sha7")
	}
	if reason, _ := restarted.tryNativeQueue(context.Background(), pr, other); reason != nativeQueueReasonRejected || f.enqueues != 1 {
		t.Fatalf("second pass after the restart: reason=%q enqueues=%d, want the rejection held", reason, f.enqueues)
	}

	// One removal is judged once: when the recheck re-arms the head, the
	// journal entry that named the rejection must not name it again.
	now = now.Add(mergeRefusalRecheck)
	if reason, err := restarted.tryNativeQueue(context.Background(), pr, other); err != nil || !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 2 {
		t.Fatalf("after the recheck: reason=%q enqueues=%d error=%v, want the retry", reason, f.enqueues, err)
	}
	if restarted.knownNativeQueueRejection(claim.Repo, 7, "sha8") {
		t.Fatal("a rejection of sha7 must not count for sha8")
	}
}

// What the restart must not turn into a rejection: a removal that was not
// the merge queue's, an entry that was not the hive's, another head, and a
// hive without a journal to ask (which behaves as it did before).
func TestNativeQueueRestartOnlyCountsTheHiveEntryForTheHead(t *testing.T) {
	appSlug := strings.TrimSuffix(testHiveAppBotLogin, "[bot]")
	humanQueued := func(f *nativeQueueFake) {
		f.state.IsInMergeQueue = true
		f.state.MergeQueueEntry = queueEntry("maintainer")
	}
	for _, tc := range []struct {
		name string
		// mode is the journal's convergence mode in both processes; ""
		// keeps no journal.
		mode string
		// before sets the queue up before the first process sees the PR.
		before func(f *nativeQueueFake)
		// after is what happened to the queue before the restart.
		after func(f *nativeQueueFake)
		// head is the PR head the restarted process sees.
		head string
		// queuedBefore is how many enqueues the first process made.
		queuedBefore int
	}{
		{name: "a person dequeued the hive entry", mode: proof.ModeShadow, queuedBefore: 1, after: func(f *nativeQueueFake) {
			removeFromQueue(f, "removal1", "maintainer", "User")
		}},
		{name: "the hive withdrew its own entry", mode: proof.ModeShadow, queuedBefore: 1, after: func(f *nativeQueueFake) {
			removeFromQueue(f, "removal1", appSlug, "Bot")
		}},
		{name: "the merge queue removed a person's entry", mode: proof.ModeShadow, before: humanQueued, after: func(f *nativeQueueFake) {
			removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")
		}},
		{name: "the head moved after the rejection", mode: proof.ModeShadow, queuedBefore: 1, head: "sha8", after: func(f *nativeQueueFake) {
			removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")
			f.state.HeadRefOid = "sha8"
		}},
		{name: "a person requeued it and the merge queue removed that entry", mode: proof.ModeShadow, queuedBefore: 1, after: func(f *nativeQueueFake) {
			removeFromQueue(f, "removal1", "maintainer", "User")
			humanQueued(f)
			removeFromQueue(f, "removal2", mergeQueueBotLogin, "Bot")
		}},
		{name: "no mutation journal", queuedBefore: 1, after: func(f *nativeQueueFake) {
			removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")
		}},
		{name: "journaling switched off", mode: proof.ModeOff, queuedBefore: 1, after: func(f *nativeQueueFake) {
			removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			c, f, pr, claim := nativeQueueEngine()
			if tc.mode != "" {
				c.mutation = queueJournal(t, dir, tc.mode)
			}
			if tc.before != nil {
				tc.before(f)
			}
			if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != tc.queuedBefore {
				t.Fatalf("before the restart: reason=%q enqueues=%d error=%v, want %d enqueues", reason, f.enqueues, err, tc.queuedBefore)
			}
			tc.after(f)
			head := "sha7"
			if tc.head != "" {
				head = tc.head
				claim.Inputs = mergeClaimInputs("squash", "", head, stageLaneSelf)
			}

			restarted := restartedQueueEngine(t, f, dir, tc.mode)
			reason, err := restarted.tryNativeQueue(context.Background(), pr, claim)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != tc.queuedBefore+1 || f.expectedHead != head {
				t.Fatalf("after the restart: reason=%q enqueues=%d head=%q, want %s queued (enqueue %d)", reason, f.enqueues, f.expectedHead, head, tc.queuedBefore+1)
			}
			if restarted.knownNativeQueueRejection(claim.Repo, 7, head) {
				t.Fatal("no rejection may be remembered")
			}
		})
	}
}

// The enqueue the journal is asked about is the one in the cycle the latest
// removal ended: the one made after the removal before it. Earlier removals
// do not matter, and neither does the order GitHub returns the events in.
func TestNativeQueueRestartAsksAboutTheCycleTheLatestRemovalEnded(t *testing.T) {
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	for _, newestFirst := range []bool{false, true} {
		name := "oldest first"
		if newestFirst {
			name = "newest first"
		}
		t.Run(name, func(t *testing.T) {
			serve := func(f *nativeQueueFake, removals ...hgithub.NativeMergeQueueRemoval) {
				nodes := append([]hgithub.NativeMergeQueueRemoval(nil), removals...)
				if newestFirst {
					for i, j := 0, len(nodes)-1; i < j; i, j = i+1, j-1 {
						nodes[i], nodes[j] = nodes[j], nodes[i]
					}
				}
				f.state.TimelineItems.Nodes = nodes
			}
			dir := t.TempDir()
			c, f, pr, claim := nativeQueueEngine()
			c.mutation = queueJournal(t, dir, proof.ModeShadow)
			first := queueRemoval("removal1", "maintainer", "User", start)
			second := queueRemoval("removal2", "maintainer", "User", start.Add(time.Hour))
			serve(f, first, second)
			if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 1 {
				t.Fatalf("before the restart: reason=%q enqueues=%d error=%v, want one enqueue", reason, f.enqueues, err)
			}
			f.state.IsInMergeQueue = false
			f.state.MergeQueueEntry = nil
			serve(f, first, second, queueRemoval("removal3", mergeQueueBotLogin, "Bot", start.Add(2*time.Hour)))

			restarted := restartedQueueEngine(t, f, dir, proof.ModeShadow)
			reason, err := restarted.tryNativeQueue(context.Background(), pr, claim)
			if err != nil {
				t.Fatal(err)
			}
			if reason != nativeQueueReasonRejected || f.enqueues != 1 {
				t.Fatalf("after the restart: reason=%q enqueues=%d, want %q and no new enqueue", reason, f.enqueues, nativeQueueReasonRejected)
			}
		})
	}
}

// The latest removal and the one before it are picked by GitHub's time for
// each, not by the order they were returned in; equal or missing times keep
// the returned order.
func TestNativeQueueRemovalOrder(t *testing.T) {
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	removal := func(id string, when time.Time) hgithub.NativeMergeQueueRemoval {
		return queueRemoval(id, mergeQueueBotLogin, "Bot", when)
	}
	for _, tc := range []struct {
		name                     string
		nodes                    []hgithub.NativeMergeQueueRemoval
		wantLatest, wantPrevious string
	}{
		{name: "none"},
		{name: "one", nodes: []hgithub.NativeMergeQueueRemoval{removal("a", at)}, wantLatest: "a"},
		{name: "oldest first", nodes: []hgithub.NativeMergeQueueRemoval{removal("a", at), removal("b", at.Add(time.Minute))}, wantLatest: "b", wantPrevious: "a"},
		{name: "newest first", nodes: []hgithub.NativeMergeQueueRemoval{removal("b", at.Add(time.Minute)), removal("a", at)}, wantLatest: "b", wantPrevious: "a"},
		{name: "three out of order", nodes: []hgithub.NativeMergeQueueRemoval{removal("c", at.Add(2*time.Minute)), removal("a", at), removal("b", at.Add(time.Minute))}, wantLatest: "c", wantPrevious: "b"},
		{name: "equal times keep the returned order", nodes: []hgithub.NativeMergeQueueRemoval{removal("a", at), removal("b", at)}, wantLatest: "b", wantPrevious: "a"},
		{name: "a missing time keeps the returned order", nodes: []hgithub.NativeMergeQueueRemoval{removal("a", at.Add(time.Minute)), removal("b", time.Time{})}, wantLatest: "b", wantPrevious: "a"},
		{name: "no times keep the returned order", nodes: []hgithub.NativeMergeQueueRemoval{removal("a", time.Time{}), removal("b", time.Time{})}, wantLatest: "b", wantPrevious: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var state hgithub.NativeMergeQueueState
			state.TimelineItems.Nodes = tc.nodes
			latest := ""
			if r := latestNativeQueueRemoval(state); r != nil {
				latest = r.ID
			}
			if previous := previousNativeQueueRemovalID(state); latest != tc.wantLatest || previous != tc.wantPrevious {
				t.Fatalf("latest=%q previous=%q, want %q and %q", latest, previous, tc.wantLatest, tc.wantPrevious)
			}
		})
	}
}

// The enqueue is journaled under the inputs the restart looks it up by. The
// literal pins them across releases: an enqueue journaled by the build
// before an upgrade must still be found by the build after it.
func TestNativeQueueEnqueueIsJournaledUnderTheInputsTheRestartLooksUp(t *testing.T) {
	want := map[string]string{"operation": "enqueue", "expected_head_sha": "sha7", "after_removal": "removal1"}
	if got := nativeQueueEnqueueInputs("sha7", "removal1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("nativeQueueEnqueueInputs = %v, want %v", got, want)
	}

	c, f, pr, claim := nativeQueueEngine()
	b := &recordingBoundary{}
	c.mutation = b
	if _, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil {
		t.Fatal(err)
	}
	removeFromQueue(f, "removal1", "maintainer", "User")
	if _, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil {
		t.Fatal(err)
	}
	if len(b.claims) != 2 {
		t.Fatalf("claims=%+v, want the two enqueues", b.claims)
	}
	for i, after := range []string{"", "removal1"} {
		got := b.claims[i]
		if !reflect.DeepEqual(got.Inputs, nativeQueueEnqueueInputs("sha7", after)) {
			t.Fatalf("enqueue %d journaled inputs %v, want %v", i+1, got.Inputs, nativeQueueEnqueueInputs("sha7", after))
		}
		if got.Repo != claim.Repo || got.Kind != effects.KindPullRequestMerge || got.Target != claim.Target {
			t.Fatalf("enqueue %d journaled as %s %s %s, want the lane's repo, kind and target", i+1, got.Repo, got.Kind, got.Target)
		}
	}
}

// A rejection the running process saw itself is judged once too: when its
// recheck re-arms the head, the journal entry for that enqueue must not
// bring the same rejection back.
func TestNativeQueueRejectionSeenInProcessIsNotCountedAgainFromTheJournal(t *testing.T) {
	now := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	c, f, pr, claim := nativeQueueEngine()
	c.now = func() time.Time { return now }
	c.mutation = queueJournal(t, t.TempDir(), proof.ModeShadow)
	if _, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil {
		t.Fatal(err)
	}
	removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")
	if reason, _ := c.tryNativeQueue(context.Background(), pr, claim); reason != nativeQueueReasonRejected || f.enqueues != 1 {
		t.Fatalf("reason=%q enqueues=%d, want %q", reason, f.enqueues, nativeQueueReasonRejected)
	}
	now = now.Add(mergeRefusalRecheck)
	if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 2 {
		t.Fatalf("after the recheck: reason=%q enqueues=%d error=%v, want the retry", reason, f.enqueues, err)
	}

	// The same holds for a removal that was not a rejection: a person's
	// dequeue seen in process is not asked about again.
	removeFromQueue(f, "removal2", "maintainer", "User")
	if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 3 {
		t.Fatalf("after a person's dequeue: reason=%q enqueues=%d error=%v, want it queued again", reason, f.enqueues, err)
	}
}

// The case from the field: a dependency bot's branch that is behind its
// base on a queue whose rules do not require up-to-date branches (GitHub
// says "blocked"), with skip_current_base_gate on. The merge group fails,
// the hive holds the head as behind and leaves the base sync to the bot.
// Each restart used to forget that and buy one more failed merge-group run.
func TestNativeQueueRejectedBehindBotHeadIsNotRequeuedAfterRestart(t *testing.T) {
	const bot = "renovate[bot]"
	var merged []int
	updates := 0
	api := newAutoMergeSweepAPI(t, "", []sweepPR{{number: 7, nodeID: "PR_7", author: bot, baseRef: "main", baseSHA: "base1", mergeableState: "blocked", statusState: "success", checkStatus: "completed", checkConclusion: "success"}}, &merged, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/update-branch"):
			updates++
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"message":"Updating pull request branch."}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/compare/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"behind_by": 2, "ahead_by": 1})
		case r.Method == http.MethodGet:
			t.Logf("unserved read %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected write %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer api.Close()
	dir := t.TempDir()
	engine := func() *Engine {
		c := newAutoMergeSweepClient(api.URL)
		c.trustedBotAuthors = func() map[string]bool { return map[string]bool{bot: true} }
		enableNativeQueue(c, NativeMergeQueuePolicy{Enabled: true, SkipCurrentBaseGate: true})
		c.mutation = queueJournal(t, dir, proof.ModeShadow)
		return c
	}
	pass := func(c *Engine) string {
		t.Helper()
		_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
		if err != nil {
			t.Fatalf("reason=%q error=%v", reason, err)
		}
		return reason
	}

	c := engine()
	f := &nativeQueueFake{Transport: c.transport, state: hgithub.NativeMergeQueueState{ID: "PR_7", HeadRefOid: "sha7", IsMergeQueueEnabled: true}}
	c.transport = f
	if reason := pass(c); !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 1 {
		t.Fatalf("before the restart: reason=%q enqueues=%d, want the bypass to enqueue", reason, f.enqueues)
	}
	removeFromQueue(f, "removal1", mergeQueueBotLogin, "Bot")

	restarted := engine()
	restarted.transport = f
	if reason := pass(restarted); reason != nativeQueueReasonRejected || f.enqueues != 1 {
		t.Fatalf("first pass after the restart: reason=%q enqueues=%d, want %q and no new enqueue", reason, f.enqueues, nativeQueueReasonRejected)
	}
	for _, when := range []string{"second", "third"} {
		if reason := pass(restarted); reason != "behind" || f.enqueues != 1 {
			t.Fatalf("%s pass after the restart: reason=%q enqueues=%d, want behind and no new enqueue", when, reason, f.enqueues)
		}
	}
	if updates != 0 || len(merged) != 0 {
		t.Fatalf("updates=%d merged=%v, want the bot's branch left alone", updates, merged)
	}
}
