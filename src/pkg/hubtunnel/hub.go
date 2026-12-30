package hubtunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// DefaultMaxStreams caps concurrent tunnelled requests per hive.
const DefaultMaxStreams = 64

// DefaultBytesPerSecond caps tunnel data per hive (each direction).
const DefaultBytesPerSecond = 8 << 20

// minBytesPerSecond is the floor for a configured limit, so a typo cannot
// stall a tunnel for minutes per frame.
const minBytesPerSecond = 4 << 10

const limitLogEvery = 10 * time.Second

// The reasons Forward answers 502 itself, passed to Registry.OnFailure.
const (
	FailureOffline     = "tunnel_offline"
	FailureUnreachable = "tunnel_unreachable"
)

// Registry holds the open tunnel sessions, keyed by hive ID, on the hub.
type Registry struct {
	// Disabled is the hub-operator switch: when true no tunnel is accepted.
	Disabled bool
	// MaxStreams caps concurrent streams per hive (DefaultMaxStreams if 0).
	MaxStreams int
	// BytesPerSecond caps tunnel data per hive, in each direction
	// (DefaultBytesPerSecond if 0, unlimited if negative). A hive over its
	// limit is slowed; other hives are unaffected.
	BytesPerSecond int
	// OnEvent, if set, is called for every tunnel open/close and every
	// forwarded request, for the hub audit log.
	OnEvent func(hiveID, event, detail string)
	// OnFailure, if set, is called when Forward answers 502 itself. reason is
	// FailureOffline, or FailureUnreachable with err saying why.
	OnFailure func(ctx context.Context, hiveID, reason string, err error)

	mu       sync.Mutex
	sessions map[string]*session
	limited  map[string]int64
}

// Limited returns how many times hiveID's tunnel traffic was slowed or a
// stream was refused because the hive was over its limits.
func (r *Registry) Limited(hiveID string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.limited[hiveID]
}

// noteLimited bumps the per-hive counter and logs at most once per
// limitLogEvery so a saturated hive cannot flood the audit log.
func (r *Registry) noteLimited(hiveID, detail string, last *atomic.Int64) {
	r.mu.Lock()
	if r.limited == nil {
		r.limited = map[string]int64{}
	}
	r.limited[hiveID]++
	total := r.limited[hiveID]
	r.mu.Unlock()
	now := time.Now().UnixNano()
	prev := last.Load()
	if now-prev >= int64(limitLogEvery) && last.CompareAndSwap(prev, now) {
		r.event(hiveID, "tunnel_limited", fmt.Sprintf("%s (limit events so far: %d)", detail, total))
	}
}

func (r *Registry) bytesPerSecond() int {
	switch {
	case r.BytesPerSecond < 0:
		return 0
	case r.BytesPerSecond == 0:
		return DefaultBytesPerSecond
	}
	return max(r.BytesPerSecond, minBytesPerSecond)
}

func (r *Registry) event(id, ev, detail string) {
	if r.OnEvent != nil {
		r.OnEvent(id, ev, detail)
	}
}

func (r *Registry) failure(ctx context.Context, id, reason string, err error) {
	if r.OnFailure != nil {
		r.OnFailure(ctx, id, reason, err)
	}
}

// Connected reports whether hiveID has an open tunnel.
func (r *Registry) Connected(hiveID string) bool {
	r.mu.Lock()
	s := r.sessions[hiveID]
	r.mu.Unlock()
	if s == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// Dial opens a stream to the hive's spoke.
func (r *Registry) Dial(_ context.Context, hiveID string) (net.Conn, error) {
	r.mu.Lock()
	s := r.sessions[hiveID]
	r.mu.Unlock()
	if s == nil {
		return nil, ErrTunnelClosed
	}
	c, err := s.open()
	if errors.Is(err, ErrTooManyStreams) {
		r.noteLimited(hiveID, "concurrent stream limit reached", &s.lastLimitLog)
	}
	return c, err
}

var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

// AcceptHandler serves the spoke's outbound dial. authenticate returns the
// hive ID the request is authenticated as; the tunnel is bound to that ID
// only, never to one the caller merely claims.
func (r *Registry) AcceptHandler(authenticate func(*http.Request) (string, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.Disabled {
			http.NotFound(w, req)
			return
		}
		hiveID, ok := authenticate(req)
		if !ok || hiveID == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ws, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		max := r.MaxStreams
		if max <= 0 {
			max = DefaultMaxStreams
		}
		s := newSession(ws, 1, max, false)
		if bps := r.bytesPerSecond(); bps > 0 {
			s.limIn, s.limOut = newLimiter(bps), newLimiter(bps)
			var last atomic.Int64
			s.onThrottle = func() {
				r.noteLimited(hiveID, "bandwidth limit reached, slowing hive traffic", &last)
			}
		}
		r.mu.Lock()
		if r.sessions == nil {
			r.sessions = map[string]*session{}
		}
		old := r.sessions[hiveID]
		r.sessions[hiveID] = s
		r.mu.Unlock()
		if old != nil {
			old.shutdown()
		}
		r.event(hiveID, "tunnel_open", req.RemoteAddr)
		s.run()
		r.mu.Lock()
		if r.sessions[hiveID] == s {
			delete(r.sessions, hiveID)
		}
		r.mu.Unlock()
		r.event(hiveID, "tunnel_close", "")
	})
}

// ProxyHandler forwards /h/<hive-id>/<rest> to the hive's spoke as /<rest>.
// authorize runs BEFORE anything is sent over the tunnel; a false result is
// answered 401 (no identity) or 403 by the hub itself.
func (r *Registry) ProxyHandler(authorize func(req *http.Request, hiveID string) (status int)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.Disabled {
			http.NotFound(w, req)
			return
		}
		rest, ok := strings.CutPrefix(req.URL.Path, "/h/")
		if !ok {
			http.NotFound(w, req)
			return
		}
		hiveID, tail, _ := strings.Cut(rest, "/")
		if hiveID == "" {
			http.NotFound(w, req)
			return
		}
		if st := authorize(req, hiveID); st != 0 {
			http.Error(w, http.StatusText(st), st)
			return
		}
		r.Forward(w, req, hiveID, "/"+tail, nil)
	})
}

// Forward sends req to the hive's spoke as path over its tunnel. The caller
// has already authorized the request. modifyResponse, when set, may edit the
// spoke's response before the hub writes it.
func (r *Registry) Forward(w http.ResponseWriter, req *http.Request, hiveID, path string, modifyResponse func(*http.Response) error) {
	if r.Disabled {
		http.NotFound(w, req)
		return
	}
	if !r.Connected(hiveID) {
		if req.Context().Err() == nil {
			r.failure(req.Context(), hiveID, FailureOffline, nil)
		}
		http.Error(w, "hive offline", http.StatusBadGateway)
		return
	}
	r.event(hiveID, "tunnel_request", req.Method+" "+path)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{Scheme: "http", Host: "spoke", Path: path, RawQuery: req.URL.RawQuery}
			pr.Out.Host = "spoke"
			pr.Out.Header.Del("X-Forwarded-For")
			pr.Out.Header.Del(AskActorHeader)
		},
		Transport: &http.Transport{
			DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return r.Dial(ctx, hiveID) },
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: 60 * time.Second,
		},
		ModifyResponse: modifyResponse,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			// A client that left before the hive answered is not a tunnel failure.
			if req.Context().Err() == nil {
				r.failure(req.Context(), hiveID, FailureUnreachable, err)
			}
			http.Error(w, "hive unreachable over tunnel", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, req)
}
