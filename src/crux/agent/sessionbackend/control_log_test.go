package sessionbackend

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// testLogger returns a logger whose records land in buf, at Debug so nothing
// the tests assert on is filtered.
func testLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// TestAcceptLogLimiter pins the rate limit on accept-failure records: the
// first failure logs, an identical one within the interval does not, a
// different one does, and the identical one logs again once the interval
// has passed.
func TestAcceptLogLimiter(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var l acceptLogLimiter
	if !l.allow(errors.New("fd exhaustion"), base) {
		t.Fatal("the first failure must log")
	}
	if l.allow(errors.New("fd exhaustion"), base.Add(time.Second)) {
		t.Fatal("an identical failure inside the interval must not log")
	}
	if !l.allow(errors.New("fd exhaustion"), base.Add(acceptErrLogInterval)) {
		t.Fatal("an identical failure past the interval must log again")
	}
	if !l.allow(errors.New("something else"), base.Add(acceptErrLogInterval+time.Second)) {
		t.Fatal("a different failure must log")
	}
	if l.allow(errors.New("something else"), base.Add(acceptErrLogInterval+2*time.Second)) {
		t.Fatal("the new failure must be rate-limited like the old one")
	}
}

// failingListener hands accept a persistent error, like a socket out of
// descriptors would, and net.ErrClosed once it is stopped.
type failingListener struct {
	mu     sync.Mutex
	closed bool
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, net.ErrClosed
	}
	return nil, errors.New("accept: out of descriptors")
}

func (l *failingListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	return nil
}

func (l *failingListener) Addr() net.Addr { return nil }

// TestAcceptLogsPersistentFailureOnce is the crux#441 accept loop: a socket
// that refuses every connection leaves one Warn record per interval — with
// the cause attached, so fd exhaustion is diagnosable — not one per 50ms
// retry, and stops without a record when it is closed.
func TestAcceptLogsPersistentFailureOnce(t *testing.T) {
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Control{
		session: &scriptedSession{}, kind: KindTmux, path: "dead.sock",
		ln: &failingListener{}, logger: testLogger(&buf), ctx: ctx, cancel: cancel,
	}
	c.wg.Add(1)
	done := make(chan struct{})
	go func() { defer close(done); c.accept() }()
	// Enough retries to flood an unbounded loop well past one record.
	time.Sleep(250 * time.Millisecond)
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	<-done
	if n := bytes.Count(buf.Bytes(), []byte("accepting failed")); n != 1 {
		t.Fatalf("%d accept-failure records in 250ms of retries; want 1:\n%s", n, buf.String())
	}
	if !bytes.Contains(buf.Bytes(), []byte("out of descriptors")) {
		t.Fatalf("the record carries no cause:\n%s", buf.String())
	}
}

// TestHandleLogsUnreadableRequest: a request line past the 8 MiB bound fails
// to scan and leaves a Warn record — until crux#441 the connection was
// dropped with no server-side trace.
func TestHandleLogsUnreadableRequest(t *testing.T) {
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Control{
		session: &scriptedSession{}, kind: KindTmux, path: "big.sock",
		logger: testLogger(&buf), ctx: ctx, cancel: cancel,
	}
	client, srv := net.Pipe()
	written := make(chan struct{})
	go func() {
		defer close(written)
		defer client.Close()
		// One line, no newline, past maxRequest: the scanner gives up.
		big := make([]byte, maxRequest+1024)
		for i := range big {
			big[i] = 'x'
		}
		_, _ = client.Write(big)
	}()
	c.handle(srv)
	srv.Close()
	<-written
	if !bytes.Contains(buf.Bytes(), []byte("reading request failed")) {
		t.Fatalf("no record of the unreadable request:\n%s", buf.String())
	}
}

// TestHandleLogsUndeliveredReply: a client that sends a request and closes
// without reading leaves a Warn record for the reply it never got.
func TestHandleLogsUndeliveredReply(t *testing.T) {
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Control{
		session: &scriptedSession{}, kind: KindTmux, path: "gone.sock",
		logger: testLogger(&buf), ctx: ctx, cancel: cancel,
	}
	client, srv := net.Pipe()
	go func() {
		// net.Pipe is synchronous: the Write returns once handle has scanned
		// the request, so closing here races nothing.
		_, _ = client.Write([]byte("{\"op\":\"info\"}\n"))
		client.Close()
	}()
	c.handle(srv)
	srv.Close()
	if !bytes.Contains(buf.Bytes(), []byte("writing reply failed")) {
		t.Fatalf("no record of the undelivered reply:\n%s", buf.String())
	}
}

// TestHandleStaysSilentOnProbe: a client that connects and closes without
// sending anything — the existence probe ServeControl dials on EADDRINUSE —
// scans to EOF and must not leave a record.
func TestHandleStaysSilentOnProbe(t *testing.T) {
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Control{
		session: &scriptedSession{}, kind: KindTmux, path: "probe.sock",
		logger: testLogger(&buf), ctx: ctx, cancel: cancel,
	}
	client, srv := net.Pipe()
	client.Close()
	c.handle(srv)
	srv.Close()
	if buf.Len() != 0 {
		t.Fatalf("a bare connection left records:\n%s", buf.String())
	}
}

// TestStopLogsControlSocketStop: the socket's stop is the one lifecycle
// record the control surface itself owns (crux#441).
func TestStopLogsControlSocketStop(t *testing.T) {
	var buf bytes.Buffer
	dir := shortDir(t)
	c, err := ServeControl(&scriptedSession{}, KindTmux, dir, WithControlLogger(testLogger(&buf)))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("control socket stopped")) {
		t.Fatalf("no record of the socket stopping:\n%s", buf.String())
	}
}

// TestControlMetricsRecordBoundedAttributes: the counters export one request
// count per bounded op — never a client-supplied op string verbatim — and a
// bare accept-failure count.
// distinctOf builds a Distinct key; NewSet returns a value and Equivalent has a
// pointer receiver in this otel version, so it cannot be chained.
func distinctOf(kvs ...attribute.KeyValue) attribute.Distinct {
	set := attribute.NewSet(kvs...)
	return set.Equivalent()
}

func TestControlMetricsRecordBoundedAttributes(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m := newControlMetrics(mp.Meter(controlInstrumentationName))

	m.recordRequest(context.Background(), "info")
	m.recordRequest(context.Background(), "capture")
	m.recordRequest(context.Background(), "capture")
	m.recordRequest(context.Background(), "drop table sessions") // bounded to other
	m.recordAcceptError(context.Background())

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := map[string]map[attribute.Distinct]int64{
		controlRequestsMetric: {
			distinctOf(attrOp.String("info")):         1,
			distinctOf(attrOp.String("capture")):      2,
			distinctOf(attrOp.String(controlOpOther)): 1,
		},
		controlAcceptErrorsMetric: {
			distinctOf(): 1,
		},
	}
	seen := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, metric := range sm.Metrics {
			seen[metric.Name] = true
			sum, ok := metric.Data.(metricdata.Sum[int64])
			if !ok {
				t.Errorf("%s is %T, want a sum", metric.Name, metric.Data)
				continue
			}
			if !sum.IsMonotonic {
				t.Errorf("%s is not monotonic", metric.Name)
			}
			for _, dp := range sum.DataPoints {
				if got, ok := want[metric.Name][dp.Attributes.Equivalent()]; !ok || got == 0 {
					t.Errorf("%s point %v unexpected", metric.Name, dp.Attributes.ToSlice())
				} else if dp.Value != got {
					t.Errorf("%s point %v = %d, want %d", metric.Name, dp.Attributes.ToSlice(), dp.Value, got)
				}
			}
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("%s not exported", name)
		}
	}
}

// TestBoundedOp keeps the op attribute a fixed set: anything a client sends
// that is not one of the protocol's ops folds onto other.
func TestBoundedOp(t *testing.T) {
	for op, want := range map[string]string{
		"info": "info", "type": "type", "keys": "keys", "capture": "capture",
		"pipe": "pipe", "attach": "attach",
		"": "other", "INFO": "other", "exploit attempt": "other",
	} {
		if got := boundedOp(op); got != want {
			t.Errorf("boundedOp(%q) = %q, want %q", op, got, want)
		}
	}
}
