package escalate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

// waitOutcome reads the addressed send's outcome or fails the test.
func waitOutcome(t *testing.T, done <-chan Outcome) Outcome {
	t.Helper()
	select {
	case o := <-done:
		return o
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for DispatchTo's done callback")
		return Outcome{}
	}
}

// DispatchTo addresses one sink, even one whose severity floor would drop a
// fan-out Dispatch of the same event.
func TestDispatchToBypassesSeverityRouting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := NewDispatcher(ctx, nil, nil)
	low := &fakeSink{name: SinkNtfy}
	high := &fakeSink{name: SinkPushover}
	d.Register(low, SeverityInfo, 4)
	d.Register(high, SeverityPage, 4)

	done := make(chan Outcome, 1)
	d.DispatchTo(SinkPushover, Event{Severity: SeverityDecision, Title: "targeted"}, func(o Outcome) { done <- o })

	o := waitOutcome(t, done)
	if !o.Delivered || o.Err != nil {
		t.Fatalf("outcome = %+v, want delivered", o)
	}
	if o.Sink != SinkPushover {
		t.Fatalf("outcome sink = %q, want %q", o.Sink, SinkPushover)
	}
	if got := high.count(); got != 1 {
		t.Fatalf("pushover deliveries = %d, want 1", got)
	}
	if got := low.count(); got != 0 {
		t.Fatalf("ntfy deliveries = %d, want 0: an addressed send must reach one sink only", got)
	}
}

func TestDispatchToReportsDeliveryFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := NewDispatcher(ctx, nil, nil)
	d.backoff = nil // one attempt, no retry wait
	sink := &fakeSink{name: SinkNtfy, fail: 1}
	d.Register(sink, SeverityInfo, 4)

	done := make(chan Outcome, 1)
	d.DispatchTo(SinkNtfy, Event{Severity: SeverityInfo, Title: "fails"}, func(o Outcome) { done <- o })

	o := waitOutcome(t, done)
	if o.Delivered {
		t.Fatalf("outcome = %+v, want not delivered", o)
	}
	if o.Err == nil {
		t.Fatal("outcome error = nil, want the sink's failure")
	}
}

func TestDispatchToUnknownSinkFails(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := NewDispatcher(ctx, nil, nil)
	d.Register(&fakeSink{name: SinkNtfy}, SeverityInfo, 4)

	done := make(chan Outcome, 1)
	d.DispatchTo("carrier-pigeon", Event{Severity: SeverityInfo, Title: "nowhere"}, func(o Outcome) { done <- o })

	o := waitOutcome(t, done)
	if o.Delivered || !errors.Is(o.Err, ErrSinkNotRegistered) {
		t.Fatalf("outcome = %+v, want ErrSinkNotRegistered", o)
	}
}

func TestDispatchToStoppedDispatcherDrops(t *testing.T) {
	d := NewDispatcher(context.Background(), nil, nil)
	d.Register(&fakeSink{name: SinkNtfy}, SeverityInfo, 4)
	d.Stop()

	done := make(chan Outcome, 1)
	d.DispatchTo(SinkNtfy, Event{Severity: SeverityInfo, Title: "late"}, func(o Outcome) { done <- o })

	o := waitOutcome(t, done)
	if o.Delivered || !errors.Is(o.Err, ErrDispatcherStopped) {
		t.Fatalf("outcome = %+v, want ErrDispatcherStopped", o)
	}
}

func TestDispatchToNilDispatcherFails(t *testing.T) {
	var d *Dispatcher
	done := make(chan Outcome, 1)
	d.DispatchTo(SinkNtfy, Event{Severity: SeverityInfo, Title: "none"}, func(o Outcome) { done <- o })

	o := waitOutcome(t, done)
	if o.Delivered || !errors.Is(o.Err, ErrDispatcherUnavailable) {
		t.Fatalf("outcome = %+v, want ErrDispatcherUnavailable", o)
	}
}

// Dispatch keeps fanning out by severity: a page-floor sink never sees a
// decision event, and every sink that admits it does.
func TestDispatchFanOutUnchanged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := NewDispatcher(ctx, nil, nil)
	low := &fakeSink{name: SinkNtfy}
	high := &fakeSink{name: SinkPushover}
	d.Register(low, SeverityInfo, 4)
	d.Register(high, SeverityPage, 4)

	d.Dispatch(Event{Severity: SeverityDecision, Title: "fan out"})

	testutil.Eventually(t, 2*time.Second, func() bool { return low.count() == 1 }, "ntfy delivery")
	if got := low.count(); got != 1 {
		t.Fatalf("ntfy deliveries = %d, want 1", got)
	}
	if got := high.count(); got != 0 {
		t.Fatalf("pushover deliveries = %d, want 0: severity routing must be unchanged", got)
	}
}
