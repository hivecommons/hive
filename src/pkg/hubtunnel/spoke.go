package hubtunnel

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/askai"
)

// SpokeOptions configure the outbound tunnel.
type SpokeOptions struct {
	// HubURL is the hub base URL (http/https; converted to ws/wss).
	HubURL string
	// HiveID identifies this hive to the hub.
	HiveID string
	// Key is the heartbeat bearer sent as the Authorization header.
	Key string
	// Handler serves forwarded requests (normally the dashboard mux).
	Handler http.Handler
	// AskHandler serves only the Ask API for an actor asserted by the hub.
	AskHandler http.Handler
	// AllowedPrefixes lists the path prefixes the owner enabled. Everything
	// else answers 404. Empty allows nothing.
	AllowedPrefixes []string
	// MaxStreams caps concurrent forwarded requests (DefaultMaxStreams if 0).
	MaxStreams int
	// MinBackoff/MaxBackoff bound reconnects (1s / 60s if zero).
	MinBackoff, MaxBackoff time.Duration
	Logger                 *slog.Logger
	// OnForward, if set, is called for each forwarded request (spoke audit).
	OnForward func(method, path string)
}

// connected counts live tunnels, so a stale spoke tearing down cannot mask a
// newer one that is already up.
var connected atomic.Int32

// Connected reports whether this process's tunnel is currently up, for the
// heartbeat to report.
func Connected() bool { return connected.Load() > 0 }

// AskActorHeader is internal to the tunnel, not an HTTP client credential.
// It is defined in askai so pkg/dashboard reads it without importing hubtunnel.
const AskActorHeader = askai.TunnelActorHeader

// IsAskRequest restricts the Ask exception to the shared panel's API.
func IsAskRequest(method, path string) bool {
	switch path {
	case "/api/ask/status":
		return method == http.MethodGet
	case "/api/ask/consent":
		return method == http.MethodPut || method == http.MethodDelete
	case "/api/ask":
		return method == http.MethodPost
	default:
		return false
	}
}

// GuardHandler restricts h to the allowed path prefixes.
func GuardHandler(h http.Handler, prefixes []string, onForward func(method, path string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range prefixes {
			if p != "" && strings.HasPrefix(r.URL.Path, p) && !strings.Contains(r.URL.Path, "..") {
				if onForward != nil {
					onForward(r.Method, r.URL.Path)
				}
				h.ServeHTTP(w, r)
				return
			}
		}
		http.NotFound(w, r)
	})
}

// RunSpoke keeps the tunnel up until ctx ends, reconnecting with backoff.
func RunSpoke(ctx context.Context, o SpokeOptions) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	minB, maxB := o.MinBackoff, o.MaxBackoff
	if minB <= 0 {
		minB = time.Second
	}
	if maxB <= 0 {
		maxB = 60 * time.Second
	}
	backoff := minB
	for ctx.Err() == nil {
		start := time.Now()
		err := runOnce(ctx, o)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > 30*time.Second {
			backoff = minB
		}
		o.Logger.Warn("hub tunnel down", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > maxB {
			backoff = maxB
		}
	}
}

func runOnce(ctx context.Context, o SpokeOptions) error {
	u, err := url.Parse(o.HubURL)
	if err != nil {
		return err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return errors.New("hubtunnel: hub URL must be http(s)")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/tunnel"
	q := u.Query()
	q.Set("hive_id", o.HiveID)
	u.RawQuery = q.Encode()
	hdr := http.Header{"Authorization": {"Bearer " + o.Key}}
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, u.String(), hdr)
	if err != nil {
		return err
	}
	max := o.MaxStreams
	if max <= 0 {
		max = DefaultMaxStreams
	}
	s := newSession(ws, 2, max, true)
	connected.Add(1)
	defer connected.Add(-1)

	dashboard := GuardHandler(o.Handler, o.AllowedPrefixes, o.OnForward)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if o.AskHandler != nil && r.Header.Get(AskActorHeader) != "" && IsAskRequest(r.Method, r.URL.Path) {
				if o.OnForward != nil {
					o.OnForward(r.Method, r.URL.Path)
				}
				o.AskHandler.ServeHTTP(w, r)
				return
			}
			dashboard.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	runDone := make(chan struct{})
	defer close(runDone)
	go func() {
		select {
		case <-ctx.Done():
			s.shutdown()
		case <-runDone:
		}
	}()
	go func() {
		_ = srv.Serve(&listener{s: s})
	}()
	s.run()
	_ = srv.Close()
	return errors.New("connection closed")
}

type listener struct{ s *session }

func (l *listener) Accept() (net.Conn, error) {
	select {
	case st := <-l.s.accept:
		return st, nil
	case <-l.s.done:
		return nil, net.ErrClosed
	}
}
func (l *listener) Close() error   { return nil }
func (l *listener) Addr() net.Addr { return addr("spoke") }
