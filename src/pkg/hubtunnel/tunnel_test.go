package hubtunnel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/hivecommons/hive/internal/testutil"
)

const testKey = "k-secret"

func startHub(t *testing.T, authz func(*http.Request, string) int) (*Registry, *httptest.Server) {
	t.Helper()
	return startHubWith(t, &Registry{BytesPerSecond: -1}, authz)
}

func startHubWith(t *testing.T, reg *Registry, authz func(*http.Request, string) int) (*Registry, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/api/tunnel", reg.AcceptHandler(func(r *http.Request) (string, bool) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			return "", false
		}
		return r.URL.Query().Get("hive_id"), true
	}))
	mux.Handle("/h/", reg.ProxyHandler(authz))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return reg, srv
}

func spokeHandler(hits *atomic.Int32) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/contribute/ping", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "pong")
	})
	mux.HandleFunc("/api/contribute/ws", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			mt, m, err := c.ReadMessage()
			if err != nil {
				return
			}
			_ = c.WriteMessage(mt, append([]byte("echo:"), m...))
		}
	})
	mux.HandleFunc("/dashboard", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "dash")
	})
	return mux
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	testutil.Eventually(t, 5*time.Second, cond, "condition not met")
}

func allow(*http.Request, string) int { return 0 }

func TestRelayWebSocketReachesSpokeOverTunnel(t *testing.T) {
	reg, hub := startHub(t, allow)
	var hits atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: "byo-a", Key: testKey,
		Handler: spokeHandler(&hits), AllowedPrefixes: []string{"/api/contribute"}})
	waitFor(t, func() bool { return reg.Connected("byo-a") })

	u := "ws" + strings.TrimPrefix(hub.URL, "http") + "/h/byo-a/api/contribute/ws"
	c, _, err := websocket.DefaultDialer.Dial(u, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.WriteMessage(websocket.TextMessage, []byte("hi"))
	_, m, err := c.ReadMessage()
	if err != nil || string(m) != "echo:hi" {
		t.Fatalf("got %q err %v", m, err)
	}
}

func TestNoTunnelIsOffline(t *testing.T) {
	_, hub := startHub(t, allow)
	resp, err := http.Get(hub.URL + "/h/byo-a/api/contribute/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestTunnelRejectsBadKeyAndHonoursKillSwitch(t *testing.T) {
	reg, hub := startHub(t, allow)
	u := "ws" + strings.TrimPrefix(hub.URL, "http") + "/api/tunnel?hive_id=byo-a"
	if _, resp, err := websocket.DefaultDialer.Dial(u, http.Header{"Authorization": {"Bearer nope"}}); err == nil || resp.StatusCode != 401 {
		t.Fatalf("bad key accepted: %v", err)
	}
	reg.Disabled = true
	if _, resp, err := websocket.DefaultDialer.Dial(u, http.Header{"Authorization": {"Bearer " + testKey}}); err == nil || resp.StatusCode != 404 {
		t.Fatalf("disabled hub accepted tunnel: %v", err)
	}
}

func TestSpokeRedialsAndEnforcesAllowedPaths(t *testing.T) {
	reg, hub := startHub(t, allow)
	var hits atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: "byo-a", Key: testKey,
		Handler: spokeHandler(&hits), AllowedPrefixes: []string{"/api/contribute"},
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	waitFor(t, func() bool { return reg.Connected("byo-a") })

	get := func(path string) (int, string) {
		resp, err := http.Get(hub.URL + "/h/byo-a" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if c, b := get("/api/contribute/ping"); c != 200 || b != "pong" {
		t.Fatalf("allowed path: %d %q", c, b)
	}
	before := hits.Load()
	if c, _ := get("/dashboard"); c != 404 || hits.Load() != before {
		t.Fatalf("disabled path reached spoke handler (status %d)", c)
	}

	// Drop the session from the hub side; the spoke must dial again.
	reg.mu.Lock()
	old := reg.sessions["byo-a"]
	reg.mu.Unlock()
	old.shutdown()
	waitFor(t, func() bool {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		s := reg.sessions["byo-a"]
		return s != nil && s != old
	})
	if c, b := get("/api/contribute/ping"); c != 200 || b != "pong" {
		t.Fatalf("after redial: %d %q", c, b)
	}
}

func TestUnauthorizedDashboardRequestNeverReachesSpoke(t *testing.T) {
	status := 401
	reg, hub := startHub(t, func(*http.Request, string) int { return status })
	var hits atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: "byo-a", Key: testKey,
		Handler: spokeHandler(&hits), AllowedPrefixes: []string{"/"}})
	waitFor(t, func() bool { return reg.Connected("byo-a") })
	for _, st := range []int{401, 403} {
		status = st
		resp, err := http.Get(hub.URL + "/h/byo-a/dashboard")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != st || hits.Load() != 0 {
			t.Fatalf("status %d hits %d, want %d and 0", resp.StatusCode, hits.Load(), st)
		}
	}
}

func TestLargeBodyToSlowClientIsNotTruncated(t *testing.T) {
	reg, hub := startHub(t, allow)
	const size = 12 << 20
	var written atomic.Int64
	h := http.NewServeMux()
	h.HandleFunc("/api/contribute/big", func(w http.ResponseWriter, r *http.Request) {
		chunk := make([]byte, 64<<10)
		for sent := 0; sent < size; sent += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			written.Add(int64(len(chunk)))
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: "byo-a", Key: testKey,
		Handler: h, AllowedPrefixes: []string{"/api/contribute"}})
	waitFor(t, func() bool { return reg.Connected("byo-a") })

	resp, err := http.Get(hub.URL + "/h/byo-a/api/contribute/big")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// Let the sender get ahead of the reader before reading anything.
	waitFor(t, func() bool { return written.Load() >= 1<<20 })
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil || n != size {
		t.Fatalf("read %d of %d bytes, err %v", n, size, err)
	}
}

func TestSilentPeerIsDetected(t *testing.T) {
	oldPing, oldWait := pingIntervalNS.Load(), pongWaitNS.Load()
	pingIntervalNS.Store(int64(20 * time.Millisecond))
	pongWaitNS.Store(int64(150 * time.Millisecond))
	defer func() { pingIntervalNS.Store(oldPing); pongWaitNS.Store(oldWait) }()

	// A peer that accepts the upgrade and then never reads, so it never
	// answers pings: a half-open connection.
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		<-hold
	}))
	defer srv.Close()
	defer close(hold)
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(ws, 2, 4, true)
	ended := make(chan struct{})
	go func() { s.run(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("session never noticed the silent peer")
	}
}

func TestRepeatedRedialsDoNotLeakGoroutines(t *testing.T) {
	reg, hub := startHub(t, allow)
	var hits atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: "byo-a", Key: testKey,
		Handler: spokeHandler(&hits), AllowedPrefixes: []string{"/api/contribute"},
		MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond})
	waitFor(t, func() bool { return reg.Connected("byo-a") })
	base := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		reg.mu.Lock()
		old := reg.sessions["byo-a"]
		reg.mu.Unlock()
		old.shutdown()
		waitFor(t, func() bool {
			reg.mu.Lock()
			defer reg.mu.Unlock()
			s := reg.sessions["byo-a"]
			return s != nil && s != old
		})
	}
	got := runtime.NumGoroutine()
	testutil.Eventually(t, 5*time.Second, func() bool {
		got = runtime.NumGoroutine()
		return got <= base+8
	}, "goroutines grew from %d to %d across 20 redials", base, got)
}
