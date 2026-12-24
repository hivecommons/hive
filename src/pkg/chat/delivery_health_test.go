package chat

import (
	"context"
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/deliveryhealth"
)

// namedBackend gives the delivery-health tests a backend name no other test
// in this package records under, so the process-wide registry entry is theirs.
type namedBackend struct {
	flakyBackend
	name string
}

func (b *namedBackend) Name() string { return b.name }

func findDelivery(name string) (deliveryhealth.Backend, bool) {
	for _, b := range deliveryhealth.Snapshot() {
		if b.Path == deliveryhealth.PathChat && b.Backend == name {
			return b, true
		}
	}
	return deliveryhealth.Backend{}, false
}

// A dropped chunk used to leave only a Warn line (hivecommons/hive#26056);
// it must now count as dropped and a later success must reset the streak.
func TestSendChunk_RecordsDeliveryHealth(t *testing.T) {
	deliveryhealth.Reset()
	t.Cleanup(deliveryhealth.Reset)
	backend := &namedBackend{name: "delivery-health-send", flakyBackend: flakyBackend{script: []error{errors.New("403 forbidden")}}}
	s := newDrainService(backend, 0)
	ctx := context.Background()

	s.sendChunk(ctx, "dropped")
	got, ok := findDelivery(backend.name)
	if !ok || got.Counts[deliveryhealth.OutcomeDropped] != 1 || got.SendFailureStreak != 1 {
		t.Fatalf("after drop: ok=%v %+v", ok, got)
	}

	s.sendChunk(ctx, "delivered")
	got, _ = findDelivery(backend.name)
	if got.Counts[deliveryhealth.OutcomeSent] != 1 || got.SendFailureStreak != 0 || got.LastSent.IsZero() {
		t.Fatalf("after success: %+v", got)
	}
}

func TestEnqueue_QueueFullRecordsDeliveryHealth(t *testing.T) {
	deliveryhealth.Reset()
	t.Cleanup(deliveryhealth.Reset)
	backend := &namedBackend{name: "delivery-health-queue"}
	s := newDrainService(backend, 0)
	// No drain loop: fill the queue, then one more is dropped at enqueue.
	for i := 0; i < cap(s.msgQueue); i++ {
		s.enqueue("fill")
	}
	s.enqueue("overflow")
	got, ok := findDelivery(backend.name)
	if !ok || got.Counts[deliveryhealth.OutcomeQueueFull] != 1 {
		t.Fatalf("queue_full not recorded: ok=%v %+v", ok, got)
	}
}
