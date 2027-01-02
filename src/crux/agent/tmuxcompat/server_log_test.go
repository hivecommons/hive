package tmuxcompat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
	"github.com/hivecommons/hive/crux/telemetry"
)

// testLogger returns a logger whose records land in w, at Debug so nothing
// the tests assert on is filtered.
func testLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// lockedBuffer is a bytes.Buffer safe for the concurrent goroutines a
// server records from: client handlers, session waiters, the accept loop.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// waitContains polls buf for what, the way host.eventually polls a pane.
func waitContains(t *testing.T, buf *lockedBuffer, what string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if strings.Contains(buf.String(), what) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q; records:\n%s", what, buf.String())
		}
	}
}

// TestAcceptLogLimiter pins the rate limit on accept-failure records: the
// first failure records, an identical one within the interval does not, a
// different one does, and the identical one records again once the interval
// has passed (crux#469, the same bound the control socket carries).
func TestAcceptLogLimiter(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var l acceptLogLimiter
	if !l.allow(errors.New("fd exhaustion"), base) {
		t.Fatal("the first failure must record")
	}
	if l.allow(errors.New("fd exhaustion"), base.Add(time.Second)) {
		t.Fatal("an identical failure inside the interval must not record")
	}
	if !l.allow(errors.New("fd exhaustion"), base.Add(acceptErrLogInterval)) {
		t.Fatal("an identical failure past the interval must record again")
	}
	if !l.allow(errors.New("something else"), base.Add(acceptErrLogInterval+time.Second)) {
		t.Fatal("a different failure must record")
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

// TestServeLogsPersistentAcceptFailureOnce is the crux#469 accept loop: a
// socket that refuses every connection leaves one Warn record per interval
// — with the cause attached, so fd exhaustion is diagnosable — not one per
// 50ms retry, and the server's exit leaves an Info record.
func TestServeLogsPersistentAcceptFailureOnce(t *testing.T) {
	buf := &lockedBuffer{}
	ln := &failingListener{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Serve(context.Background(), ln, "dead.sock", fakeBackend{}, WithLogger(testLogger(buf)))
	}()
	// Enough retries to flood an unbounded loop well past one record.
	time.Sleep(250 * time.Millisecond)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	if n := strings.Count(buf.String(), "accepting failed"); n != 1 {
		t.Fatalf("%d accept-failure records in 250ms of retries; want 1:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "out of descriptors") {
		t.Fatalf("the record carries no cause:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "session server: exiting") {
		t.Fatalf("no record of the server exiting:\n%s", buf.String())
	}
}

// newLoggedServer is a Server whose records land in a buffer, built the way
// Serve builds one so the request paths can be driven through net.Pipe
// without a socket.
func newLoggedServer(t *testing.T) (*Server, *lockedBuffer) {
	t.Helper()
	buf := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := &Server{
		path: "test.sock", now: time.Now, ctx: ctx, cancel: cancel,
		sessions: map[string]*session{}, options: map[string]string{},
		env: map[string]string{}, buffers: map[string]string{},
		bindings: map[string]string{}, ln: &failingListener{},
		logger: testLogger(buf),
	}
	return s, buf
}

// serveConn runs s.serve on one end of a net.Pipe and reports when it
// returns.
func serveConn(s *Server, conn net.Conn) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.serve(conn)
	}()
	return done
}

// TestServeLogsRequestFailures covers the four request paths crux#469 found
// silent: a connection that dies before its first byte, a client that is
// not crux-tmux, a line past maxMessage, a line that is not JSON, and a
// reply the client never read. A client that opens a JSON line and closes
// without finishing it stays silent, like the control socket's probe.
func TestServeLogsRequestFailures(t *testing.T) {
	t.Run("dead connection", func(t *testing.T) {
		s, buf := newLoggedServer(t)
		client, srvEnd := net.Pipe()
		done := serveConn(s, srvEnd)
		client.Close() // Peek reads EOF
		<-done
		srvEnd.Close()
		if !strings.Contains(buf.String(), "reading request failed") {
			t.Fatalf("no record of the unreadable request:\n%s", buf.String())
		}
	})
	t.Run("non-JSON client", func(t *testing.T) {
		s, buf := newLoggedServer(t)
		client, srvEnd := net.Pipe()
		done := serveConn(s, srvEnd)
		if _, err := client.Write([]byte("\x1ba")); err != nil {
			t.Fatal(err)
		}
		<-done
		client.Close()
		srvEnd.Close()
		if !strings.Contains(buf.String(), "refusing a non-JSON client") {
			t.Fatalf("no record of the refused client:\n%s", buf.String())
		}
	})
	t.Run("unfinished line stays silent", func(t *testing.T) {
		s, buf := newLoggedServer(t)
		client, srvEnd := net.Pipe()
		done := serveConn(s, srvEnd)
		if _, err := client.Write([]byte("{")); err != nil {
			t.Fatal(err)
		}
		client.Close() // the scanner reads to EOF, not an error
		<-done
		srvEnd.Close()
		if buf.String() != "" {
			t.Fatalf("an abandoned line left records:\n%s", buf.String())
		}
	})
	t.Run("line past maxMessage", func(t *testing.T) {
		s, buf := newLoggedServer(t)
		client, srvEnd := net.Pipe()
		done := serveConn(s, srvEnd)
		big := make([]byte, maxMessage+1024)
		for i := range big {
			big[i] = 'x'
		}
		big[0] = '{'
		go func() { _, _ = client.Write(big) }()
		<-done
		client.Close()
		srvEnd.Close()
		if !strings.Contains(buf.String(), "reading request failed") {
			t.Fatalf("no record of the truncated request:\n%s", buf.String())
		}
	})
	t.Run("bad JSON", func(t *testing.T) {
		s, buf := newLoggedServer(t)
		client, srvEnd := net.Pipe()
		done := serveConn(s, srvEnd)
		if _, err := client.Write([]byte("{oops}\n")); err != nil {
			t.Fatal(err)
		}
		<-done
		client.Close()
		srvEnd.Close()
		if !strings.Contains(buf.String(), "parsing request failed") {
			t.Fatalf("no record of the unparsable request:\n%s", buf.String())
		}
		if strings.Contains(buf.String(), "oops") {
			t.Fatalf("the record carries payload:\n%s", buf.String())
		}
	})
	t.Run("undelivered reply", func(t *testing.T) {
		s, buf := newLoggedServer(t)
		client, srvEnd := net.Pipe()
		done := serveConn(s, srvEnd)
		go func() {
			// net.Pipe is synchronous: the Write returns once serve has
			// scanned the request, so closing here races nothing.
			_, _ = client.Write([]byte("{\"argv\":[\"list-sessions\"]}\n"))
			client.Close()
		}()
		<-done
		srvEnd.Close()
		if !strings.Contains(buf.String(), "writing reply failed") {
			t.Fatalf("no record of the undelivered reply:\n%s", buf.String())
		}
		if !strings.Contains(buf.String(), "command=list-sessions") {
			t.Fatalf("the record names no command:\n%s", buf.String())
		}
	})
}

// startLoggedHost runs a real server on a private socket whose records land
// in a buffer, with clients driven through the runner like newHost's.
// runDir is PLUK_RUN_DIR (a file where a directory is needed makes every
// control socket fail to start).
func startLoggedHost(t *testing.T, runDir string) (*host, *lockedBuffer) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ctm") // short: socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	if runDir == "" {
		runDir = filepath.Join(dir, "pluk")
	}
	t.Setenv("PLUK_RUN_DIR", runDir)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("ENV", "")
	t.Setenv("PS1", "$ ")
	buf := &lockedBuffer{}
	path := filepath.Join(dir, "sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	backend := sessionbackend.Backend(fakeBackend{})
	if b, err := sessionbackend.NewLibghostty(); err == nil {
		backend = b
	}
	go func() {
		_ = Serve(context.Background(), &unlinkingListener{Listener: ln, path: path}, path, backend, WithLogger(testLogger(buf)))
	}()
	h := &host{t: t, path: path, backend: backend, servers: make(chan struct{}, 16)}
	t.Cleanup(func() {
		h.tmux("kill-server")
		os.RemoveAll(dir)
	})
	return h, buf
}

// TestSessionLifecycleLogged: the server records a session's creation (with
// its name and backend) and its ending (with the reason the detached
// clients see), and its own exit — the lifecycle crux#469 found unrecorded.
func TestSessionLifecycleLogged(t *testing.T) {
	h, buf := startLoggedHost(t, "")
	h.must("new-session", "-d", "-s", "hive-a", "sleep 60")
	out := buf.String()
	if !strings.Contains(out, "session created") || !strings.Contains(out, "session=hive-a") {
		t.Fatalf("no record of the session's creation:\n%s", out)
	}
	h.must("kill-session", "-t", "hive-a")
	if out := buf.String(); !strings.Contains(out, "session ended") || !strings.Contains(out, "reason=[exited]") {
		t.Fatalf("no record of the session's ending:\n%s", out)
	}
	waitContains(t, buf, "session server: exiting")
}

// TestServeControlFailureLogged: a session whose control socket never came
// up is indistinguishable from one with a working control surface until
// crux#469; the best-effort failure now leaves a Warn record.
func TestServeControlFailureLogged(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker") // a file where a directory is needed
	if err := os.WriteFile(blocker, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	h, buf := startLoggedHost(t, blocker)
	h.must("new-session", "-d", "-s", "hive-a", "sleep 60")
	if !strings.Contains(buf.String(), "control socket failed to start") {
		t.Fatalf("no record of the missing control socket:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "session=hive-a") {
		t.Fatalf("the record names no session:\n%s", buf.String())
	}
}

// TestServerLoggerFiltersByLevel: the server's stderr logger is leveled and
// CRUX_LOG_LEVEL-filtered the way the crux and crux-session binaries' are;
// warn is the default, so a default deployment sees only the failures.
func TestServerLoggerFiltersByLevel(t *testing.T) {
	t.Setenv(telemetry.LogLevelEnvVar, "")
	var buf bytes.Buffer
	logger := serverLogger(&buf)
	logger.Info("session server: session created")
	logger.Warn("session server: accepting failed; retrying")
	logger.Error("session server: startup failed", "err", errors.New("no backend"))
	out := buf.String()
	if strings.Contains(out, "session created") {
		t.Fatalf("Info passed a warn-level filter:\n%s", out)
	}
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "accepting failed") {
		t.Fatalf("Warn was filtered:\n%s", out)
	}
	if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "startup failed") {
		t.Fatalf("Error was not leveled:\n%s", out)
	}

	t.Setenv(telemetry.LogLevelEnvVar, "info")
	buf.Reset()
	logger = serverLogger(&buf)
	logger.Info("session server: session created")
	if !strings.Contains(buf.String(), "session created") {
		t.Fatalf("Info was filtered at level info:\n%s", buf.String())
	}
}

// TestServerLoggerReportsBadLevel: an unusable CRUX_LOG_LEVEL must not take
// the server down — it is reported on stderr and the default kept.
func TestServerLoggerReportsBadLevel(t *testing.T) {
	t.Setenv(telemetry.LogLevelEnvVar, "loud")
	var buf bytes.Buffer
	serverLogger(&buf).Warn("session server: accepting failed; retrying")
	out := buf.String()
	if !strings.Contains(out, `unknown log level "loud"`) {
		t.Fatalf("the bad level was not reported:\n%s", out)
	}
	if !strings.Contains(out, "accepting failed") {
		t.Fatalf("the default level was not kept:\n%s", out)
	}
}

// TestTmuxMetricsRecordBoundedAttributes: the counters export one count per
// bounded label — a command the fixed table resolves (aliases and prefixes
// fold onto the canonical name), never a client-supplied string verbatim —
// and bare accept-failure and backend-kind counts.
func TestTmuxMetricsRecordBoundedAttributes(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m := newTmuxMetrics(mp.Meter(tmuxInstrumentationName))

	m.recordRequest(context.Background(), "new-session")
	m.recordRequest(context.Background(), "new") // alias folds onto the name
	m.recordRequest(context.Background(), "list-sessions")
	m.recordRequest(context.Background(), "drop table sessions") // bounded to other
	m.recordRequestFailure(context.Background(), "kill-session")
	m.recordRequestFailure(context.Background(), "bogus") // bounded to other
	m.recordSessionCreated(context.Background(), "fake")
	m.recordSessionExited(context.Background(), "fake")
	m.recordAcceptError(context.Background())

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := map[string]map[attribute.Distinct]int64{
		tmuxRequestsMetric: {
			distinctOf(attrCommand.String("new-session")):    2,
			distinctOf(attrCommand.String("list-sessions")):  1,
			distinctOf(attrCommand.String(tmuxCommandOther)): 1,
		},
		tmuxRequestFailuresMetric: {
			distinctOf(attrCommand.String("kill-session")):   1,
			distinctOf(attrCommand.String(tmuxCommandOther)): 1,
		},
		tmuxSessionsCreatedMetric: {
			distinctOf(attrBackend.String("fake")): 1,
		},
		tmuxSessionsExitedMetric: {
			distinctOf(attrBackend.String("fake")): 1,
		},
		tmuxAcceptErrorsMetric: {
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

// TestBoundedCommand keeps the command attribute a fixed set: anything a
// client sends that the command table does not resolve — unknown, empty or
// ambiguous — folds onto other.
func TestBoundedCommand(t *testing.T) {
	for name, want := range map[string]string{
		"new-session": "new-session",
		"new":         "new-session", // alias
		"has":         "has-session", // alias
		"kill-serv":   "kill-server", // unambiguous prefix
		"l":           "other",       // ambiguous prefix
		"":            "other",
		"bogus":       "other",
		"rm -rf /":    "other",
	} {
		if got := boundedCommand(name); got != want {
			t.Errorf("boundedCommand(%q) = %q, want %q", name, got, want)
		}
	}
}

// distinctOf develops a Distinct key; NewSet returns a value and Equivalent
// has a pointer receiver in this otel version, so it cannot be chained.
func distinctOf(kvs ...attribute.KeyValue) attribute.Distinct {
	set := attribute.NewSet(kvs...)
	return set.Equivalent()
}
