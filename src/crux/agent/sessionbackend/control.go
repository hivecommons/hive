package sessionbackend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// The control socket is how another process drives a session, the way the
// tmux client drives a tmux server. pluk speaks it for attach, send,
// sessions and watch --capture. The protocol is docs/session-control.md.

const (
	// maxRequest bounds one request line.
	maxRequest = 8 << 20
	// controlTimeout bounds reading a request and writing its reply.
	controlTimeout = 10 * time.Second
	// closeGrace bounds writing a reply once the socket is closing.
	closeGrace = time.Second

	// acceptErrLogInterval bounds how often an identical persistent Accept
	// failure leaves a log record (crux#441): the first is recorded at once,
	// and a retry storm — fd exhaustion can keep one coming every 50ms for
	// hours — must not flood the log.
	acceptErrLogInterval = 10 * time.Second
)

// safeName is pluk's session name rule: the name becomes a file name.
var safeName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ControlSocketPath is the control socket of session id under a pluk run dir.
func ControlSocketPath(runDir, id string) string {
	return filepath.Join(runDir, "sessions", id+".sock")
}

type controlRequest struct {
	Op         string   `json:"op"`
	Text       string   `json:"text,omitempty"`
	Keys       []string `json:"keys,omitempty"`
	Command    string   `json:"command,omitempty"`
	Scrollback bool     `json:"scrollback,omitempty"`
	Cols       int      `json:"cols,omitempty"`
	Rows       int      `json:"rows,omitempty"`
}

type controlReply struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	ID      string `json:"id,omitempty"`
	Backend Kind   `json:"backend,omitempty"`
	Exited  bool   `json:"exited"`
	Piped   bool   `json:"piped"`
	Text    string `json:"text,omitempty"`
}

// attacher is a session a terminal can be connected to.
type attacher interface {
	Attach(ctx context.Context, w io.Writer) error
}

// Control serves one session's control socket.
type Control struct {
	session Session
	kind    Kind
	path    string
	ln      net.Listener
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	// logger receives the control surface's records (crux#441): persistent
	// accept failures, unreadable requests, undelivered replies and the
	// socket's stop. Nil — what ServeControl passes — discards them all.
	logger *slog.Logger
}

// ControlOption configures how ServeControl serves a socket.
type ControlOption func(*Control)

// WithControlLogger directs the control socket's records to logger: the
// serving loop's persistent Accept failures, request reads that fail, reply
// writes that do not reach the client, and the socket's stop, all previously
// silent (crux#441). Without it the surface records nothing, as before.
func WithControlLogger(logger *slog.Logger) ControlOption {
	return func(c *Control) { c.logger = logger }
}

// ServeControl publishes s on its control socket under runDir. Only the
// calling user can connect. It fails if a live session holds the name.
func ServeControl(s Session, kind Kind, runDir string, opts ...ControlOption) (*Control, error) {
	if !safeName.MatchString(s.ID()) {
		return nil, fmt.Errorf("unsafe session name %q (want letters, digits, _ and -)", s.ID())
	}
	path := ControlSocketPath(runDir, s.ID())
	if err := privateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if errors.Is(err, syscall.EADDRINUSE) {
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			conn.Close()
			return nil, fmt.Errorf("session %q already exists", s.ID())
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("control socket %s: %w", path, dialErr)
		}
		// Left by a host that was killed.
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		ln, err = net.Listen("unix", path)
	}
	if err != nil {
		return nil, fmt.Errorf("control socket %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	c := &Control{session: s, kind: kind, path: path, ln: ln}
	for _, opt := range opts {
		opt(c)
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.wg.Add(1)
	go c.accept()
	return c, nil
}

// privateDir makes sure dir exists, is a real directory and belongs to this
// user: anyone who can write to it could replace a session's socket.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is not a directory owned by this user", dir)
	}
	return os.Chmod(dir, 0o700) // #nosec G302 -- 0700 on a directory (the session socket dir); G302 is a file-mode rule and this is the tightest dir mode
}

// Close stops serving and removes the socket. The session keeps running.
func (c *Control) Close() error {
	err := c.Stop()
	c.wg.Wait()
	return err
}

// Stop is Close without waiting for open connections. The name is free for
// another session when it returns.
func (c *Control) Stop() error {
	err := c.ln.Close() // also unlinks the socket
	c.cancel()
	c.logInfo("control socket stopped", "path", c.path)
	return err
}

// logInfo and logWarn leave a record when WithControlLogger supplied one; a
// nil logger discards, so a socket served without one is silent exactly as
// it was before crux#441.
func (c *Control) logInfo(msg string, args ...any) {
	if c.logger != nil {
		c.logger.Info(msg, args...)
	}
}

func (c *Control) logWarn(msg string, args ...any) {
	if c.logger != nil {
		c.logger.Warn(msg, args...)
	}
}

// acceptLogLimiter decides whether one more Accept failure deserves a log
// record (crux#441): the first does, a different error does, and an
// identical one does again only once per acceptErrLogInterval, so a socket
// that is dead for hours leaves a trail, not a flood.
type acceptLogLimiter struct {
	msg  string
	last time.Time
}

// allow reports whether err should be logged at now, recording it as the
// last logged failure when it says yes.
func (l *acceptLogLimiter) allow(err error, now time.Time) bool {
	msg := err.Error()
	if msg == l.msg && now.Sub(l.last) < acceptErrLogInterval {
		return false
	}
	l.msg, l.last = msg, now
	return true
}

func (c *Control) accept() {
	defer c.wg.Done()
	var limiter acceptLogLimiter
	for {
		conn, err := c.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Retried, not fatal (e.g. out of descriptors): the socket stays
			// bound and looks alive while refusing every connection, so the
			// failure needs both a counter and a bounded log record.
			recordControlAcceptError(c.ctx)
			if limiter.allow(err, time.Now()) {
				c.logWarn("control socket: accepting failed; retrying", "path", c.path, "err", err)
			}
			time.Sleep(50 * time.Millisecond) // e.g. out of descriptors
			continue
		}
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			defer conn.Close()
			c.handle(conn)
		}()
	}
}

func (c *Control) handle(conn net.Conn) {
	stop := context.AfterFunc(c.ctx, func() { conn.Close() })
	defer func() { stop() }()
	in := bufio.NewScanner(conn)
	in.Buffer(make([]byte, 0, 4096), maxRequest)
	_ = conn.SetDeadline(time.Now().Add(controlTimeout))
	if !in.Scan() {
		// A request that does not scan leaves a record when it failed for a
		// reason (truncated past maxRequest, deadline): the client's failed
		// control operation was the only trace until crux#441. A client that
		// connects and closes without sending — pluk's existence probe —
		// scans to EOF and stays silent.
		if err := in.Err(); err != nil {
			c.logWarn("control socket: reading request failed", "path", c.path, "err", err)
		}
		return
	}
	var req controlRequest
	if err := json.Unmarshal(in.Bytes(), &req); err != nil {
		c.reply(conn, "", fmt.Errorf("bad request: %w", err))
		return
	}
	recordControlRequest(c.ctx, req.Op)
	if req.Op == "attach" {
		c.attach(conn, in, req)
		return
	}
	// A request can end the session, and with it this socket. Its sender
	// still gets the reply.
	stop()
	stop = context.AfterFunc(c.ctx, func() { _ = conn.SetDeadline(time.Now().Add(closeGrace)) })
	text, err := c.do(req)
	// The operation may have used up the deadline (a blocked write).
	_ = conn.SetDeadline(time.Now().Add(controlTimeout))
	if c.ctx.Err() != nil {
		_ = conn.SetDeadline(time.Now().Add(closeGrace))
	}
	c.reply(conn, text, err)
}

func (c *Control) reply(conn net.Conn, text string, err error) {
	r := controlReply{
		OK: err == nil, ID: c.session.ID(), Backend: c.kind, Text: text,
		Exited: c.session.Exited(), Piped: c.session.Piped(),
	}
	if err != nil {
		r.Error = err.Error()
	}
	if err := json.NewEncoder(conn).Encode(r); err != nil {
		// The reply not reaching the client is the operation's only outcome;
		// until crux#441 it left no server-side trace.
		c.logWarn("control socket: writing reply failed", "path", c.path, "err", err)
	}
}

func (c *Control) do(req controlRequest) (string, error) {
	switch req.Op {
	case "info":
		return "", nil
	case "type":
		return "", c.session.Type(req.Text)
	case "keys":
		return "", c.session.SendKeys(req.Keys...)
	case "capture":
		if req.Scrollback {
			return c.session.Capture()
		}
		return c.session.Screen()
	case "pipe":
		return "", c.session.Pipe(req.Command)
	default:
		return "", fmt.Errorf("unknown op %q", req.Op)
	}
}

// attach connects a terminal: after the reply line the server sends raw
// screen updates, and the client sends type and resize requests, one per
// line, that get no reply. Either side closing the connection detaches.
func (c *Control) attach(conn net.Conn, in *bufio.Scanner, req controlRequest) {
	a, ok := c.session.(attacher)
	if !ok {
		c.reply(conn, "", fmt.Errorf("the %s backend has no attach here; use its own client", c.kind))
		return
	}
	if c.session.Exited() {
		c.reply(conn, "", errors.New("session exited"))
		return
	}
	if req.Cols > 0 && req.Rows > 0 {
		if err := c.session.Resize(req.Cols, req.Rows); err != nil {
			c.reply(conn, "", err)
			return
		}
	}
	c.reply(conn, "", nil)
	_ = conn.SetDeadline(time.Time{})
	ctx, detach := context.WithCancel(c.ctx)
	defer detach()
	go func() {
		defer detach()
		for in.Scan() {
			var r controlRequest
			if json.Unmarshal(in.Bytes(), &r) != nil {
				return
			}
			switch r.Op {
			case "type":
				_ = c.session.Type(r.Text)
			case "resize":
				_ = c.session.Resize(r.Cols, r.Rows)
			}
		}
	}()
	_ = a.Attach(ctx, deadlineWriter{conn})
}

// deadlineWriter drops a client that stopped reading.
type deadlineWriter struct{ net.Conn }

func (w deadlineWriter) Write(b []byte) (int, error) {
	_ = w.SetWriteDeadline(time.Now().Add(controlTimeout))
	return w.Conn.Write(b)
}
