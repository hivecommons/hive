package hubtunnel

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	opOpen  byte = 1
	opData  byte = 2
	opClose byte = 3
	// opWindow grants the peer more send credit (4-byte big-endian count).
	opWindow byte = 4

	maxChunk = 32 * 1024
	// initialWindow is the per-stream send credit each side starts with. A
	// sender blocks once it has this many unacknowledged bytes in flight, and
	// the receiver returns credit as the application reads, so a slow reader
	// throttles the sender instead of losing data.
	initialWindow = 256 << 10
	// maxStreamBuffer bounds unread bytes per stream. A peer that honours the
	// window never exceeds it; one that does has its stream reset.
	maxStreamBuffer = initialWindow
)

// Liveness timing. Atomic so tests can shorten them while sessions from an
// earlier test are still winding down, without a data race.
var (
	// pingIntervalNS is how often each side pings the peer.
	pingIntervalNS atomic.Int64
	// pongWaitNS is how long the read side tolerates silence (no frame of any
	// kind) before declaring the tunnel dead.
	pongWaitNS atomic.Int64
)

func init() {
	pingIntervalNS.Store(int64(15 * time.Second))
	pongWaitNS.Store(int64(45 * time.Second))
}

func pingInterval() time.Duration { return time.Duration(pingIntervalNS.Load()) }
func pongWait() time.Duration     { return time.Duration(pongWaitNS.Load()) }

// ErrTunnelClosed is returned when the tunnel session has ended.
var ErrTunnelClosed = errors.New("hubtunnel: tunnel closed")

// ErrTooManyStreams is returned when the per-session stream limit is reached.
var ErrTooManyStreams = errors.New("hubtunnel: too many concurrent streams")

type session struct {
	ws         *websocket.Conn
	wmu        sync.Mutex
	mu         sync.Mutex
	streams    map[uint32]*stream
	next       uint32
	maxStreams int
	accept     chan *stream // nil on the dialing (hub) side
	done       chan struct{}
	closeOnce  sync.Once
	// limIn and limOut, if set, cap data bytes per second received from and
	// sent to the peer (hub side only), each with its own bucket so writers
	// queued on limOut can never delay the read loop, which is the only thing
	// that refreshes the read deadline. onThrottle is called when either
	// limiter delays a frame.
	limIn, limOut *limiter
	onThrottle    func()
	// lastLimitLog rate-limits the stream-refusal log line.
	lastLimitLog atomic.Int64
}

func newSession(ws *websocket.Conn, firstID uint32, maxStreams int, accept bool) *session {
	s := &session{ws: ws, streams: map[uint32]*stream{}, next: firstID, maxStreams: maxStreams, done: make(chan struct{})}
	if accept {
		s.accept = make(chan *stream, 16)
	}
	return s
}

// throttle charges n data bytes against lim and sleeps for any debt, slowing
// this hive's traffic only. A nil limiter is a no-op.
func (s *session) throttle(lim *limiter, n int) {
	if lim == nil {
		return
	}
	d := lim.reserve(n)
	if d <= 0 {
		return
	}
	if s.onThrottle != nil {
		s.onThrottle()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-s.done:
	}
}

func (s *session) send(op byte, id uint32, p []byte) error {
	if op == opData {
		s.throttle(s.limOut, len(p))
	}
	buf := make([]byte, 5+len(p))
	buf[0] = op
	binary.BigEndian.PutUint32(buf[1:5], id)
	copy(buf[5:], p)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = s.ws.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return s.ws.WriteMessage(websocket.BinaryMessage, buf)
}

// keepalive pings the peer until the session ends. Replies (and any other
// frame) extend the read deadline in run.
func (s *session) keepalive() {
	t := time.NewTicker(pingInterval())
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			if err := s.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
				s.shutdown()
				return
			}
		}
	}
}

func (s *session) shutdown() {
	s.closeOnce.Do(func() {
		close(s.done)
		_ = s.ws.Close()
		s.mu.Lock()
		for _, st := range s.streams {
			st.remoteClose()
		}
		s.streams = map[uint32]*stream{}
		s.mu.Unlock()
	})
}

// run reads frames until the connection drops, then tears the session down.
func (s *session) run() {
	defer s.shutdown()
	_ = s.ws.SetReadDeadline(time.Now().Add(pongWait()))
	s.ws.SetPongHandler(func(string) error {
		return s.ws.SetReadDeadline(time.Now().Add(pongWait()))
	})
	go s.keepalive()
	for {
		_, msg, err := s.ws.ReadMessage()
		if err != nil {
			return
		}
		_ = s.ws.SetReadDeadline(time.Now().Add(pongWait()))
		if len(msg) < 5 {
			continue
		}
		op, id, payload := msg[0], binary.BigEndian.Uint32(msg[1:5]), msg[5:]
		switch op {
		case opOpen:
			if s.accept == nil {
				continue
			}
			s.mu.Lock()
			if len(s.streams) >= s.maxStreams {
				s.mu.Unlock()
				_ = s.send(opClose, id, nil)
				continue
			}
			st := newStream(s, id)
			s.streams[id] = st
			s.mu.Unlock()
			select {
			case s.accept <- st:
			default:
				st.Close()
			}
		case opData:
			s.mu.Lock()
			st := s.streams[id]
			s.mu.Unlock()
			// Only the read loop charges limIn and it is serial, so the
			// sleep is bounded by one frame; refresh the deadline after it
			// so the throttle itself can never trip pongWait.
			s.throttle(s.limIn, len(payload))
			_ = s.ws.SetReadDeadline(time.Now().Add(pongWait()))
			if st != nil && !st.push(payload) {
				st.Close()
			}
		case opWindow:
			if len(payload) < 4 {
				continue
			}
			s.mu.Lock()
			st := s.streams[id]
			s.mu.Unlock()
			if st != nil {
				st.addCredit(int(binary.BigEndian.Uint32(payload[:4])))
			}
		case opClose:
			s.mu.Lock()
			st := s.streams[id]
			delete(s.streams, id)
			s.mu.Unlock()
			if st != nil {
				st.remoteClose()
			}
		}
	}
}

// open starts a new stream to the peer.
func (s *session) open() (net.Conn, error) {
	select {
	case <-s.done:
		return nil, ErrTunnelClosed
	default:
	}
	s.mu.Lock()
	if len(s.streams) >= s.maxStreams {
		s.mu.Unlock()
		return nil, ErrTooManyStreams
	}
	id := s.next
	s.next += 2
	st := newStream(s, id)
	s.streams[id] = st
	s.mu.Unlock()
	if err := s.send(opOpen, id, nil); err != nil {
		s.forget(id)
		return nil, err
	}
	return st, nil
}

func (s *session) forget(id uint32) {
	s.mu.Lock()
	delete(s.streams, id)
	s.mu.Unlock()
}

type stream struct {
	s        *session
	id       uint32
	mu       sync.Mutex
	cond     *sync.Cond
	buf      []byte
	closed   bool // remote closed or locally closed
	deadline time.Time
	timer    *time.Timer
	credit   int // bytes we may still send before the peer grants more
	consumed int // bytes read locally but not yet returned as credit
}

func newStream(s *session, id uint32) *stream {
	st := &stream{s: s, id: id, credit: initialWindow}
	st.cond = sync.NewCond(&st.mu)
	return st
}

func (st *stream) push(p []byte) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return true
	}
	if len(st.buf)+len(p) > maxStreamBuffer {
		return false
	}
	st.buf = append(st.buf, p...)
	st.cond.Broadcast()
	return true
}

func (st *stream) addCredit(n int) {
	st.mu.Lock()
	st.credit += n
	st.cond.Broadcast()
	st.mu.Unlock()
}

func (st *stream) remoteClose() {
	st.mu.Lock()
	st.closed = true
	st.cond.Broadcast()
	st.mu.Unlock()
}

func (st *stream) Read(p []byte) (int, error) {
	st.mu.Lock()
	for len(st.buf) == 0 {
		if st.closed {
			st.mu.Unlock()
			return 0, io.EOF
		}
		if !st.deadline.IsZero() && !time.Now().Before(st.deadline) {
			st.mu.Unlock()
			return 0, timeoutError{}
		}
		st.cond.Wait()
	}
	n := copy(p, st.buf)
	st.buf = st.buf[n:]
	st.consumed += n
	grant := 0
	if st.consumed >= initialWindow/2 && !st.closed {
		grant, st.consumed = st.consumed, 0
	}
	st.mu.Unlock()
	if grant > 0 {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(grant))
		_ = st.s.send(opWindow, st.id, b[:])
	}
	return n, nil
}

func (st *stream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		st.mu.Lock()
		for st.credit == 0 && !st.closed {
			st.cond.Wait()
		}
		if st.closed {
			st.mu.Unlock()
			return written, io.ErrClosedPipe
		}
		n := min(len(p), maxChunk, st.credit)
		st.credit -= n
		st.mu.Unlock()
		if err := st.s.send(opData, st.id, p[:n]); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (st *stream) Close() error {
	st.mu.Lock()
	already := st.closed
	st.closed = true
	st.cond.Broadcast()
	st.mu.Unlock()
	st.s.forget(st.id)
	if !already {
		_ = st.s.send(opClose, st.id, nil)
	}
	return nil
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "hubtunnel: i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

type addr string

func (addr) Network() string  { return "hubtunnel" }
func (a addr) String() string { return string(a) }

func (st *stream) LocalAddr() net.Addr  { return addr("local") }
func (st *stream) RemoteAddr() net.Addr { return addr("tunnel") }

func (st *stream) SetDeadline(t time.Time) error { return st.SetReadDeadline(t) }

func (st *stream) SetReadDeadline(t time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.deadline = t
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	if !t.IsZero() {
		st.timer = time.AfterFunc(time.Until(t), func() {
			st.mu.Lock()
			st.cond.Broadcast()
			st.mu.Unlock()
		})
	}
	st.cond.Broadcast()
	return nil
}

// Writes are bounded by the session write deadline instead.
func (st *stream) SetWriteDeadline(time.Time) error { return nil }
