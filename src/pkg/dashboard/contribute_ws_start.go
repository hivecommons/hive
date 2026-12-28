package dashboard

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// cleanupTickOverride shortens the cleanup loop's tick in tests, in
// nanoseconds. Zero keeps the 30 s default.
var cleanupTickOverride atomic.Int64

// cleanupAfterLeaseTick, when set, runs in cleanupLoop right after the lease
// half of each tick. Tests use it to wait for a tick; it is nil in production.
var cleanupAfterLeaseTick atomic.Pointer[func(*ContributeWSHub)]

func cleanupTickInterval() time.Duration {
	if d := cleanupTickOverride.Load(); d > 0 {
		return time.Duration(d)
	}
	return 30 * time.Second
}

// NewContributeWSHub builds a hub and starts its background loops.
func NewContributeWSHub(logger *slog.Logger, server *Server) *ContributeWSHub {
	hub := newContributeWSHub(logger, server)
	hub.start()
	return hub
}

// start launches the background loops. Anything they read without a lock has
// to be assigned before this call.
func (h *ContributeWSHub) start() {
	standbyCtx, standbyCancel := context.WithCancel(context.Background())
	h.standbyReconcileCancel = standbyCancel
	h.standbyReconcileDone = make(chan struct{})
	go h.standbyReconcileLoop(standbyCtx)
	go h.cleanupLoop()
}

// startContributeHub assigns the hub to s before starting it: the hub's loops
// read s.contributeHub (hivecommons/hive#27598).
func (s *Server) startContributeHub() {
	s.contributeHub = newContributeWSHub(s.logger, s)
	s.contributeHub.start()
}
