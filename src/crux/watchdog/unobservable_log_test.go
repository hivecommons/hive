package watchdog

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
)

// A probe timeout under host load is expected, and the agent is skipped for
// the sweep. Warning on every sweep tripped the self-reporter
// (hivecommons/hive#23690); the WARN must fire once per window, and afresh
// after Observe recovers and fails again.
func TestUnobservableWarnedOncePerWindow(t *testing.T) {
	clock := newFakeClock()
	fleet := newFakeFleet("sec-check")
	fleet.obsErr["sec-check"] = errors.New("tmux capture-pane: context deadline exceeded")
	buf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	r := New(fastSettings(), fleet, newFakeAlerter(), logger, WithClock(clock.Now))

	const warnLine = `msg="watchdog: agent unobservable"`
	for i := 0; i < 10; i++ {
		r.Tick(context.Background())
		clock.Advance(10 * time.Second)
	}
	if got := buf.count(warnLine); got != 1 {
		t.Fatalf("10 unobservable sweeps logged %d WARNs, want 1", got)
	}

	clock.Advance(unobservableRelogInterval)
	r.Tick(context.Background())
	if got := buf.count(warnLine); got != 2 {
		t.Fatalf("after the relog window: %d WARNs, want 2", got)
	}

	// Recovery clears the state: the next failure warns at once.
	fleet.mu.Lock()
	delete(fleet.obsErr, "sec-check")
	fleet.mu.Unlock()
	clock.Advance(10 * time.Second)
	r.Tick(context.Background())
	fleet.mu.Lock()
	fleet.obsErr["sec-check"] = errors.New("tmux capture-pane: context deadline exceeded")
	fleet.mu.Unlock()
	clock.Advance(10 * time.Second)
	r.Tick(context.Background())
	if got := buf.count(warnLine); got != 3 {
		t.Fatalf("a failure after recovery: %d WARNs, want 3", got)
	}
}
