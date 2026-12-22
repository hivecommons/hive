package dashboard

import (
	"fmt"
	"sync"

	"github.com/gorilla/websocket"
)

// The per-connection inbound worker (hivecommons/hive#26207).
//
// HandleWS used to run every handler on the goroutine that reads the socket.
// A `ready` runs task selection, which waits for the hub-wide selection lock
// behind every other relay and then scans the board. For that whole time
// nothing read the socket, so the relay's pongs went unseen and the heartbeat
// loop closed a healthy connection at its timeout; the relay reconnected,
// asked again and was closed again, fleet-wide, every 90 seconds.
//
// Now the read goroutine handles only the liveness frames itself
// (wsHandledOnReadLoop) and hands everything else to this worker. The worker
// handles one frame at a time, in arrival order, so the handlers keep the
// ordering they were written for: only liveness overtakes a slow selection.

// wsInboundMaxPending bounds the frames a connection may have waiting for its
// worker. A relay sends a handful of frames per task, so a queue this deep
// means the peer is flooding or the worker is wedged; the connection is closed
// rather than buffering without limit.
const wsInboundMaxPending = 256

// wsInboundReadyType is the frame that asks for work. It is the only frame
// coalesced, and the only one dropped when its connection closes.
const wsInboundReadyType = "ready"

// wsHandledOnReadLoop reports whether a frame type stays on the read
// goroutine: the two application liveness frames, which must never wait on
// anything a handler does.
func wsHandledOnReadLoop(msgType string) bool {
	return msgType == "ping" || msgType == "pong"
}

// wsInbound is one connection's queue of frames awaiting its worker.
type wsInbound struct {
	mu sync.Mutex
	// queue holds the frames not yet started, oldest first.
	queue []WSMessage
	// done is closed when the running worker exits; nil while none runs.
	done chan struct{}
	// closed is set once the connection is going away (or a handler asked to
	// stop): nothing more is accepted.
	closed bool
}

// enqueueInbound hands msg to the connection's worker, starting one when none
// is running. It reports false when the connection must stop: it is already
// closing, or the queue is full.
//
// A `ready` replaces a `ready` of the same kind (fix-only or not) that has not
// started yet, in that frame's place: the relay only wants its latest request
// answered, so a relay that re-asks while its first request is still being
// selected never stacks selections. The two kinds are kept apart because they
// ask for different things.
func (s *wsSession) enqueueInbound(msg WSMessage) bool {
	in := &s.inbound
	in.mu.Lock()
	if in.closed {
		in.mu.Unlock()
		return false
	}
	if msg.Type == wsInboundReadyType {
		for i := range in.queue {
			if in.queue[i].Type == wsInboundReadyType && in.queue[i].FixOnly == msg.FixOnly {
				in.queue[i] = msg
				in.mu.Unlock()
				return true
			}
		}
	}
	if len(in.queue) >= wsInboundMaxPending {
		in.closed = true
		in.queue = nil
		in.mu.Unlock()
		s.h.logger.Warn("[contribute-ws] too many unprocessed frames; closing",
			"id", s.connID, "username", s.username(), "limit", wsInboundMaxPending)
		closeWithReason(s.conn, websocket.ClosePolicyViolation, "too many unprocessed frames")
		return false
	}
	in.queue = append(in.queue, msg)
	if in.done == nil {
		in.done = make(chan struct{})
		go s.runInbound(in.done)
	}
	in.mu.Unlock()
	return true
}

// runInbound drains the queue one frame at a time and exits when it is empty;
// the next frame starts a new worker. When a handler asks to stop, or panics,
// the socket is closed so the read goroutine's ReadMessage fails and HandleWS
// tears the connection down the way it always has.
func (s *wsSession) runInbound(done chan struct{}) {
	in := &s.inbound
	stop := func() {
		in.mu.Lock()
		in.closed = true
		in.queue = nil
		in.done = nil
		in.mu.Unlock()
		close(done)
		_ = s.conn.Close()
	}
	defer func() {
		// A handler panic used to be confined to this connection by net/http's
		// own recover on the handler goroutine. Off that goroutine it would
		// take the whole hive down, so it is confined here the same way.
		if r := recover(); r != nil {
			// The lock-free contributorUsername here is deliberate, unlike
			// the lock-taking s.username() the read loop uses: a handler that
			// panicked may have died holding c.mu, and taking it here would
			// turn a confined connection panic into a dead worker.
			s.h.logger.Error("[contribute-ws] panic handling a relay frame; closing the connection",
				"id", s.connID, "username", contributorUsername(s.contributor), "panic", fmt.Sprint(r))
			stop()
		}
	}()
	for {
		in.mu.Lock()
		if len(in.queue) == 0 {
			in.done = nil
			in.mu.Unlock()
			close(done)
			return
		}
		msg := in.queue[0]
		in.queue = in.queue[1:]
		in.mu.Unlock()
		if s.dispatch(msg) {
			stop()
			return
		}
	}
}

// stopInbound runs when the read loop exits, before releaseOnDisconnect. It
// refuses new frames, drops a `ready` that has not started (nobody is left to
// answer), marks the connection so a selection still waiting for its turn
// gives up instead of scanning the board for a dead socket, and then waits for
// the worker to finish the frames that were already read: a task_complete
// that arrived just before the socket dropped is still recorded, and teardown
// still runs against a connection no handler is touching.
func (s *wsSession) stopInbound() {
	in := &s.inbound
	in.mu.Lock()
	in.closed = true
	kept := in.queue[:0]
	for _, msg := range in.queue {
		if msg.Type != wsInboundReadyType {
			kept = append(kept, msg)
		}
	}
	in.queue = kept
	done := in.done
	in.mu.Unlock()
	if s.contributor != nil {
		s.contributor.selectionCancelled.Store(true)
	}
	if done != nil {
		<-done
	}
}
