package hubtunnel

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestOverLimitHiveIsSlowedWithoutAffectingAnother(t *testing.T) {
	const rate = 200 << 10
	const size = 400 << 10
	var logged atomic.Int32
	reg, hub := startHubWith(t, &Registry{
		BytesPerSecond: rate,
		OnEvent: func(_, ev, _ string) {
			if ev == "tunnel_limited" {
				logged.Add(1)
			}
		},
	}, allow)

	h := http.NewServeMux()
	h.HandleFunc("/api/contribute/big", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, size))
	})
	h.HandleFunc("/api/contribute/ping", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "pong")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, id := range []string{"byo-a", "byo-b"} {
		go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: id, Key: testKey,
			Handler: h, AllowedPrefixes: []string{"/api/contribute"}})
	}
	waitFor(t, func() bool { return reg.Connected("byo-a") && reg.Connected("byo-b") })

	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		resp, err := http.Get(hub.URL + "/h/byo-a/api/contribute/big")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		done <- time.Since(start)
	}()
	waitFor(t, func() bool { return reg.Limited("byo-a") > 0 })

	// Hive B answers promptly while hive A is still being slowed.
	start := time.Now()
	resp, err := http.Get(hub.URL + "/h/byo-b/api/contribute/ping")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "pong" || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("hive B affected: %q after %v", b, time.Since(start))
	}
	if reg.Limited("byo-b") != 0 {
		t.Fatalf("hive B was limited %d times", reg.Limited("byo-b"))
	}

	select {
	case d := <-done:
		// 400 KiB at 200 KiB/s with a small burst cannot finish in under a second.
		if d < time.Second {
			t.Fatalf("hive A not slowed: finished in %v", d)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("hive A transfer never finished")
	}
	if logged.Load() == 0 {
		t.Fatal("no tunnel_limited log event recorded")
	}
}

func TestStreamLimitRefusalIsCounted(t *testing.T) {
	reg, hub := startHubWith(t, &Registry{MaxStreams: 1, BytesPerSecond: -1}, allow)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h := http.NewServeMux()
	h.HandleFunc("/api/contribute/hold", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-release
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go RunSpoke(ctx, SpokeOptions{HubURL: hub.URL, HiveID: "byo-a", Key: testKey,
		Handler: h, AllowedPrefixes: []string{"/api/contribute"}})
	waitFor(t, func() bool { return reg.Connected("byo-a") })

	resp, err := http.Get(hub.URL + "/h/byo-a/api/contribute/hold")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	resp2, err := http.Get(hub.URL + "/h/byo-a/api/contribute/hold")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadGateway || reg.Limited("byo-a") == 0 {
		t.Fatalf("status %d, limited %d", resp2.StatusCode, reg.Limited("byo-a"))
	}
}

func TestLimiterReserve(t *testing.T) {
	l := newLimiter(100 << 10)
	if d := l.reserve(maxChunk); d != 0 {
		t.Fatalf("burst should be free, got %v", d)
	}
	if d := l.reserve(100 << 10); d < 500*time.Millisecond {
		t.Fatalf("debt not charged, got %v", d)
	}
}

func TestLimiterBoundaries(t *testing.T) {
	// The burst never drops below one frame, even at the minimum rate.
	if l := newLimiter(minBytesPerSecond); l.burst != maxChunk {
		t.Fatalf("burst at floor = %v, want %d", l.burst, maxChunk)
	}
	// At high rates the burst is rate/10.
	if l := newLimiter(10 << 20); l.burst != float64(10<<20)/10 {
		t.Fatalf("burst = %v, want rate/10", l.burst)
	}
	// Spending exactly the burst is free; one byte more is charged.
	l := newLimiter(10 << 20)
	if d := l.reserve(int(l.burst)); d != 0 {
		t.Fatalf("exact burst should be free, got %v", d)
	}
	if d := l.reserve(1 << 20); d <= 0 {
		t.Fatalf("over-burst should be charged, got %v", d)
	}
}

func TestThrottleOnlyNotifiesWhenDelayed(t *testing.T) {
	var n atomic.Int32
	s := &session{done: make(chan struct{}), onThrottle: func() { n.Add(1) }}
	s.throttle(nil, maxChunk) // nil limiter: no-op
	lim := newLimiter(10 << 20)
	s.throttle(lim, maxChunk) // inside the burst: no delay, no notification
	if n.Load() != 0 {
		t.Fatalf("notified %d times without a delay", n.Load())
	}
	close(s.done) // make the sleep return immediately
	s.throttle(lim, 100<<20)
	if n.Load() != 1 {
		t.Fatalf("notified %d times, want 1", n.Load())
	}
}

// Outbound debt must not delay the read loop: the directions use separate
// buckets, so a deeply indebted limOut leaves limIn untouched.
func TestInboundLimiterIndependentOfOutbound(t *testing.T) {
	s := &session{done: make(chan struct{}), limIn: newLimiter(minBytesPerSecond), limOut: newLimiter(minBytesPerSecond)}
	s.limOut.reserve(2 << 20) // ~512s of queued upload debt
	if d := s.limIn.reserve(maxChunk); d != 0 {
		t.Fatalf("inbound delayed %v by outbound debt", d)
	}
}

func TestNoteLimitedCountsAndRateLimitsLog(t *testing.T) {
	var logged atomic.Int32
	r := &Registry{OnEvent: func(_, ev, _ string) {
		if ev == "tunnel_limited" {
			logged.Add(1)
		}
	}}
	var last atomic.Int64
	r.noteLimited("h", "x", &last)
	r.noteLimited("h", "x", &last)
	if r.Limited("h") != 2 || logged.Load() != 1 {
		t.Fatalf("limited=%d logged=%d, want 2 and 1", r.Limited("h"), logged.Load())
	}
	last.Store(time.Now().Add(-limitLogEvery).UnixNano())
	r.noteLimited("h", "x", &last)
	if logged.Load() != 2 {
		t.Fatalf("logged=%d after the interval elapsed, want 2", logged.Load())
	}
}
