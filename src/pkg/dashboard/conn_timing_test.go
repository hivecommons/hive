package dashboard

// Connection-level timing for the request log (hivecommons/hive#28839): a
// slow spell's wait lands in front of the handlers, where duration_ms cannot
// see it. These tests pin the three things the spell diagnosis leans on:
// the queue_ms/accept_ms fields and their first-request-only rule, the
// Server-Timing queue metric, and the proxy request id that joins the hive's
// records to the gateway's.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/logread"
)

// TestConnQueueWait pins the field rules without a listener: no timing in the
// context (the Handler() chain), a connection's first request (queue and
// accept), a reused connection (queue only) and a connection that has read
// nothing yet (nothing).
func TestConnQueueWait(t *testing.T) {
	handlerStart := time.Now()
	for _, tc := range []struct {
		name      string
		ctx       context.Context
		wantOK    bool
		wantFirst bool
	}{
		{name: "no timing in context", ctx: context.Background()},
		{
			name: "first request on a connection",
			ctx: func() context.Context {
				ct := &connTiming{newAt: handlerStart.Add(-30 * time.Millisecond)}
				ct.activeNanos.Store(handlerStart.Add(-5 * time.Millisecond).UnixNano())
				ct.requests.Store(1)
				return context.WithValue(context.Background(), connTimingKey{}, ct)
			}(),
			wantOK:    true,
			wantFirst: true,
		},
		{
			name: "reused connection",
			ctx: func() context.Context {
				ct := &connTiming{newAt: handlerStart.Add(-10 * time.Second)}
				ct.activeNanos.Store(handlerStart.Add(-5 * time.Millisecond).UnixNano())
				ct.requests.Store(2)
				return context.WithValue(context.Background(), connTimingKey{}, ct)
			}(),
			wantOK: true,
		},
		{
			name: "connection has read nothing",
			ctx: func() context.Context {
				return context.WithValue(context.Background(), connTimingKey{}, &connTiming{newAt: time.Now()})
			}(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queue, accept, hasAccept, ok := connQueueWait(tc.ctx, handlerStart)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if queue < 0 || queue > time.Second {
				t.Errorf("queue = %v, want within [0, 1s]", queue)
			}
			if tc.wantFirst {
				if !hasAccept {
					t.Fatal("hasAccept = false, want true on a connection's first request")
				}
				if accept < queue {
					t.Errorf("accept = %v, want >= queue %v (accept happened first)", accept, queue)
				}
				return
			}
			if hasAccept {
				t.Error("hasAccept = true, want false on a reused connection")
			}
		})
	}
}

// TestBoundedProxyRequestID: the id is a join key the gateway overwrites on
// forwarded requests, but a client that reaches the API port directly can
// forge one, so only the proxy's 16-hex shape is ever written down.
func TestBoundedProxyRequestID(t *testing.T) {
	for _, tc := range []struct {
		header, want string
	}{
		{"abcdef0123456789", "abcdef0123456789"},
		{"ABCDEF0123456789", ""},  // not lowercase hex
		{"abcdef012345678", ""},   // too short
		{"abcdef01234567890", ""}, // too long
		{"zzzzzzzzzzzzzzzz", ""},
		{"", ""},
	} {
		r, err := http.NewRequest(http.MethodGet, "/api/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.header != "" {
			r.Header.Set("X-Hive-Request-Id", tc.header)
		}
		if got := boundedProxyRequestID(r); got != tc.want {
			t.Errorf("boundedProxyRequestID(%q) = %q, want %q", tc.header, got, tc.want)
		}
	}
}

// connTimingTestServer serves the Start() handler chain — observeRequests
// outside withServerTiming, so both the request log fields and the
// Server-Timing queue metric are live — on a real listener with the
// ConnState/ConnContext timing hooks, the way Start() wires them.
func connTimingTestServer(t *testing.T) string {
	t.Helper()
	useOutputLogDir(t)
	s := NewServerWithAuth(0, requestLogTestToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.openRequestLog()
	if s.requestLog == nil {
		t.Fatal("openRequestLog left the request log closed")
	}
	s.mux.HandleFunc("GET /api/ct/plain", func(w http.ResponseWriter, r *http.Request) {
		jsonResponse(w, map[string]string{"ok": "yes"})
	})
	handler := s.observeRequests(s.withServerTiming(s.withHostedGatewayPassthrough(s.noIndex(s.authenticatedMux()))))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:     handler,
		ConnState:   observeConnState,
		ConnContext: connTimingContext,
	}
	go func() { _ = srv.Serve(&timingListener{Listener: ln}) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String()
}

// connTimingRecord is the slice of the request record these tests assert on;
// the pointer fields tell a recorded 0.0 from a field that is not there.
type connTimingRecord struct {
	Path      string   `json:"path"`
	QueueMS   *float64 `json:"queue_ms"`
	AcceptMS  *float64 `json:"accept_ms"`
	RequestID string   `json:"request_id"`
}

// readConnTimingRecords reads the requests source's raw lines and keeps only
// the fields under test, so a recorded 0.0 stays distinguishable from a field
// the record never carried.
func readConnTimingRecords(t *testing.T) map[string]connTimingRecord {
	t.Helper()
	res := logread.Read(logread.Request{Source: logread.SourceRequests, Lines: logread.MaxLines}, logread.Options{OutputDir: outputLogDir()})
	if res.Status != logread.StatusOK {
		t.Fatalf("requests source: %s (%s)", res.Status, res.Reason)
	}
	out := map[string]connTimingRecord{}
	for _, line := range res.Lines {
		var c connTimingRecord
		if err := json.Unmarshal([]byte(line.Text), &c); err != nil {
			t.Fatalf("request record %q: %v", line.Text, err)
		}
		out[c.Path] = c
	}
	return out
}

// TestRequestLogRecordsPreHandlerWait: over a real listener with the timing
// hooks, a connection's first request carries queue_ms AND accept_ms, a
// request reusing that connection carries queue_ms only, and the gateway's
// request id joins when it has the proxy's shape (a forged id is not written
// down). The Server-Timing header carries the same queue wait for a live
// spot check.
func TestRequestLogRecordsPreHandlerWait(t *testing.T) {
	base := connTimingTestServer(t)

	// One client, one pooled connection: the second request reuses it.
	client := &http.Client{Transport: &http.Transport{MaxIdleConns: 1, MaxIdleConnsPerHost: 1}}
	get := func(target, requestID string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, base+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+requestLogTestToken)
		if requestID != "" {
			req.Header.Set("X-Hive-Request-Id", requestID)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}

	// Distinct query keys, because the record keeps the key and drops the
	// value: ?first=1, ?forged=1 and ?second=1 read back as three paths.
	first := get("/api/ct/plain?first=1", "abcdef0123456789")
	if st := first.Header.Get("Server-Timing"); !strings.Contains(st, "app;dur=") || !strings.Contains(st, "queue;dur=") {
		t.Errorf("first response Server-Timing = %q, want both app;dur and queue;dur", st)
	}
	get("/api/ct/plain?forged=1", "not-a-proxy-id")
	// The second request rides the same keep-alive connection.
	get("/api/ct/plain?second=1", "")

	records := readConnTimingRecords(t)
	firstRec, ok := records["/api/ct/plain?first="]
	if !ok {
		t.Fatalf("no record for the first request in %v", records)
	}
	if firstRec.QueueMS == nil {
		t.Error("first request: no queue_ms, want the pre-handler wait recorded")
	} else if *firstRec.QueueMS < 0 {
		t.Errorf("first request: queue_ms = %v, want >= 0", *firstRec.QueueMS)
	}
	if firstRec.AcceptMS == nil {
		t.Error("first request: no accept_ms, want the accept-to-handler wait on a connection's first request")
	} else if *firstRec.AcceptMS < 0 {
		t.Errorf("first request: accept_ms = %v, want >= 0", *firstRec.AcceptMS)
	}
	if firstRec.RequestID != "abcdef0123456789" {
		t.Errorf("first request: request_id = %q, want the gateway's id", firstRec.RequestID)
	}

	secondRec, ok := records["/api/ct/plain?second="]
	if !ok {
		t.Fatalf("no record for the second request in %v", records)
	}
	if secondRec.QueueMS == nil {
		t.Error("second request: no queue_ms, want the pre-handler wait recorded")
	}
	if secondRec.AcceptMS != nil {
		t.Errorf("second request: accept_ms = %v, want none on a reused connection", *secondRec.AcceptMS)
	}

	forgedRec, ok := records["/api/ct/plain?forged="]
	if !ok {
		t.Fatalf("no record for the forged-id request in %v", records)
	}
	if forgedRec.RequestID != "" {
		t.Errorf("forged request: request_id = %q, want none recorded", forgedRec.RequestID)
	}
}
