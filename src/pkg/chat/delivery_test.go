package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

func TestDeliveryHealthCountsAndStreaks(t *testing.T) {
	h := newDeliveryHealth("counted")

	h.RecordSendRetry()
	h.RecordSendDrop()
	h.RecordSendDrop()
	h.RecordQueueDrop()
	snap := h.Snapshot()
	if snap.SentTotal != 0 || snap.RetriedTotal != 1 || snap.DroppedTotal != 2 || snap.QueueDroppedTotal != 1 {
		t.Errorf("send tallies = %+v", snap)
	}
	if snap.ConsecutiveSendFailures != 2 {
		t.Errorf("ConsecutiveSendFailures = %d, want 2", snap.ConsecutiveSendFailures)
	}
	if !snap.LastSendSuccess.IsZero() {
		t.Errorf("LastSendSuccess = %v, want zero before a success", snap.LastSendSuccess)
	}

	// A success clears the send streak and stamps the timestamp.
	h.RecordSendSuccess()
	snap = h.Snapshot()
	if snap.SentTotal != 1 || snap.ConsecutiveSendFailures != 0 {
		t.Errorf("after success: %+v", snap)
	}
	if snap.LastSendSuccess.IsZero() {
		t.Error("LastSendSuccess still zero after a success")
	}

	// Poll failures: two plain, one auth-rejected.
	h.RecordPollFailure(false)
	h.RecordPollFailure(false)
	h.RecordPollFailure(true)
	snap = h.Snapshot()
	if snap.PollFailureTotal != 3 || snap.PollAuthFailureTotal != 1 {
		t.Errorf("poll tallies = %+v", snap)
	}
	if snap.ConsecutivePollFailures != 3 {
		t.Errorf("ConsecutivePollFailures = %d, want 3", snap.ConsecutivePollFailures)
	}
	if !snap.PollAuthRejected {
		t.Error("PollAuthRejected = false after an auth-rejected failure")
	}
	if !snap.LastPollSuccess.IsZero() {
		t.Errorf("LastPollSuccess = %v, want zero before a success", snap.LastPollSuccess)
	}

	// A successful poll clears both poll streaks.
	h.RecordPollSuccess()
	snap = h.Snapshot()
	if snap.ConsecutivePollFailures != 0 || snap.PollAuthRejected {
		t.Errorf("after poll success: %+v", snap)
	}
	if snap.LastPollSuccess.IsZero() {
		t.Error("LastPollSuccess still zero after a poll success")
	}
}

func TestDeliveryHealthNilSafe(t *testing.T) {
	var h *DeliveryHealth
	h.RecordSendSuccess()
	h.RecordSendRetry()
	h.RecordSendDrop()
	h.RecordQueueDrop()
	h.RecordPollSuccess()
	h.RecordPollFailure(true)
	if got := (h.Snapshot()); got != (DeliverySnapshot{}) {
		t.Errorf("nil tracker snapshot = %+v, want zero", got)
	}
}

// namedBackend is a Backend whose name the test picks, so registry tests can
// register several distinct backends.
type namedBackend struct{ name string }

func (b *namedBackend) Name() string                                { return b.name }
func (b *namedBackend) Send(string) error                           { return nil }
func (b *namedBackend) SetTopic(string) error                       { return nil }
func (b *namedBackend) Listen(ctx context.Context, _ func(Message)) { <-ctx.Done() }

func TestDeliverySnapshotsRegistry(t *testing.T) {
	resetDeliveryRegistryForTest()
	t.Cleanup(resetDeliveryRegistryForTest)

	sAlpha := NewService(&namedBackend{"alpha"}, Config{}, discardLogger())
	NewService(&namedBackend{"beta"}, Config{}, discardLogger())

	snaps := DeliverySnapshots()
	if len(snaps) != 2 || snaps[0].Backend != "alpha" || snaps[1].Backend != "beta" {
		t.Fatalf("snapshots = %+v, want alpha then beta", snaps)
	}

	// Recording through the service's tracker is visible in the snapshot.
	sAlpha.DeliveryHealth().RecordSendSuccess()
	snaps = DeliverySnapshots()
	if snaps[0].SentTotal != 1 {
		t.Errorf("alpha SentTotal = %d, want 1", snaps[0].SentTotal)
	}

	// A Service rebuilt under the same name replaces the tracker instead of
	// accumulating the previous one's counters.
	NewService(&namedBackend{"alpha"}, Config{}, discardLogger())
	snaps = DeliverySnapshots()
	if len(snaps) != 2 || snaps[0].SentTotal != 0 {
		t.Errorf("after rebuild: %+v, want alpha reset with 2 entries", snaps)
	}
}

func TestDrainLoopRecordsSendOutcomes(t *testing.T) {
	resetDeliveryRegistryForTest()
	t.Cleanup(resetDeliveryRegistryForTest)

	// One dropped chunk: three retryable failures exhaust maxSendAttempts.
	backend := &flakyBackend{script: []error{
		Retryable(errors.New("429"), time.Millisecond),
		Retryable(errors.New("429"), time.Millisecond),
		Retryable(errors.New("429"), time.Millisecond),
	}}
	s := newDrainService(backend, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.drainLoop(ctx)

	s.enqueue("doomed")
	h := s.DeliveryHealth()
	testutil.Eventually(t, 2*time.Second, func() bool {
		return h.Snapshot().DroppedTotal == 1
	}, "drop never recorded")
	snap := h.Snapshot()
	if snap.RetriedTotal != 2 {
		t.Errorf("RetriedTotal = %d, want 2", snap.RetriedTotal)
	}
	if snap.SentTotal != 0 || snap.ConsecutiveSendFailures != 1 {
		t.Errorf("after drop: %+v", snap)
	}
	if !snap.LastSendSuccess.IsZero() {
		t.Error("LastSendSuccess set without a successful send")
	}

	// A successful send after the drop clears the streak.
	drainSettled(t, s, backend)
	testutil.Eventually(t, 2*time.Second, func() bool {
		snap = h.Snapshot()
		return snap.SentTotal == 1 && snap.ConsecutiveSendFailures == 0
	}, "success never recorded")
	if snap.LastSendSuccess.IsZero() {
		t.Error("LastSendSuccess still zero after a successful send")
	}
}

func TestEnqueueRecordsQueueFullDrop(t *testing.T) {
	resetDeliveryRegistryForTest()
	t.Cleanup(resetDeliveryRegistryForTest)

	// No drain loop: every enqueue past the queue capacity drops.
	s := newDrainService(&flakyBackend{}, 0)
	for i := 0; i < 200; i++ {
		s.enqueue("filler")
	}
	if got := s.DeliveryHealth().Snapshot().QueueDroppedTotal; got != 100 {
		t.Errorf("QueueDroppedTotal = %d, want 100", got)
	}
}
