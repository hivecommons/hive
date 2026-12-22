package discord

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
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
// check turn red (hivecommons/hive#26056). Not parallel: the registry is
// process-wide and other poll-loop tests record "discord" failures too.
func TestPollLoop_AuthRejectionRecordedInDeliveryHealth(t *testing.T) {
	deliveryhealth.Reset()
	t.Cleanup(deliveryhealth.Reset)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"401: Unauthorized","code":0}`))
	}))
	defer ts.Close()

	b := newTestBot(ts, "ch")
	b.pollInterval = time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Listen(ctx, func(chat.Message) {})
	}()

	testutil.Eventually(t, 3*time.Second, func() bool {
		e, ok := discordDeliveryEntry()
		return ok && e.Counts[deliveryhealth.OutcomePollAuthRejected] >= 2
	}, "expected repeated auth rejections to be counted past the first logged one")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Listen did not stop after context cancellation")
	}

	e, _ := discordDeliveryEntry()
	if e.AuthRejectedSince.IsZero() {
		t.Fatalf("auth rejection not held: %+v", e)
	}
	if st, _ := deliveryhealth.Grade(e); st != "fail" {
		t.Fatalf("grade = %s, want fail", st)
	}
}
