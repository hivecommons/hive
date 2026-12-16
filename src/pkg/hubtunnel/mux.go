package hubtunnel

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	opOpen  byte = 1
	opData  byte = 2
	opClose byte = 3

	maxChunk = 32 * 1024
	// maxStreamBuffer bounds unread bytes per stream; a peer that exceeds it
	// has its stream reset rather than growing memory without limit.
	maxStreamBuffer = 4 << 20
)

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
}

func newSession(ws *websocket.Conn, firstID uint32, maxStreams int, accept bool) *session {
	s := &session{ws: ws, streams: map[uint32]*stream{}, next: firstID, maxStreams: maxStreams, done: make(chan struct{})}
	if accept {
		s.accept = make(chan *stream, 16)
	}
	return s
}

func (s *session) send(op byte, id uint32, p []byte) error {
	buf := make([]byte, 5+len(p))
	buf[0] = op
	binary.BigEndian.PutUint32(buf[1:5], id)
	copy(buf[5:], p)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = s.ws.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return s.ws.WriteMessage(websocket.BinaryMessage, buf)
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
	for {
		_, msg, err := s.ws.ReadMessage()
		if err != nil {
			return
		}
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
			if st != nil && !st.push(payload) {
				st.Close()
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
}

func newStream(s *session, id uint32) *stream {
	st := &stream{s: s, id: id}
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

func (st *stream) remoteClose() {
	st.mu.Lock()
	st.closed = true
	st.cond.Broadcast()
	st.mu.Unlock()
}

func (st *stream) Read(p []byte) (int, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for len(st.buf) == 0 {
		if st.closed {
			return 0, io.EOF
		}
		if !st.deadline.IsZero() && !time.Now().Before(st.deadline) {
			return 0, timeoutError{}
		}
		st.cond.Wait()
	}
	n := copy(p, st.buf)
	st.buf = st.buf[n:]
	return n, nil
}

func (st *stream) Write(p []byte) (int, error) {
	st.mu.Lock()
	closed := st.closed
	st.mu.Unlock()
	if closed {
		return 0, io.ErrClosedPipe
	}
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > maxChunk {
			n = maxChunk
		}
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
