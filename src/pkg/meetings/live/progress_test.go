package live

import (
	"context"
	"testing"
)

// A finished animator acks the replace edit and then closes done, so
// replaceProgress can find both channels ready. It must read the verdict
// first: picking done would report a landed edit as failed and the answer
// would be posted twice (#21620). select picks among ready cases at random,
// so the race is replayed many times to make a regression fail reliably.
func TestReplaceProgressPrefersAckWhenDoneAlsoClosed(t *testing.T) {
	for i := 0; i < 200; i++ {
		p := &researchProgress{
			rid:  "r1",
			stop: make(chan progressStop, 1),
			ack:  make(chan bool, 1),
			done: make(chan struct{}),
		}
		p.ack <- true
		close(p.done)
		s := &session{progress: map[string]*researchProgress{"r1": p}}
		if !s.replaceProgress(context.Background(), "r1", "answer") {
			t.Fatalf("iteration %d: replaceProgress = false with the edit acked, want true", i)
		}
		if _, ok := s.progress["r1"]; ok {
			t.Fatalf("iteration %d: progress entry not removed", i)
		}
	}
}

// An animator that stopped without acking (no message id, edit
// unsupported, or failed) closes done only: the caller must post the answer.
func TestReplaceProgressFalseWhenDoneWithoutAck(t *testing.T) {
	p := &researchProgress{
		rid:  "r1",
		stop: make(chan progressStop, 1),
		ack:  make(chan bool, 1),
		done: make(chan struct{}),
	}
	close(p.done)
	s := &session{progress: map[string]*researchProgress{"r1": p}}
	if s.replaceProgress(context.Background(), "r1", "answer") {
		t.Fatal("replaceProgress = true with no ack, want false")
	}
}
