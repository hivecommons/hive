package automerge

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A PR the hive parked for a native merge queue's answer (the queue's merge
// method refuses its merge commit: 085; the queue rejected the head: 100,
// or 085 once repeated) used to lose that stage whenever a lane pass came
// back with an error:
//
//   - the queue read failed (GitHub answered the GraphQL read with a 504).
//     The read ran before the remembered answers were checked, so the pass
//     reported native-merge-queue-read with the error;
//   - the 30-minute recheck read the queue's method again and found the
//     same SQUASH. It reported native-merge-queue-method with an error, as
//     the first refusal did.
//
// An errored observation is read as a lane that tripped: with the head
// approved and green it derived a weak 080, which replaced the 085 (or 100)
// for that pass, and the next good pass put it back. One PR flipped its
// stage label 18 times in a morning. Whichever sweep (the engine's tick pass
// or the queued sweep, each with its own stage pass and one shared sweep
// memory) hit the recheck wrote the 080, so the same reason on the same head
// read 080 on one pass and 085 on the next.

// queueParkFixture is one PR on a base with a native merge queue, seen from
// both sides of a sweep: the lane side (the queue fake and the merge claim
// for head "sha", tryNativeQueue) and the stage side (the stage pass that
// writes the PR's labels). A test hands the lane's answer to the stage pass
// the way every lane does (recordStage), with the approve verdict and the
// tier the contributor lane notes for the head.
type queueParkFixture struct {
	t      *testing.T
	clock  *contributorLaneClock
	lane   *Engine
	queue  *nativeQueueFake
	pr     *gh.PullRequest
	claim  effects.Claim
	stage  *Engine
	store  *stagelabels.Store
	api    *stageAPI
	number int
	labels []string
}

func newQueueParkFixture(t *testing.T, number int, mixedAuthorship bool) *queueParkFixture {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	t.Cleanup(closeAPI)
	clock := &contributorLaneClock{at: time.Date(2026, 11, 29, 10, 18, 0, 0, time.UTC)}
	verdict := &ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	stage, store := humanStageEngine(t, api.url, clock, verdict, 0)
	lane, queue, pr, claim := nativeQueueEngine()
	lane.now = clock.now
	queue.state.HeadRefOid = "sha"
	pr.Number = gh.Ptr(number)
	claim.Target = strconv.Itoa(number)
	claim.Inputs["expect_sha"] = "sha"
	if mixedAuthorship {
		claim.Inputs["method_reason"] = mergeMethodReasonMixedAuthorship
	}
	return &queueParkFixture{t: t, clock: clock, lane: lane, queue: queue, pr: pr, claim: claim, stage: stage, store: store, api: api, number: number,
		labels: []string{"role/contributor", "author/human"}}
}

// sweep is one lane pass over the PR on lane, which shares the fixture's
// sweep memory (nil is the fixture's own lane engine).
func (fx *queueParkFixture) sweep(lane *Engine) (string, error) {
	if lane == nil {
		lane = fx.lane
	}
	return lane.tryNativeQueue(context.Background(), fx.pr, fx.claim)
}

// otherSweep is a second engine over the same queue and the same sweep
// memory: the queued sweep beside the engine's tick pass.
func (fx *queueParkFixture) otherSweep() *Engine {
	other, _, _, _ := nativeQueueEngine()
	other.transport = fx.queue
	other.now = fx.clock.now
	other.sweepMemory = fx.lane.memory()
	return other
}

// stagePass is one sweep cycle's stage pass: the contributor lane reports
// reason (and laneErr) for the PR, the self-authored sweep hands it off as
// not its own, and the pass writes the labels. It returns the record and the
// stage labels the pass added or removed.
func (fx *queueParkFixture) stagePass(reason string, laneErr error) (stagelabels.Record, []string) {
	fx.t.Helper()
	fx.api.reset()
	e := fx.stage
	e.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", stagePR(fx.number, fx.labels...), "not-app-authored", false, nil)
	e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", stagePR(fx.number, fx.labels...), reason, false, laneErr)
	e.noteStageVerdict("acme", "widget", fx.number, ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"})
	e.noteStageRole("acme", "widget", fx.number, stagelabels.RoleContributor)
	if _, err := e.ApplyStageLabels(context.Background()); err != nil {
		fx.t.Fatal(err)
	}
	var writes []string
	fx.api.mu.Lock()
	for _, batch := range fx.api.added {
		for _, l := range batch {
			if strings.HasPrefix(l, "stage/") {
				writes = append(writes, "+"+l)
			}
		}
	}
	for _, l := range fx.api.removed {
		if strings.HasPrefix(l, "stage/") {
			writes = append(writes, "-"+l)
		}
	}
	fx.api.mu.Unlock()
	fx.labels = stageLabelsAfter(fx.labels, fx.api)
	// A PR the pass wrote no stage for is not tracked: the zero record.
	rec, _ := fx.store.Get(stageKey("acme", "widget", fx.number))
	return rec, writes
}

// parkAtMethodRefusal has the queue's method refuse the head and records a
// pass that reads the remembered refusal, so the PR stands at 085 under
// native-merge-queue-method before the test begins.
func (fx *queueParkFixture) parkAtMethodRefusal() {
	fx.t.Helper()
	if reason, _ := fx.sweep(nil); reason != nativeQueueReasonMethod {
		fx.t.Fatalf("first pass: reason=%q, want %q", reason, nativeQueueReasonMethod)
	}
	fx.clock.advance(time.Minute)
	reason, err := fx.sweep(nil)
	if reason != nativeQueueReasonMethod || err != nil {
		fx.t.Fatalf("remembered refusal: reason=%q error=%v, want %q and no error", reason, err, nativeQueueReasonMethod)
	}
	rec, _ := fx.stagePass(reason, err)
	if rec.Stage != stagelabels.NeedsDecision || rec.Reason != nativeQueueReasonMethod {
		fx.t.Fatalf("parked record = %+v, want 085 under %q", rec, nativeQueueReasonMethod)
	}
}

// wantStageKept runs one stage pass over the lane's answer and fails unless
// the PR stood at stage before it and keeps that stage and its recorded
// reason, with no stage label written.
func (fx *queueParkFixture) wantStageKept(step string, reason string, laneErr error, stage stagelabels.Stage) {
	fx.t.Helper()
	before, ok := fx.store.Get(stageKey("acme", "widget", fx.number))
	if !ok || before.Stage != stage {
		fx.t.Fatalf("%s: record before the pass = %+v (tracked %v), want %v", step, before, ok, stage)
	}
	rec, writes := fx.stagePass(reason, laneErr)
	if rec.Stage != before.Stage || rec.Reason != before.Reason || len(writes) != 0 {
		fx.t.Fatalf("%s: lane reported %q (error %v); record stage=%v reason=%q, stage label writes %v; want %v under %q and no write", step, reason, laneErr, rec.Stage, rec.Reason, writes, before.Stage, before.Reason)
	}
}

var errQueueRead504 = errors.New("POST https://api.github.com/graphql: 504 Gateway Timeout")

// A remembered queue-method refusal on the head the lane evaluated outlives a
// failed queue read: the pass reports the refusal, with no error, and the PR
// stays at 085 with no label written. That holds once the refusal's 30-minute
// recheck is due as well, and when the recheck's own method read is the read
// that fails.
func TestNativeQueueReadErrorKeepsMethodPark(t *testing.T) {
	fx := newQueueParkFixture(t, 20401, true)
	fx.parkAtMethodRefusal()

	fx.clock.advance(3 * time.Minute)
	fx.queue.readErr = errQueueRead504
	reason, err := fx.sweep(nil)
	if reason != nativeQueueReasonMethod || err != nil {
		t.Fatalf("queue read failed: reason=%q error=%v, want the remembered %q and no error", reason, err, nativeQueueReasonMethod)
	}
	fx.wantStageKept("queue read failed", reason, err, stagelabels.NeedsDecision)

	fx.clock.advance(mergeRefusalRecheck)
	if reason, err = fx.sweep(nil); reason != nativeQueueReasonMethod || err != nil {
		t.Fatalf("queue read failed with the recheck due: reason=%q error=%v, want %q and no error", reason, err, nativeQueueReasonMethod)
	}
	fx.wantStageKept("queue read failed with the recheck due", reason, err, stagelabels.NeedsDecision)

	fx.queue.readErr = nil
	fx.queue.methodErr = errQueueRead504
	reads := fx.queue.methodReads
	if reason, err = fx.sweep(nil); reason != nativeQueueReasonMethod || err != nil || fx.queue.methodReads != reads+1 {
		t.Fatalf("method recheck failed: reason=%q error=%v method reads=%d (was %d), want a recheck and %q with no error", reason, err, fx.queue.methodReads, reads, nativeQueueReasonMethod)
	}
	fx.wantStageKept("method recheck failed", reason, err, stagelabels.NeedsDecision)
	if fx.queue.enqueues != 0 {
		t.Fatalf("enqueues=%d, want none: the queue still refuses the head", fx.queue.enqueues)
	}
}

// A remembered merge-queue rejection of the head outlives a failed queue
// read the same way: a first rejection keeps 100, a repeated one keeps 085.
func TestNativeQueueReadErrorKeepsRejectedStage(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20402, false)
		if reason, err := fx.sweep(nil); err != nil || !strings.HasPrefix(reason, nativeQueueReason) {
			t.Fatalf("enqueue: reason=%q error=%v", reason, err)
		}
		removeFromQueue(fx.queue, "removal1", mergeQueueBotLogin, "Bot")
		fx.clock.advance(time.Minute)
		reason, err := fx.sweep(nil)
		if reason != nativeQueueReasonRejected || err != nil {
			t.Fatalf("rejected: reason=%q error=%v, want %q", reason, err, nativeQueueReasonRejected)
		}
		if rec, _ := fx.stagePass(reason, err); rec.Stage != stagelabels.MergeQueue {
			t.Fatalf("rejected record = %+v, want 100", rec)
		}

		fx.clock.advance(3 * time.Minute)
		fx.queue.readErr = errQueueRead504
		if reason, err = fx.sweep(nil); reason != nativeQueueReasonRejected || err != nil {
			t.Fatalf("queue read failed: reason=%q error=%v, want the remembered %q and no error", reason, err, nativeQueueReasonRejected)
		}
		fx.wantStageKept("queue read failed", reason, err, stagelabels.MergeQueue)
		if fx.queue.enqueues != 1 {
			t.Fatalf("enqueues=%d, want only the first", fx.queue.enqueues)
		}
	})
	t.Run("rejected repeatedly", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20403, false)
		// The queue failed this head twice on base tip tip1: the mark the
		// lane keeps once the 30-minute retry is spent.
		fx.lane.rememberMergeRefusal(nativeQueueRejectionKey(fx.claim.Repo, fx.number), mergeRefusal{head: "sha", state: nativeQueueRemovalFailedChecks, repeated: true, base: "tip1"})
		reason, err := fx.sweep(nil)
		if reason != nativeQueueReasonRejectedRepeatedly || err != nil {
			t.Fatalf("repeated rejection: reason=%q error=%v, want %q", reason, err, nativeQueueReasonRejectedRepeatedly)
		}
		if rec, _ := fx.stagePass(reason, err); rec.Stage != stagelabels.NeedsDecision {
			t.Fatalf("repeated rejection record = %+v, want 085", rec)
		}

		fx.clock.advance(3 * time.Minute)
		fx.queue.readErr = errQueueRead504
		if reason, err = fx.sweep(nil); reason != nativeQueueReasonRejectedRepeatedly || err != nil {
			t.Fatalf("queue read failed: reason=%q error=%v, want the remembered %q and no error", reason, err, nativeQueueReasonRejectedRepeatedly)
		}
		fx.wantStageKept("queue read failed", reason, err, stagelabels.NeedsDecision)
		if fx.queue.enqueues != 0 {
			t.Fatalf("enqueues=%d, want none", fx.queue.enqueues)
		}
	})
}

// With nothing remembered for the head, a failed read is what it was: the
// read failure with its error, and no refusal remembered for the head, so
// it never parks a PR at 085.
func TestNativeQueueReadErrorWithoutMemoryCreatesNoPark(t *testing.T) {
	fx := newQueueParkFixture(t, 20404, true)
	fx.queue.readErr = errQueueRead504
	reason, err := fx.sweep(nil)
	if reason != nativeQueueReasonRead || err == nil {
		t.Fatalf("reason=%q error=%v, want %q with the error", reason, err, nativeQueueReasonRead)
	}
	if fx.lane.knownNativeQueueMethodRefusal(fx.claim, "sha") || fx.lane.knownNativeQueueRejection(fx.claim.Repo, fx.number, "sha") || fx.queue.methodReads != 0 || fx.queue.enqueues != 0 {
		t.Fatalf("a failed read remembered a refusal or ran on (method reads=%d enqueues=%d), want nothing", fx.queue.methodReads, fx.queue.enqueues)
	}
	rec, writes := fx.stagePass(reason, err)
	if rec.Stage == stagelabels.NeedsDecision || rec.Reason == nativeQueueReasonMethod {
		t.Fatalf("record = %+v (writes %v): a read error parked the PR", rec, writes)
	}
	for _, w := range writes {
		if w == "+"+stagelabels.NeedsDecision.Label() {
			t.Fatalf("stage label writes %v: a read error added the 085 label", writes)
		}
	}

	// A failed read of the queue's method is a read failure too.
	fx.queue.readErr = nil
	fx.queue.methodErr = errQueueRead504
	if reason, err = fx.sweep(nil); reason != nativeQueueReasonRead || err == nil || fx.lane.knownNativeQueueMethodRefusal(fx.claim, "sha") {
		t.Fatalf("method read failed: reason=%q error=%v, want %q with the error and nothing remembered", reason, err, nativeQueueReasonRead)
	}
}

// A refusal or a rejection remembered for another head does not stand in
// for the head the lane evaluated: a pushed head with a failed read is a
// read failure, as before.
func TestNativeQueueReadErrorIgnoresMemoryForAnotherHead(t *testing.T) {
	t.Run("method refusal", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20405, true)
		fx.parkAtMethodRefusal()
		fx.queue.state.HeadRefOid = "sha-pushed"
		fx.claim.Inputs["expect_sha"] = "sha-pushed"
		fx.queue.readErr = errQueueRead504
		if reason, err := fx.sweep(nil); reason != nativeQueueReasonRead || err == nil {
			t.Fatalf("reason=%q error=%v, want %q with the error", reason, err, nativeQueueReasonRead)
		}
		// The next good read re-reads the method for the new head.
		fx.queue.readErr = nil
		reads := fx.queue.methodReads
		if reason, _ := fx.sweep(nil); reason != nativeQueueReasonMethod || fx.queue.methodReads != reads+1 {
			t.Fatalf("new head: reason=%q method reads=%d (was %d), want a re-read", reason, fx.queue.methodReads, reads)
		}
	})
	t.Run("rejection", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20406, false)
		fx.lane.rememberMergeRefusal(nativeQueueRejectionKey(fx.claim.Repo, fx.number), mergeRefusal{head: "sha", state: nativeQueueRemovalFailedChecks, repeated: true, base: "tip1"})
		if reason, err := fx.sweep(nil); reason != nativeQueueReasonRejectedRepeatedly || err != nil {
			t.Fatalf("repeated rejection: reason=%q error=%v, want %q", reason, err, nativeQueueReasonRejectedRepeatedly)
		}
		fx.claim.Inputs["expect_sha"] = "sha-pushed"
		fx.queue.readErr = errQueueRead504
		if reason, err := fx.sweep(nil); reason != nativeQueueReasonRead || err == nil {
			t.Fatalf("reason=%q error=%v, want %q with the error", reason, err, nativeQueueReasonRead)
		}
	})
}

// Two sweeps evaluate the same PR, each followed by its own stage pass (the
// engine's tick pass and the queued sweep) over one sweep memory, and the
// self-authored lane hands the PR off as not its own in each. Once the
// refusal's 30-minute recheck is due, the first sweep re-reads the queue's
// method and the second reads the refreshed mark: both derive 085 under
// native-merge-queue-method and neither writes a stage label. When a person
// switches the queue to MERGE the recheck lets the PR go, and a later failed
// read does not bring the park back.
func TestNativeQueueMethodRecheckKeepsParkAcrossSweeps(t *testing.T) {
	fx := newQueueParkFixture(t, 20407, true)
	fx.parkAtMethodRefusal()
	queued := fx.otherSweep()

	fx.clock.advance(mergeRefusalRecheck + time.Minute)
	reason, err := fx.sweep(nil)
	if reason != nativeQueueReasonMethod || err != nil || fx.queue.methodReads != 2 {
		t.Fatalf("tick pass recheck: reason=%q error=%v method reads=%d, want a re-read reporting %q with no error", reason, err, fx.queue.methodReads, nativeQueueReasonMethod)
	}
	fx.wantStageKept("tick pass recheck", reason, err, stagelabels.NeedsDecision)

	fx.clock.advance(time.Minute)
	reason, err = fx.sweep(queued)
	if reason != nativeQueueReasonMethod || err != nil || fx.queue.methodReads != 2 {
		t.Fatalf("queued sweep: reason=%q error=%v method reads=%d, want the refreshed refusal with no re-read and no error", reason, err, fx.queue.methodReads)
	}
	fx.wantStageKept("queued sweep", reason, err, stagelabels.NeedsDecision)

	// A person switches the queue's method to MERGE: the next recheck
	// enqueues the head and forgets the refusal.
	fx.queue.method = "MERGE"
	fx.clock.advance(mergeRefusalRecheck)
	if reason, err = fx.sweep(queued); err != nil || !strings.HasPrefix(reason, nativeQueueReason+":") || fx.queue.enqueues != 1 {
		t.Fatalf("queue method MERGE: reason=%q error=%v enqueues=%d, want the head queued", reason, err, fx.queue.enqueues)
	}
	fx.queue.readErr = errQueueRead504
	if reason, err = fx.sweep(nil); reason != nativeQueueReasonRead || err == nil {
		t.Fatalf("read failed after the refusal was lifted: reason=%q error=%v, want %q with the error", reason, err, nativeQueueReasonRead)
	}
}

// The remembered answer stands in only when the last good read reported it.
// A refusal or rejection mark the lane still holds for the head is not
// enough: after a person queued the head by hand, or the base's queue was
// turned off, the last good read reported something else, and a failed read
// after it is a read failure.
func TestNativeQueueReadErrorUsesOnlyTheLastGoodReadsAnswer(t *testing.T) {
	t.Run("queued by a person", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20408, false)
		fx.lane.rememberMergeRefusal(nativeQueueRejectionKey(fx.claim.Repo, fx.number), mergeRefusal{head: "sha", state: nativeQueueRemovalFailedChecks, repeated: true, base: "tip1"})
		reason, err := fx.sweep(nil)
		if reason != nativeQueueReasonRejectedRepeatedly || err != nil {
			t.Fatalf("repeated rejection: reason=%q error=%v, want %q", reason, err, nativeQueueReasonRejectedRepeatedly)
		}
		if rec, _ := fx.stagePass(reason, err); rec.Stage != stagelabels.NeedsDecision {
			t.Fatalf("repeated rejection record = %+v, want 085", rec)
		}

		// A maintainer queues the head by hand; the rejection mark stays.
		fx.clock.advance(2 * time.Minute)
		fx.queue.state.IsInMergeQueue = true
		fx.queue.state.MergeQueueEntry = queueEntry("maintainer")
		if reason, err = fx.sweep(nil); err != nil || !strings.HasPrefix(reason, nativeQueueReason+":") {
			t.Fatalf("queued by a person: reason=%q error=%v, want the queued reason", reason, err)
		}
		if rec, _ := fx.stagePass(reason, err); rec.Stage != stagelabels.MergeQueue {
			t.Fatalf("queued record = %+v, want 100", rec)
		}

		fx.clock.advance(2 * time.Minute)
		fx.queue.readErr = errQueueRead504
		if reason, err = fx.sweep(nil); reason != nativeQueueReasonRead || err == nil {
			t.Fatalf("queue read failed: reason=%q error=%v, want %q with the error, not the old rejection", reason, err, nativeQueueReasonRead)
		}
		if rec, writes := fx.stagePass(reason, err); rec.Stage == stagelabels.NeedsDecision {
			t.Fatalf("record = %+v (writes %v): a failed read put the PR back at 085", rec, writes)
		}
	})
	t.Run("queue turned off", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20409, true)
		fx.parkAtMethodRefusal()

		// The base no longer has a merge queue: the lane merges directly,
		// and the probe remembers that for its TTL.
		fx.clock.advance(2 * time.Minute)
		fx.queue.state.IsMergeQueueEnabled = false
		if reason, err := fx.sweep(nil); reason != "" || err != nil {
			t.Fatalf("no queue: reason=%q error=%v, want the direct merge", reason, err)
		}

		// The queue is back; past the probe's TTL the lane reads it again,
		// and the read fails.
		fx.queue.state.IsMergeQueueEnabled = true
		fx.queue.readErr = errQueueRead504
		fx.clock.advance(DefaultNativeMergeQueueProbeTTL)
		if reason, err := fx.sweep(nil); reason != nativeQueueReasonRead || err == nil {
			t.Fatalf("queue read failed: reason=%q error=%v, want %q with the error, not the old refusal", reason, err, nativeQueueReasonRead)
		}
	})
}

// The answer is reused only while fresh (nativeQueueAnswerFresh). When the
// last good read is hours old, or the refusal's method has not been read for
// hours because every recheck failed, a failed read is reported as the read
// failure it is.
func TestNativeQueueReadErrorDoesNotReuseAStaleAnswer(t *testing.T) {
	t.Run("last good read hours old", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20410, true)
		fx.parkAtMethodRefusal()
		fx.clock.advance(3 * time.Hour)
		fx.queue.readErr = errQueueRead504
		if reason, err := fx.sweep(nil); reason != nativeQueueReasonRead || err == nil {
			t.Fatalf("reason=%q error=%v, want %q with the error", reason, err, nativeQueueReasonRead)
		}
	})
	t.Run("method unread for hours", func(t *testing.T) {
		fx := newQueueParkFixture(t, 20411, true)
		fx.parkAtMethodRefusal()
		fx.clock.advance(3 * time.Hour)
		fx.queue.methodErr = errQueueRead504
		reads := fx.queue.methodReads
		if reason, err := fx.sweep(nil); reason != nativeQueueReasonRead || err == nil || fx.queue.methodReads != reads+1 {
			t.Fatalf("method recheck failed: reason=%q error=%v method reads=%d (was %d), want a recheck reported as %q with the error", reason, err, fx.queue.methodReads, reads, nativeQueueReasonRead)
		}
		fx.queue.readErr = errQueueRead504
		if reason, err := fx.sweep(nil); reason != nativeQueueReasonRead || err == nil {
			t.Fatalf("queue read failed after it: reason=%q error=%v, want %q with the error", reason, err, nativeQueueReasonRead)
		}
	})
}
