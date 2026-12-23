package discord

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/chat"
	"github.com/hivecommons/hive/pkg/deliveryhealth"
)

func discordDeliveryEntry() (deliveryhealth.Backend, bool) {
	for _, b := range deliveryhealth.Snapshot() {
		if b.Path == deliveryhealth.PathChat && b.Backend == "discord" {
			return b, true
		}
	}
	return deliveryhealth.Backend{}, false
}

// A revoked token logs one Error then Debug forever; the delivery-health
// registry must keep reporting the rejection so /metrics and the health
// check turn red (hivecommons/hive#26056), and stopping the loop must not
// clear it (hivecommons/hive#26339). Not parallel: the registry is
// process-wide and other poll-loop tests record "discord" failures too.
//
// The server scripts the loop: it rejects the first polls, then holds the next
// one open. Polls are sequential, so once the held one arrives every rejection
// has been recorded, and cancelling then always interrupts a poll in flight.
func TestPollLoop_AuthRejectionRecordedInDeliveryHealth(t *testing.T) {
	const rejectedPolls = 2

	deliveryhealth.Reset()
	t.Cleanup(deliveryhealth.Reset)

	var polls atomic.Int32
	inFlight := make(chan struct{})
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := polls.Add(1); n > rejectedPolls {
			if n == rejectedPolls+1 {
				close(inFlight)
			}
			<-release
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"401: Unauthorized","code":0}`))
	}))
	defer ts.Close()
	defer close(release)

	b := newTestBot(ts, "ch")
	b.pollInterval = time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Listen(ctx, func(chat.Message) {})
	}()

	select {
	case <-inFlight:
	case <-time.After(3 * time.Second):
		t.Fatal("poll loop did not keep polling past the first logged auth rejection")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Listen did not stop after context cancellation")
	}

	e, _ := discordDeliveryEntry()
	if got := e.Counts[deliveryhealth.OutcomePollAuthRejected]; got != rejectedPolls {
		t.Fatalf("auth rejections counted = %d, want %d: %+v", got, rejectedPolls, e)
	}
	if got := e.Counts[deliveryhealth.OutcomePollFailed]; got != 0 {
		t.Fatalf("stopping the loop was counted as %d failed poll(s): %+v", got, e)
	}
	if e.AuthRejectedSince.IsZero() {
		t.Fatalf("auth rejection not held: %+v", e)
	}
	if st, _ := deliveryhealth.Grade(e); st != "fail" {
		t.Fatalf("grade = %s, want fail", st)
	}
}
