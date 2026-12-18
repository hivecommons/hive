package hubtunnel

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// DefaultMaxStreams caps concurrent tunnelled requests per hive.
const DefaultMaxStreams = 64

// Registry holds the open tunnel sessions, keyed by hive ID, on the hub.
type Registry struct {
	// Disabled is the hub-operator switch: when true no tunnel is accepted.
	Disabled bool
	// MaxStreams caps concurrent streams per hive (DefaultMaxStreams if 0).
	MaxStreams int
	// OnEvent, if set, is called for every tunnel open/close and every
	// forwarded request, for the hub audit log.
	OnEvent func(hiveID, event, detail string)

	mu       sync.Mutex
	sessions map[string]*session
}

func (r *Registry) event(id, ev, detail string) {
	if r.OnEvent != nil {
		r.OnEvent(id, ev, detail)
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
	return s.open()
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
		if !r.Connected(hiveID) {
			http.Error(w, "hive offline", http.StatusBadGateway)
			return
		}
		r.event(hiveID, "tunnel_request", req.Method+" /"+tail)
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL = &url.URL{Scheme: "http", Host: "spoke", Path: "/" + tail, RawQuery: req.URL.RawQuery}
				pr.Out.Host = "spoke"
				pr.Out.Header.Del("X-Forwarded-For")
				pr.Out.Header.Del(AskActorHeader)
			},
			Transport: &http.Transport{
				DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return r.Dial(ctx, hiveID) },
				DisableKeepAlives:     true,
				ResponseHeaderTimeout: 60 * time.Second,
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				http.Error(w, "hive unreachable over tunnel", http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, req)
	})
}
