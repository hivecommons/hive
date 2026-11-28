package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// GitHub stops computing mergeability while a PR sits in its merge queue:
// the REST mergeable_state reads "unknown" for as long as the entry stands.
// The contributor lane stopped there on every pass, so a contributor's PR a
// maintainer approved and queued by hand stayed at 090 (the lane's last
// evaluated opinion) and the Overview card read it as "No rule matched".
// On an opted-in repo and base the lane now reads the queue entry at that
// point and reports it, so the stage reads 100.

// personQueueEngine is a contributor-lane engine over fx whose queue
// transport holds a person's entry for the PR at sha7, and counts reads.
func personQueueEngine(t *testing.T, fx *contributorLaneFixture) (*Engine, *nativeQueueFake, *int, func()) {
	t.Helper()
	fx.nodeID = "PR_7"
	fx.mergeableState = "unknown"
	// Nothing vouches for this author: once its mergeability is known the
	// lane refuses it for a person's merge (090).
	fx.body = "No issue here."
	api := newContributorLaneAPI(t, fx)
	policy := defaultContributorLanePolicy()
	clock := &contributorLaneClock{at: time.Date(2026, 11, 28, 20, 40, 0, 0, time.UTC)}
	c := newContributorLaneEngine(api.URL, policy, clock, Options{ContributorSoak: soakedTracker(clock)})
	entry := queueEntry("maintainer")
	entry.Position = 1
	f := &nativeQueueFake{Transport: c.transport, state: hgithub.NativeMergeQueueState{
		ID: "PR_7", HeadRefOid: "sha7", IsMergeQueueEnabled: true, IsInMergeQueue: true, MergeQueueEntry: entry,
	}}
	reads := 0
	c.transport = &countingNativeQueueFake{nativeQueueFake: f, reads: &reads}
	enableNativeQueue(c)
	return c, f, &reads, api.Close
}

// A person's entry at the PR's head: the sweep reports it as
// native-merge-queued and writes nothing, so the stage reads 100.
func TestContributorLaneReportsPersonQueuedEntry(t *testing.T) {
	fx := validContributorFixture()
	c, f, reads, closeAPI := personQueueEngine(t, &fx)
	defer closeAPI()
	policy := defaultContributorLanePolicy()
	event, reason, err := c.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
	if err != nil {
		t.Fatal(err)
	}
	want := nativeQueueReasonAlreadyQueued + " (position 1, AWAITING_CHECKS)"
	if reason != want || !strings.HasPrefix(reason, prstage.AutoMergeReasonNativeQueued) {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
	if *reads != 1 || f.enqueues != 0 || f.dequeues != 0 || fx.merges != 0 || fx.updates != 0 || fx.comments != 0 || event.MergeSHA != "" {
		t.Fatalf("reads=%d enqueues=%d dequeues=%d merges=%d updates=%d comments=%d event=%+v, want one read and no write", *reads, f.enqueues, f.dequeues, fx.merges, fx.updates, fx.comments, event)
	}
	// The lane's withdraw gate leaves a person's entry alone for this reason.
	if nativeQueueWithdrawReason(reason) {
		t.Fatalf("%q must not withdraw a queue entry", reason)
	}
}

// The hive's own entry, read while its mergeability is unknown, keeps the
// hive's own reason: a later rejection of that entry must still be booked
// as a fall, not as a person's entry handed back.
func TestContributorLaneKeepsOwnReasonForHiveQueuedEntry(t *testing.T) {
	fx := validContributorFixture()
	c, f, reads, closeAPI := personQueueEngine(t, &fx)
	defer closeAPI()
	f.state.MergeQueueEntry = queueEntry(testHiveAppBotLogin)
	f.state.MergeQueueEntry.Position = 1
	_, reason, err := c.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, defaultContributorLanePolicy())
	if err != nil {
		t.Fatal(err)
	}
	if want := nativeQueueReason + ": queued (position 1, AWAITING_CHECKS)"; reason != want {
		t.Fatalf("reason = %q, want the hive's own %q", reason, want)
	}
	if strings.HasPrefix(reason, nativeQueueReasonAlreadyQueued) {
		t.Fatalf("the hive's own entry read as a person's: %q", reason)
	}
	if *reads != 1 || f.enqueues != 0 || f.dequeues != 0 || fx.merges != 0 {
		t.Fatalf("reads=%d enqueues=%d dequeues=%d merges=%d, want one read and no write", *reads, f.enqueues, f.dequeues, fx.merges)
	}
}

// Every other case keeps mergeable-unknown, the stage-neutral stop it was.
func TestContributorLaneUnknownWithoutQueueEntryStaysUnknown(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(c *Engine, f *nativeQueueFake)
		relay     bool
		wantReads int
	}{
		{name: "not in the queue", mutate: func(_ *Engine, f *nativeQueueFake) {
			f.state.IsInMergeQueue, f.state.MergeQueueEntry = false, nil
		}, wantReads: 1},
		{name: "the PR's head moved since the lane read it", mutate: func(_ *Engine, f *nativeQueueFake) { f.state.HeadRefOid = "sha8" }, wantReads: 1},
		{name: "in the queue with no entry", mutate: func(_ *Engine, f *nativeQueueFake) { f.state.MergeQueueEntry = nil }, wantReads: 1},
		{name: "observe-only pass", mutate: func(c *Engine, _ *nativeQueueFake) { c.observeOnly = true }},
		{name: "repo not opted in", mutate: func(c *Engine, _ *nativeQueueFake) {
			enableNativeQueue(c, NativeMergeQueuePolicy{Enabled: true, Repos: map[string]bool{"acme/other": true}})
		}},
		{name: "native queue off", mutate: func(c *Engine, _ *nativeQueueFake) { c.nativeMergeQueuePolicy = nil }},
		{name: "base not listed", mutate: func(c *Engine, _ *nativeQueueFake) {
			enableNativeQueue(c, NativeMergeQueuePolicy{Enabled: true, Bases: map[string]bool{"acme/widget#release": true}})
		}},
		{name: "probe says the base has no queue", mutate: func(c *Engine, _ *nativeQueueFake) {
			c.recordNativeQueueProbe("acme/widget#main", false)
		}},
		{name: "read fails", mutate: func(_ *Engine, f *nativeQueueFake) { f.readErr = context.DeadlineExceeded }, wantReads: 1},
		{name: "relay evaluation", relay: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			c, f, reads, closeAPI := personQueueEngine(t, &fx)
			defer closeAPI()
			if tc.mutate != nil {
				tc.mutate(c, f)
			}
			_, reason, err := c.evaluateContributorLanePR(context.Background(), "widget", "acme", "widget", 7, defaultContributorLanePolicy(), tc.relay)
			if err != nil || reason != prstage.StageReasonMergeableUnknown {
				t.Fatalf("reason = %q error = %v, want %q", reason, err, prstage.StageReasonMergeableUnknown)
			}
			if *reads != tc.wantReads || f.enqueues != 0 || f.dequeues != 0 || fx.merges != 0 || fx.updates != 0 {
				t.Fatalf("reads=%d (want %d) enqueues=%d dequeues=%d merges=%d updates=%d", *reads, tc.wantReads, f.enqueues, f.dequeues, fx.merges, fx.updates)
			}
		})
	}
}

// A known mergeability never reads the queue: the lane's gates decide as
// before (here, a person's merge for want of a linked issue).
func TestContributorLaneKnownMergeabilityDoesNotReadQueue(t *testing.T) {
	fx := validContributorFixture()
	c, _, reads, closeAPI := personQueueEngine(t, &fx)
	defer closeAPI()
	fx.mergeableState = "blocked"
	_, reason, _ := c.evaluateContributorLanePR(context.Background(), "widget", "acme", "widget", 7, defaultContributorLanePolicy(), false)
	if strings.HasPrefix(reason, prstage.AutoMergeReasonNativeQueued) || *reads != 0 {
		t.Fatalf("reason = %q reads = %d, want the lane's own gates and no queue read", reason, *reads)
	}
}

// The pass that found the entry ran none of the lane's gates, so the merge
// train keeps the verdict the lane last reached on the head: a person's merge
// must not become a ready train front.
func TestMergeTrainKeepsVerdictOnAlreadyQueuedPass(t *testing.T) {
	c, _, _, _ := nativeQueueEngine()
	c.noteMergeTrainOutcome(stageLaneContributor, "acme", "widget", 7, "sha7", contributorLaneReasonNoLinkedIssue)
	before, ok := c.mergeTrainVerdictFor(stageLaneContributor, "acme", "widget", 7, "sha7")
	if !ok || !before.humanMerge {
		t.Fatalf("settled verdict = %+v ok=%v, want a person's merge", before, ok)
	}
	c.noteMergeTrainOutcome(stageLaneContributor, "acme", "widget", 7, "sha7", nativeQueueReasonAlreadyQueued+" (position 1, AWAITING_CHECKS)")
	after, ok := c.mergeTrainVerdictFor(stageLaneContributor, "acme", "widget", 7, "sha7")
	if !ok || after != before {
		t.Fatalf("verdict after the queued pass = %+v ok=%v, want %+v", after, ok, before)
	}
}

// A person's merge settled at 090 moves to 100 on the pass that finds it in
// the queue, even with the trusted-author lane's weak untrusted-author-role
// 090 candidate beside it, and the 090 label comes off. When the entry leaves
// the queue (a failed merge-group check, or the person took it out) the PR
// goes back to 090 as a hand-back: no regression mark and no regression note.
// The same exit from the hive's own entry is booked as a regression, as before.
func TestAlreadyQueuedPassMovesHumanMergeTo100AndBack(t *testing.T) {
	for _, tc := range []struct {
		name, queued string
		wantFall     bool
	}{
		{name: "entry the lane observed", queued: nativeQueueReasonAlreadyQueued + " (position 1, AWAITING_CHECKS)"},
		{name: "the hive's own entry", queued: nativeQueueReason + ": queued (position 1, AWAITING_CHECKS)", wantFall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, closeAPI := seededStageAPI(t)
			defer closeAPI()
			clock := &contributorLaneClock{at: time.Date(2026, 11, 28, 17, 0, 0, 0, time.UTC)}
			verdict := mergeableUnknownApproved()
			e, store := humanStageEngine(t, api.url, clock, &verdict, time.Hour)
			const number = 7453
			labels := []string{"role/contributor", "author/clanker"}
			var notes []string
			pass := func(reason string) {
				t.Helper()
				api.reset()
				pr := stagePR(number, labels...)
				e.recordStage(stageLaneTrusted, "acme/widget", "acme", "widget", pr, "untrusted-author-role", false, nil)
				e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, reason, false, nil)
				e.noteStageVerdict("acme", "widget", number, mergeableUnknownApproved())
				if reason == contributorLaneReasonNoLinkedIssue {
					e.noteStageRole("acme", "widget", number, stagelabels.RoleContributor)
				}
				if _, err := e.ApplyStageLabels(context.Background()); err != nil {
					t.Fatal(err)
				}
				labels = stageLabelsAfter(labels, api)
				api.mu.Lock()
				notes = append(append(notes, api.comments...), api.commentEdits...)
				api.mu.Unlock()
			}
			pass(contributorLaneReasonNoLinkedIssue)
			clock.at = clock.at.Add(time.Hour) // past the soak
			pass(contributorLaneReasonNoLinkedIssue)
			if got := stageOf(t, store, number); got != stagelabels.ReadyForHumanMerge {
				t.Fatalf("settled stage = %v, want 090", got)
			}
			clock.at = clock.at.Add(70 * time.Second)
			pass(tc.queued)
			if got := stageOf(t, store, number); got != stagelabels.MergeQueue {
				t.Fatalf("stage after the queued pass = %v, want 100", got)
			}
			if got := stageLabelOf(labels); got != stagelabels.MergeQueue.Label() {
				t.Fatalf("label = %q (labels %v), want %s", got, labels, stagelabels.MergeQueue.Label())
			}
			// The entry leaves; past the stage-flap guard the lane's own
			// gates put it back at 090.
			clock.at = clock.at.Add(20 * time.Minute)
			pass(contributorLaneReasonNoLinkedIssue)
			rec, ok := store.Get(stageKey("acme", "widget", number))
			if !ok || rec.Stage != stagelabels.ReadyForHumanMerge {
				t.Fatalf("record after the entry left = %+v, want 090", rec)
			}
			if rec.Regressed() != tc.wantFall {
				t.Fatalf("regressed = %v, want %v (record %+v)", rec.Regressed(), tc.wantFall, rec)
			}
			if tc.wantFall {
				return
			}
			for _, n := range notes {
				if strings.Contains(n, stagelabels.RegressionCommentMarker) || strings.Contains(n, stagelabels.MergeQueue.String()+" → "+stagelabels.ReadyForHumanMerge.String()) {
					t.Fatalf("a regression note was posted for a hand-back: %q", n)
				}
			}
		})
	}
}
