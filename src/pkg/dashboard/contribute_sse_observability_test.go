package dashboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── Server-side SSE stream observability (hivecommons/hive#26075) ───────────
//
// #6218 made a discarded event visible to the CLIENT it was dropped for (the
// "gap" frame). These tests pin the other half: the drop, and the end of a
// stream, must also be visible to the OPERATOR — as slog lines and as
// hive_sse_* series on /metrics — because a fleet of wedged or silently-dead
// streams otherwise renders stale queue data as current with no server-side
// trace at all.

// syncBuffer is a mutex-guarded bytes.Buffer, for the same reason the SSE
// tests wrap httptest.ResponseRecorder in syncRecorder: the handler goroutine
// writes log records while the test goroutine reads them, and an unsynchronised
// buffer is a data race (#2581 class).
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newCapturingLogger returns a logger writing to a synchronized buffer at
// Debug level, so both the connect (Debug) and termination (WARN) lines are
// captured.
func newCapturingLogger() (*syncBuffer, *slog.Logger) {
	buf := &syncBuffer{}
	return buf, slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// A drop is recorded server-wide, not just on the subscriber the gap frame
// drains: this is the counter /metrics exports as hive_sse_events_dropped_total.
func TestSSEBroadcastCountsServerWideDroppedEvents(t *testing.T) {
	reg := newSSERegistry()
	starved := reg.subscribe()
	healthy := reg.subscribe()
	for i := 0; i < sseSubscriberBuffer; i++ {
		starved.events <- sseEvent{Type: "activity"}
	}
	if got := reg.droppedEvents(); got != 0 {
		t.Fatalf("droppedEvents() = %d before any overflow, want 0", got)
	}

	reg.broadcast(sseEvent{Type: "activity", Activity: &ActivityEntry{Username: "one"}})
	reg.broadcast(sseEvent{Type: "activity", Activity: &ActivityEntry{Username: "two"}})

	if got := reg.droppedEvents(); got != 2 {
		t.Errorf("droppedEvents() = %d after two overflowed broadcasts, want 2 — /metrics would report a healthy stream while events are being discarded", got)
	}
	if got := starved.dropped.Load(); got != 2 {
		t.Errorf("per-subscriber dropped = %d, want 2 (the per-client signal is unchanged)", got)
	}
	if got := len(healthy.events); got != 2 {
		t.Errorf("healthy subscriber received %d events, want 2 (only the slow one is dropped for)", got)
	}
}

// A stream that ends because the browser went away (the routine case) leaves
// one Info log naming the reason and duration, and one client_disconnect count
// behind — the operator-visible record of a stream lifetime. It must not be a
// WARN, which the self-report feed counts as a fault (#27563).
func TestSSEStreamEndLoggedAndCountedOnClientDisconnect(t *testing.T) {
	setupContributeEnv(t)
	logBuf, logger := newCapturingLogger()
	s := NewServer(0, logger)
	s.registerContributeRoutes()
	hub := s.contributeHub

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/events", nil).WithContext(ctx)
	rec := newSyncRecorder()

	done := make(chan struct{})
	go func() {
		s.handleContributeEvents(rec, req)
		close(done)
	}()
	waitFor(t, func() bool { return hub.sse.count() == 1 }, "subscriber to register")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not exit after client disconnect")
	}

	if got := hub.sse.endCount(sseEndClientDisconnect); got != 1 {
		t.Errorf("endCount(client_disconnect) = %d, want 1 — a routine disconnect must be counted, not just the failure modes", got)
	}
	log := logBuf.String()
	for _, want := range []string{
		"[contribute-sse] subscriber connected",
		"[contribute-sse] stream ended",
		"reason=client_disconnect",
		"duration_ms=",
		`level=INFO msg="[contribute-sse] stream ended"`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("stream termination log missing %q; log:\n%s", want, log)
		}
	}
}

// A stream that dies on a write failure — the "silently dead stream" case the
// issue describes, where until now the connection just ended with no record —
// is counted under write_error and logged as such.
func TestSSEStreamEndCountedAsWriteError(t *testing.T) {
	setupContributeEnv(t)
	logBuf, logger := newCapturingLogger()
	s := NewServer(0, logger)
	s.registerContributeRoutes()
	hub := s.contributeHub

	// failingSSEWriter breaks the very first frame write (the hello), so the
	// handler must tear the stream down as a write failure.
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/events", nil).WithContext(context.Background())
	w := &failingSSEWriter{}

	done := make(chan struct{})
	go func() {
		s.handleContributeEvents(w, req)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not exit after a failed hello write")
	}

	if got := hub.sse.endCount(sseEndWriteError); got != 1 {
		t.Errorf("endCount(write_error) = %d, want 1 — a dead stream must be distinguishable from a routine disconnect", got)
	}
	if got := hub.sse.endCount(sseEndClientDisconnect); got != 0 {
		t.Errorf("endCount(client_disconnect) = %d, want 0 (the client was still there; the WRITE failed)", got)
	}
	log := logBuf.String()
	if !strings.Contains(log, `level=WARN msg="[contribute-sse] stream ended"`) {
		t.Errorf("a write failure must stay at WARN; log:\n%s", log)
	}
	if !strings.Contains(log, "reason=write_error") {
		t.Errorf("stream termination log missing reason=write_error; log:\n%s", log)
	}
}

// failingSSEWriter is an http.ResponseWriter that fails every Write while still
// implementing http.Flusher, so handleContributeEvents accepts it and then hits
// a write failure on its first frame.
type failingSSEWriter struct{}

func (f *failingSSEWriter) Header() http.Header       { return http.Header{} }
func (f *failingSSEWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (f *failingSSEWriter) WriteHeader(int)           {}
func (f *failingSSEWriter) Flush()                    {}

// The gap frame tells the client it is behind; the WARN line is what tells the
// operator. Same scenario as TestSSEHandlerEmitsGapFrameAfterDrops in
// contribute_sse_gap_test.go, asserted on the server side.
func TestSSEGapEmitsServerSideWarnLog(t *testing.T) {
	setupContributeEnv(t)
	logBuf, logger := newCapturingLogger()
	s := NewServer(0, logger)
	s.registerContributeRoutes()
	hub := s.contributeHub

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/events", nil).WithContext(ctx)
	rec := newStallingRecorder()

	done := make(chan struct{})
	go func() {
		s.handleContributeEvents(rec, req)
		close(done)
	}()
	waitFor(t, func() bool { return hub.sse.count() == 1 }, "subscriber to register")
	waitFor(t, func() bool { return strings.Contains(rec.BodyString(), `"hello"`) }, "the hello frame to be written")

	hub.sse.mu.Lock()
	var sub *sseSubscriber
	for candidate := range hub.sse.subs {
		sub = candidate
	}
	hub.sse.mu.Unlock()
	if sub == nil {
		t.Fatal("no subscriber registered")
	}
	// Park the writer mid-frame so the channel stays full while we overflow it
	// (the writer otherwise drains it as fast as we fill it).
	filler := sseEvent{Type: "activity", Activity: &ActivityEntry{Username: "filler"}}
	parked, release := rec.stallNextWrite()
	sub.events <- filler
	select {
	case <-parked:
	case <-time.After(2 * time.Second):
		t.Fatal("the writer never picked up the filler event")
	}
	for len(sub.events) < cap(sub.events) {
		sub.events <- filler
	}
	hub.addActivity("lost-one", "picked up", "contributor", "claude", "sonnet", "", "", "acme/repo#1")
	hub.addActivity("lost-two", "picked up", "contributor", "claude", "sonnet", "", "", "acme/repo#2")
	release()

	waitFor(t, func() bool { return strings.Contains(rec.BodyString(), `"gap"`) }, "a gap frame to be written")

	// The WARN precedes the frame write, so once the frame is in the body the
	// log line is in the buffer.
	log := logBuf.String()
	if !strings.Contains(log, "events discarded") {
		t.Errorf("no server-side WARN for a subscriber falling behind; log:\n%s", log)
	}
	if !strings.Contains(log, "dropped=2") {
		t.Errorf("the gap WARN does not name how many events were discarded; log:\n%s", log)
	}
	if got := hub.sse.droppedEvents(); got != 2 {
		t.Errorf("droppedEvents() = %d after two overflowed broadcasts, want 2", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not exit after cancel")
	}
}

// The /metrics exposition carries the three hive_sse_* series with bounded
// labels: subscriber gauge, dropped-event counter, and stream ends by the fixed
// close-reason enum — every reason present, including at 0, so an alert on a
// failure reason sees a 0 series on a healthy hive rather than an absent one.
func TestWriteSSEMetrics(t *testing.T) {
	reg := newSSERegistry()
	reg.subscribe()
	reg.subscribe()
	reg.recordEnd(sseEndWriteError)
	reg.droppedTotal.Add(7)

	var b strings.Builder
	header := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	writeSSEMetrics(&b, "test-hive", header, &ContributeWSHub{sse: reg})

	for _, want := range []string{
		"# TYPE hive_sse_subscribers gauge",
		`hive_sse_subscribers{hive_id="test-hive"} 2`,
		"# TYPE hive_sse_events_dropped_total counter",
		`hive_sse_events_dropped_total{hive_id="test-hive"} 7`,
		"# TYPE hive_sse_streams_ended_total counter",
		`hive_sse_streams_ended_total{hive_id="test-hive",reason="client_disconnect"} 0`,
		`hive_sse_streams_ended_total{hive_id="test-hive",reason="write_error"} 1`,
		`hive_sse_streams_ended_total{hive_id="test-hive",reason="registry_closed"} 0`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("metrics missing %q\n---\n%s", want, b.String())
		}
	}

	// Nil hub (a metrics-only server without a contribute hub) emits nothing
	// rather than panicking or writing empty series.
	var none strings.Builder
	writeSSEMetrics(&none, "test-hive", header, nil)
	if none.Len() != 0 {
		t.Errorf("nil hub wrote %d bytes, want 0:\n%s", none.Len(), none.String())
	}
}

// End to end: the series appear on the real authenticated /metrics endpoint,
// read from the live registry of the server's contribute hub.
func TestHandleMetricsSSEExposition(t *testing.T) {
	setupContributeEnv(t)
	s := covApiServer(t)
	s.deps.Config.HiveID = "test-hive"
	s.contributeHub.sse.recordEnd(sseEndWriteError)

	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE hive_sse_subscribers gauge",
		`hive_sse_subscribers{hive_id="test-hive"} 0`,
		"# TYPE hive_sse_events_dropped_total counter",
		`hive_sse_events_dropped_total{hive_id="test-hive"} 0`,
		"# TYPE hive_sse_streams_ended_total counter",
		`hive_sse_streams_ended_total{hive_id="test-hive",reason="write_error"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q\n---\n%s", want, body)
		}
	}
}
