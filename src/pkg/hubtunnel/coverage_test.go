package hubtunnel

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func frame(op byte, id uint32, p []byte) []byte {
	b := make([]byte, 5+len(p))
	b[0] = op
	binary.BigEndian.PutUint32(b[1:5], id)
	copy(b[5:], p)
	return b
}

func wsServer(t *testing.T, h func(*websocket.Conn)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		h(c)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func dialWS(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func drain(c *websocket.Conn) {
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}

// newTestSession returns a session whose peer discards everything it is sent.
func newTestSession(t *testing.T, accept bool, max int) *session {
	t.Helper()
	srv := wsServer(t, drain)
	s := newSession(dialWS(t, srv), 2, max, accept)
	t.Cleanup(s.shutdown)
	return s
}

// runAgainstFrames runs a session against a peer that sends the given raw
// messages and then closes, and returns the finished session.
func runAgainstFrames(t *testing.T, accept bool, max int, frames [][]byte) *session {
	t.Helper()
	srv := wsServer(t, func(c *websocket.Conn) {
		for _, f := range frames {
			if err := c.WriteMessage(websocket.BinaryMessage, f); err != nil {
				return
			}
		}
		_ = c.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	})
	s := newSession(dialWS(t, srv), 2, max, accept)
	ended := make(chan struct{})
	go func() { s.run(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not end")
	}
	return s
}

func TestSessionRunHandlesEveryFrameKind(t *testing.T) {
	big := make([]byte, maxStreamBuffer+1)
	s := runAgainstFrames(t, true, 1, [][]byte{
		{1, 2},                                 // shorter than a header
		frame(opOpen, 1, nil),                  // accepted
		frame(opOpen, 3, nil),                  // over the stream limit
		frame(opData, 99, []byte("x")),         // unknown stream
		frame(opData, 1, []byte("ok")),         // delivered
		frame(opWindow, 1, []byte{0, 0}),       // short window payload
		frame(opWindow, 1, []byte{0, 0, 1, 0}), // +256 credit
		frame(opWindow, 99, []byte{0, 0, 0, 1}),
		frame(opClose, 99, nil),
		frame(opData, 1, big), // exceeds the buffer: stream reset
	})
	st := <-s.accept
	if st.credit != initialWindow+256 {
		t.Fatalf("credit %d", st.credit)
	}
	buf := make([]byte, 8)
	n, err := st.Read(buf)
	if err != nil || string(buf[:n]) != "ok" {
		t.Fatalf("read %q err %v", buf[:n], err)
	}
	if _, err := st.Read(buf); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestSessionIgnoresOpenOnDialingSide(t *testing.T) {
	s := runAgainstFrames(t, false, 4, [][]byte{frame(opOpen, 1, nil)})
	if len(s.streams) != 0 {
		t.Fatalf("stream created on a non-accepting session")
	}
}

func TestSessionClosesStreamWhenAcceptQueueFull(t *testing.T) {
	var frames [][]byte
	for i := 0; i < 17; i++ {
		frames = append(frames, frame(opOpen, uint32(1+2*i), nil))
	}
	s := runAgainstFrames(t, true, 100, frames)
	if len(s.accept) != 16 {
		t.Fatalf("queued %d streams, want 16", len(s.accept))
	}
}

func TestSessionRemoteCloseEndsStream(t *testing.T) {
	s := runAgainstFrames(t, true, 4, [][]byte{frame(opOpen, 1, nil), frame(opClose, 1, nil)})
	st := <-s.accept
	if _, err := st.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestSessionOpenLimitsAndClosure(t *testing.T) {
	s := newTestSession(t, false, 1)
	c, err := s.open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.open(); !errors.Is(err, ErrTooManyStreams) {
		t.Fatalf("want ErrTooManyStreams, got %v", err)
	}
	_ = c.Close()
	s.shutdown()
	if _, err := s.open(); !errors.Is(err, ErrTunnelClosed) {
		t.Fatalf("want ErrTunnelClosed, got %v", err)
	}
}

func TestSessionOpenSendFailureForgetsStream(t *testing.T) {
	s := newTestSession(t, false, 4)
	_ = s.ws.Close()
	if _, err := s.open(); err == nil {
		t.Fatal("open on a dead connection succeeded")
	}
	if len(s.streams) != 0 {
		t.Fatalf("stream leaked after failed open")
	}
}

func TestKeepaliveShutsDownOnWriteFailure(t *testing.T) {
	oldPing := pingIntervalNS.Load()
	pingIntervalNS.Store(int64(5 * time.Millisecond))
	defer pingIntervalNS.Store(oldPing)
	s := newTestSession(t, false, 4)
	_ = s.ws.Close()
	go s.keepalive()
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		t.Fatal("keepalive did not end the session after a failed ping")
	}
}

func TestStreamAddrsAndWriteDeadline(t *testing.T) {
	st := newStream(newTestSession(t, false, 4), 2)
	if st.LocalAddr().Network() != "hubtunnel" || st.LocalAddr().String() != "local" {
		t.Fatalf("local addr %v", st.LocalAddr())
	}
	if st.RemoteAddr().String() != "tunnel" {
		t.Fatalf("remote addr %v", st.RemoteAddr())
	}
	if err := st.SetWriteDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestStreamReadDeadline(t *testing.T) {
	st := newStream(newTestSession(t, false, 4), 2)
	_ = st.SetDeadline(time.Now().Add(time.Hour)) // replaced below: exercises timer reset
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Millisecond))
	_, err := st.Read(make([]byte, 1))
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("want timeout error, got %v", err)
	}
	if err.Error() == "" {
		t.Fatal("empty timeout message")
	}
	if te, ok := err.(timeoutError); !ok || !te.Temporary() {
		t.Fatalf("timeout error not temporary: %v", err)
	}
	// A deadline already in the past fails immediately; zero clears it.
	_ = st.SetReadDeadline(time.Now().Add(-time.Second))
	if _, err := st.Read(make([]byte, 1)); err == nil {
		t.Fatal("past deadline did not fail the read")
	}
	_ = st.SetReadDeadline(time.Time{})
	st.push([]byte("a"))
	if n, err := st.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatalf("read after clearing deadline: %d %v", n, err)
	}
}

func TestStreamPushRules(t *testing.T) {
	st := newStream(newTestSession(t, false, 4), 2)
	if st.push(make([]byte, maxStreamBuffer+1)) {
		t.Fatal("push beyond the buffer limit accepted")
	}
	st.remoteClose()
	if !st.push([]byte("late")) {
		t.Fatal("push on a closed stream should be dropped silently, not reset")
	}
}

func TestStreamReadReturnsWindowCredit(t *testing.T) {
	st := newStream(newTestSession(t, false, 4), 2)
	st.push(make([]byte, initialWindow/2))
	n, err := st.Read(make([]byte, initialWindow))
	if err != nil || n != initialWindow/2 {
		t.Fatalf("read %d err %v", n, err)
	}
	if st.consumed != 0 {
		t.Fatalf("credit not returned, consumed=%d", st.consumed)
	}
}

func TestStreamWriteBlocksForCreditAndFailsWhenClosed(t *testing.T) {
	st := newStream(newTestSession(t, false, 4), 2)
	st.credit = 0
	go st.addCredit(10)
	if n, err := st.Write(make([]byte, 10)); n != 10 || err != nil {
		t.Fatalf("write %d err %v", n, err)
	}
	go st.remoteClose()
	if n, err := st.Write(make([]byte, 10)); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write on closed stream: %d %v", n, err)
	}
}

func TestStreamWriteSplitsIntoChunks(t *testing.T) {
	st := newStream(newTestSession(t, false, 4), 2)
	if n, err := st.Write(make([]byte, 2*maxChunk+7)); n != 2*maxChunk+7 || err != nil {
		t.Fatalf("write %d err %v", n, err)
	}
}

func TestStreamWriteSendFailure(t *testing.T) {
	s := newTestSession(t, false, 4)
	st := newStream(s, 2)
	_ = s.ws.Close()
	if _, err := st.Write([]byte("x")); err == nil {
		t.Fatal("write on a dead connection succeeded")
	}
}

func TestStreamCloseIsIdempotent(t *testing.T) {
	s := newTestSession(t, false, 4)
	c, err := s.open()
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	_ = c.Close()
	if len(s.streams) != 0 {
		t.Fatal("closed stream still registered")
	}
}

func TestRegistryDialWithoutTunnel(t *testing.T) {
	reg := &Registry{}
	if _, err := reg.Dial(context.Background(), "nobody"); !errors.Is(err, ErrTunnelClosed) {
		t.Fatalf("want ErrTunnelClosed, got %v", err)
	}
	if reg.Connected("nobody") {
		t.Fatal("unknown hive reported connected")
	}
}

func TestRegistryConnectedFalseAfterSessionEnds(t *testing.T) {
	reg := &Registry{}
	s := newTestSession(t, false, 4)
	reg.sessions = map[string]*session{"x": s}
	if !reg.Connected("x") {
		t.Fatal("live session not connected")
	}
	s.shutdown()
	if reg.Connected("x") {
		t.Fatal("finished session still connected")
	}
}

func TestAcceptHandlerRejections(t *testing.T) {
	reg := &Registry{}
	h := reg.AcceptHandler(func(*http.Request) (string, bool) { return "", true })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/tunnel", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty hive id: status %d", rec.Code)
	}
	h = reg.AcceptHandler(func(*http.Request) (string, bool) { return "a", true })
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/tunnel", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-websocket request: status %d", rec.Code)
	}
}

func TestProxyHandlerRejectsBadPaths(t *testing.T) {
	reg := &Registry{}
	h := reg.ProxyHandler(allow)
	for _, p := range []string{"/nope", "/h/", "/h//x"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d", p, rec.Code)
		}
	}
	reg.Disabled = true
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/h/a/x", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled: status %d", rec.Code)
	}
}

func TestProxyHandlerReportsUnreachableSpoke(t *testing.T) {
	var mu sync.Mutex
	var events []string
	reg := &Registry{OnEvent: func(id, ev, detail string) {
		mu.Lock()
		events = append(events, id+":"+ev+":"+detail)
		mu.Unlock()
	}}
	// Zero stream capacity: the session is live but every dial fails.
	reg.sessions = map[string]*session{"x": newTestSession(t, false, 0)}
	rec := httptest.NewRecorder()
	reg.ProxyHandler(allow).ServeHTTP(rec, httptest.NewRequest("GET", "/h/x/a/b?q=1", nil))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "unreachable") {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	// The refused dial is also recorded as a tunnel_limited event.
	want := []string{"x:tunnel_request:GET /a/b", "x:tunnel_limited:concurrent stream limit reached (limit events so far: 1)"}
	if !slices.Equal(events, want) {
		t.Fatalf("events %v, want %v", events, want)
	}
}

func TestForwardCountsUnreachableOnlyWhileClientWaits(t *testing.T) {
	var reasons []string
	reg := &Registry{OnFailure: func(_ context.Context, id, reason string, err error) {
		if err == nil {
			t.Error("unreachable failure carried no error")
		}
		reasons = append(reasons, id+":"+reason)
	}}
	// Zero stream capacity: the session is live but every dial fails.
	reg.sessions = map[string]*session{"x": newTestSession(t, false, 0)}

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	reg.ProxyHandler(allow).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/h/x/a", nil).WithContext(gone))
	if len(reasons) != 0 {
		t.Fatalf("a client that left was counted as a tunnel failure: %v", reasons)
	}

	reg.ProxyHandler(allow).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/h/x/a", nil))
	if want := []string{"x:" + FailureUnreachable}; !slices.Equal(reasons, want) {
		t.Fatalf("failures %v, want %v", reasons, want)
	}
}

func TestForwardCountsOfflineOnlyWhileClientWaits(t *testing.T) {
	var reasons []string
	reg := &Registry{OnFailure: func(_ context.Context, id, reason string, _ error) {
		reasons = append(reasons, id+":"+reason)
	}}

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	reg.ProxyHandler(allow).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/h/x/a", nil).WithContext(gone))
	if len(reasons) != 0 {
		t.Fatalf("a client that left was counted as a tunnel failure: %v", reasons)
	}

	reg.ProxyHandler(allow).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/h/x/a", nil))
	if want := []string{"x:" + FailureOffline}; !slices.Equal(reasons, want) {
		t.Fatalf("failures %v, want %v", reasons, want)
	}
}

func TestNewTunnelReplacesOldOneAndEmitsEvents(t *testing.T) {
	reg, hub := startHub(t, allow)
	var mu sync.Mutex
	opens := 0
	reg.OnEvent = func(_, ev, _ string) {
		if ev == "tunnel_open" {
			mu.Lock()
			opens++
			mu.Unlock()
		}
	}
	u := "ws" + strings.TrimPrefix(hub.URL, "http") + "/api/tunnel?hive_id=dup"
	hdr := http.Header{"Authorization": {"Bearer " + testKey}}
	c1, _, err := websocket.DefaultDialer.Dial(u, hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	waitFor(t, func() bool { return reg.Connected("dup") })
	reg.mu.Lock()
	first := reg.sessions["dup"]
	reg.mu.Unlock()
	c2, _, err := websocket.DefaultDialer.Dial(u, hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	waitFor(t, func() bool {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		s := reg.sessions["dup"]
		return s != nil && s != first
	})
	_ = c1.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := c1.ReadMessage(); err == nil {
		t.Fatal("replaced tunnel was not closed")
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return opens == 2
	})
}

func TestGuardHandlerBlocksTraversalAndEmptyPrefix(t *testing.T) {
	reached := false
	h := GuardHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }),
		[]string{"", "/api"}, nil)
	for _, p := range []string{"/api/../secret", "/other"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != http.StatusNotFound || reached {
			t.Fatalf("%s: status %d reached=%v", p, rec.Code, reached)
		}
	}
}

func TestRunOnceRejectsBadHubURLs(t *testing.T) {
	ctx := context.Background()
	if err := runOnce(ctx, SpokeOptions{HubURL: "ftp://hub"}); err == nil || !strings.Contains(err.Error(), "http(s)") {
		t.Fatalf("ftp scheme: %v", err)
	}
	if err := runOnce(ctx, SpokeOptions{HubURL: "http://[::1"}); err == nil {
		t.Fatal("malformed URL accepted")
	}
	if err := runOnce(ctx, SpokeOptions{HubURL: "http://127.0.0.1:1"}); err == nil {
		t.Fatal("dial to a closed port succeeded")
	}
}

func TestRunSpokeRetriesUntilCancelled(t *testing.T) {
	for _, logger := range []*slog.Logger{nil, slog.New(slog.NewTextHandler(io.Discard, nil))} {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		done := make(chan struct{})
		go func() {
			RunSpoke(ctx, SpokeOptions{HubURL: "ftp://hub", Logger: logger,
				MinBackoff: time.Millisecond, MaxBackoff: 4 * time.Millisecond})
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("RunSpoke ignored cancellation")
		}
		cancel()
	}
	// Already cancelled: returns without dialling.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	RunSpoke(ctx, SpokeOptions{HubURL: "ftp://hub"})
}

func TestSpokeReportsConnectedAndAuditsForwards(t *testing.T) {
	reg, hub := startHub(t, allow)
	var mu sync.Mutex
	var seen []string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: "byo-a", Key: testKey,
		Handler:         http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
		AllowedPrefixes: []string{"/api"},
		OnForward: func(method, path string) {
			mu.Lock()
			seen = append(seen, method+" "+path)
			mu.Unlock()
		}})
	waitFor(t, func() bool { return reg.Connected("byo-a") && Connected() })
	resp, err := http.Get(hub.URL + "/h/byo-a/api/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	mu.Lock()
	if len(seen) != 1 || seen[0] != "GET /api/x" {
		t.Fatalf("audit %v", seen)
	}
	mu.Unlock()
	cancel()
	waitFor(t, func() bool { return !Connected() })
}

func TestListenerAcceptAndAddr(t *testing.T) {
	s := newTestSession(t, true, 4)
	l := &listener{s: s}
	if l.Addr().String() != "spoke" || l.Close() != nil {
		t.Fatal("listener addr/close")
	}
	st := newStream(s, 1)
	s.accept <- st
	c, err := l.Accept()
	if err != nil || c != net.Conn(st) {
		t.Fatalf("accept %v %v", c, err)
	}
	s.shutdown()
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("want net.ErrClosed, got %v", err)
	}
}
