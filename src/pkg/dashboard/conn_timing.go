package dashboard

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Connection-level timing for the dashboard request log
// (hivecommons/hive#28839). During slow spells a request can wait seconds
// before any handler runs while `Server-Timing: app` stays near zero, so the
// wait happens before the request logger's clock starts: the network in front
// of the hive, the gateway (the auth proxy), or this process not being
// scheduled. The request log's `duration_ms` cannot tell those apart because
// it begins at the handler. These hooks put a clock on the connection itself,
// so every request record also carries:
//
//   queue_ms   from the connection reading the request (http.StateActive,
//              which net/http fires per request, keep-alive reuse included,
//              once it has read the request's bytes off the wire) to the
//              handler starting: the hive's own pre-handler wait.
//   accept_ms  from Accept() returning the connection to the handler
//              starting, on a connection's FIRST request only: adds the
//              network delivery of the request bytes to queue_ms. On a
//              reused keep-alive connection the accept time says nothing
//              about this request, so the field is left out rather than
//              recording the connection's age.
//
// A wait that lands in queue_ms is this process (header parse, goroutine
// scheduling); a wait before the first byte is read is invisible from inside
// it and needs the gateway's side of the same request — the auth proxy
// records its own accept_ms and forward_ms, and forwards its request id so
// the two logs join (src/proxy/request_log.js).
//
// The companion instrumentation on the gateway side lives in
// src/proxy/request_log.js and server.js.

// connTimingKey is the context key for a connection's timing state, installed
// by Server.ConnContext so every request on that connection inherits it.
type connTimingKey struct{}

// connTiming is the clock of one dashboard connection. Every field is written
// by the server's connection goroutine (through ConnState) and read by the
// request goroutine, so the mutable ones are atomics.
type connTiming struct {
	// newAt is when Accept handed the connection to the server.
	newAt time.Time
	// activeNanos is the unix-nanosecond timestamp of the most recent
	// http.StateActive transition (the first byte of a request read); zero
	// before the connection has read anything.
	activeNanos atomic.Int64
	// requests counts StateActive transitions: one per request that reached
	// a byte on this connection, so 1 marks a connection's first request.
	requests atomic.Int64
}

// timingListener wraps the dashboard's listener so every accepted connection
// carries its accept time and a per-request byte clock, and the server's
// ConnContext/ConnState hooks (both receive the conn exactly as Accept
// returned it) can reach the same state.
type timingListener struct {
	net.Listener
}

type timingConn struct {
	net.Conn
	timing *connTiming
}

func (l *timingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &timingConn{Conn: c, timing: &connTiming{newAt: time.Now()}}, nil
}

// connTimingContext is the http.Server.ConnContext hook: the request context
// of every request on the connection derives from the one it returns.
func connTimingContext(ctx context.Context, c net.Conn) context.Context {
	if tc, ok := c.(*timingConn); ok {
		return context.WithValue(ctx, connTimingKey{}, tc.timing)
	}
	return ctx
}

// observeConnState is the http.Server.ConnState hook. StateActive fires when
// the connection has read bytes of a request — once per request, including
// each reuse of a keep-alive connection — which is the earliest per-request
// moment the server can see from inside the process.
func observeConnState(c net.Conn, state http.ConnState) {
	tc, ok := c.(*timingConn)
	if !ok || state != http.StateActive {
		return
	}
	tc.timing.activeNanos.Store(time.Now().UnixNano())
	tc.timing.requests.Add(1)
}

// connQueueWait reports how long the request waited inside this process
// before the handler chain started, measured at handlerStart (the request
// logger's clock, the same instant duration_ms begins from). queue is the
// wait since the connection read the request's first byte; accept is the wait
// since the connection was accepted and is only returned (hasAccept) for a
// connection's first request. ok reports whether connection timing was
// available at all: the Handler() chain used by tests and embedders has no
// listener behind it, and such requests log exactly as before.
func connQueueWait(ctx context.Context, handlerStart time.Time) (queue, accept time.Duration, hasAccept, ok bool) {
	ct, _ := ctx.Value(connTimingKey{}).(*connTiming)
	if ct == nil {
		return 0, 0, false, false
	}
	n := ct.requests.Load()
	if n <= 0 {
		return 0, 0, false, false
	}
	active := ct.activeNanos.Load()
	if active <= 0 {
		return 0, 0, false, false
	}
	queue = handlerStart.Sub(time.Unix(0, active))
	if n == 1 {
		accept = handlerStart.Sub(ct.newAt)
		hasAccept = true
	}
	return queue, accept, hasAccept, true
}
