//go:build libghostty

package sessionbackend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"go.mitchellh.com/libghostty"
)

// LibghosttyBackend is the opt-in backend from docs/libghostty-pilot.md:
// creack/pty spawns the agent, PTY bytes feed a libghostty-vt shadow
// terminal, capture/send/wait are library calls (~0.16 MB/session
// marginal, 65 µs capture vs ~5 ms tmux CLI, measured 2026-12-18).
//
// Restart survival: unlike tmux, the PTY master dies with this process.
// A session that must outlive its creator runs under its own
// cmd/crux-session host; in-process callers rely on task retry. tmux
// stays the default until A/B proves the switch.
type LibghosttyBackend struct{ seq atomic.Int64 }

func NewLibghostty() (Backend, error) { return &LibghosttyBackend{}, nil }

func (b *LibghosttyBackend) Kind() Kind { return KindLibghostty }

// Scrollback limits. The line count matches the tmux backend's
// history-limit; the byte cap bounds sessions with heavily styled output.
const (
	scrollbackLines = 50000
	scrollbackBytes = 64 << 20
)

const (
	inputTimeout = 5 * time.Second
	// drainTimeout bounds how long an exited session waits for output still
	// in the PTY; a background child holding the terminal must not keep it
	// "running".
	drainTimeout = 500 * time.Millisecond
)

type ghosttySession struct {
	id   string
	cmd  *exec.Cmd
	ptmx *os.File
	term *libghostty.Terminal

	// inputMu orders writes to the PTY. It is separate from mu because a
	// write blocks while the application is not reading, and the
	// application may be blocked on output that only readLoop (which needs
	// mu) can take.
	inputMu sync.Mutex
	replies chan []byte // terminal query answers, written by replyLoop
	done    chan struct{}
	pipeEnv []string

	mu       sync.Mutex // guards everything below, and term
	pending  []byte     // query answers produced by the current term.Write
	lastAt   time.Time
	exited   bool
	status   int
	closed   bool
	eof      bool // the PTY has no more output
	noAlt    bool // ignore switches to the alternate screen
	filter   screenFilter
	pipe     *outputPipe
	watchers map[chan struct{}]struct{} // attached clients to wake on change
}

func (b *LibghosttyBackend) Spawn(opts SpawnOptions) (Session, error) {
	if err := opts.defaults(); err != nil {
		return nil, err
	}
	id := opts.ID
	if id == "" {
		id = fmt.Sprintf("s%d", b.seq.Add(1))
	}
	s := &ghosttySession{
		id:       id,
		replies:  make(chan []byte, 256),
		done:     make(chan struct{}),
		pipeEnv:  scrubbedEnv(nil),
		noAlt:    opts.NoAlternateScreen,
		lastAt:   time.Now(),
		watchers: map[chan struct{}]struct{}{},
	}
	lines := scrollbackLines
	if opts.ScrollbackLines > 0 {
		lines = opts.ScrollbackLines
	}
	term, err := libghostty.NewTerminal(
		libghostty.WithSize(uint16(opts.Cols), uint16(opts.Rows)),
		libghostty.WithMaxScrollbackLines(uint(lines)),
		libghostty.WithMaxScrollbackBytes(scrollbackBytes),
		// Without this, cursor position, device attribute and mode queries
		// go unanswered and TUIs that wait for the reply stall at startup.
		// Called inside term.Write, so mu is held.
		libghostty.WithWritePty(func(_ *libghostty.Terminal, data []byte) {
			s.pending = append(s.pending, data...)
		}),
		libghostty.WithClipboardWrite(func(_ *libghostty.Terminal, w libghostty.ClipboardWrite) libghostty.ClipboardWriteReply {
			if opts.OnClipboard == nil {
				return libghostty.ClipboardWriteReply{Result: libghostty.ClipboardWriteDenied}
			}
			for _, c := range w.Contents {
				if strings.HasPrefix(c.MIME, "text/plain") {
					opts.OnClipboard(string(c.Data))
					break
				}
			}
			return libghostty.ClipboardWriteReply{Result: libghostty.ClipboardWriteSuccess}
		}),
	)
	if err != nil {
		return nil, err
	}
	s.term = term
	if opts.ExactEnv {
		s.pipeEnv = os.Environ()
	}
	if opts.PipeCommand != "" {
		if s.pipe, err = startPipe(opts.PipeCommand, s.pipeEnv); err != nil {
			term.Close()
			return nil, fmt.Errorf("pipe command: %w", err)
		}
	}
	s.cmd = exec.Command(opts.Argv[0], opts.Argv[1:]...)
	s.cmd.Dir = opts.Dir
	s.cmd.Env = opts.environ()
	s.ptmx, err = pty.StartWithSize(s.cmd, &pty.Winsize{Rows: uint16(opts.Rows), Cols: uint16(opts.Cols)})
	if err != nil {
		if s.pipe != nil {
			s.pipe.close()
		}
		term.Close()
		return nil, err
	}
	if err := setNonblock(s.ptmx); err != nil {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
		s.ptmx.Close()
		if s.pipe != nil {
			s.pipe.close()
		}
		term.Close()
		return nil, err
	}
	drained := make(chan struct{})
	go s.readLoop(drained)
	go s.replyLoop(drained)
	go func() {
		_ = s.cmd.Wait()
		// Output printed just before the exit may still be in the PTY.
		select {
		case <-drained:
		case <-time.After(drainTimeout):
		}
		s.mu.Lock()
		s.exited = true
		s.status = exitStatus(s.cmd.ProcessState)
		s.wake()
		s.mu.Unlock()
		close(s.done)
	}()
	return s, nil
}

// setNonblock makes write deadlines and Close work on the PTY. It is opened
// in blocking mode, where Go accepts a deadline but write(2) ignores it: a
// send to an application that stopped reading would hang forever.
func setNonblock(f *os.File) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var setErr error
	if err := conn.Control(func(fd uintptr) { setErr = syscall.SetNonblock(int(fd), true) }); err != nil {
		return err
	}
	return setErr
}

func (s *ghosttySession) readLoop(drained chan struct{}) {
	defer close(drained)
	buf := make([]byte, 32768)
	for {
		n, err := s.ptmx.Read(buf)
		s.mu.Lock()
		if n > 0 && !s.closed {
			s.filter.feed(buf[:n], func(b []byte) { _, _ = s.term.Write(b) }, s.rewrite)
			s.lastAt = time.Now()
			if s.pipe != nil {
				s.pipe.write(buf[:n])
			}
			s.wake()
		}
		reply := s.pending
		s.pending = nil
		if err != nil {
			s.eof = true
			if s.pipe != nil {
				s.pipe.close()
			}
		}
		s.mu.Unlock()
		if len(reply) > 0 {
			select {
			case s.replies <- reply:
			default: // the application asks but never reads; do not stall
			}
		}
		if err != nil {
			return
		}
	}
}

// replyLoop writes query answers off the read path, so an application that
// is not reading its input cannot stop its output from being drained.
func (s *ghosttySession) replyLoop(drained <-chan struct{}) {
	for {
		select {
		case b := <-s.replies:
			_ = s.writePty(b)
		case <-drained:
			return
		}
	}
}

// wake marks the screen changed for attached clients. mu is held.
func (s *ghosttySession) wake() {
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *ghosttySession) ID() string { return s.id }

var errClosed = errors.New("session closed")

func (s *ghosttySession) Capture() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errClosed
	}
	return s.format(nil,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		libghostty.WithFormatterUnwrap(true), // as tmux capture-pane -J
		libghostty.WithFormatterTrim(true))
}

func (s *ghosttySession) Screen() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errClosed
	}
	cols, rows, err := s.size()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for y := range rows {
		line, err := s.cells(libghostty.PointTagActive, y, 0, cols-1,
			libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
			libghostty.WithFormatterTrim(true))
		if err != nil {
			return "", err
		}
		b.WriteString(strings.TrimRight(line, " "))
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// format and size need mu held.
func (s *ghosttySession) format(sel *libghostty.Selection, opts ...libghostty.FormatterOption) (string, error) {
	if sel != nil {
		opts = append(opts, libghostty.WithFormatterSelection(sel))
	}
	f, err := libghostty.NewFormatter(s.term, opts...)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return f.FormatString()
}

func (s *ghosttySession) size() (cols, rows int, err error) {
	c, err := s.term.Cols()
	if err != nil {
		return 0, 0, err
	}
	r, err := s.term.Rows()
	return int(c), int(r), err
}

// writeInput delivers user input. Input counts as activity: WaitIdle must
// measure quiet from the write, or it returns before the reply is read.
func (s *ghosttySession) writeInput(b []byte) error {
	if err := s.writePty(b); err != nil {
		return err
	}
	s.mu.Lock()
	s.lastAt = time.Now()
	s.mu.Unlock()
	return nil
}

func (s *ghosttySession) writePty(b []byte) error {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	s.mu.Lock()
	done := s.closed || s.exited
	s.mu.Unlock()
	if done {
		return errors.New("session exited or closed")
	}
	_ = s.ptmx.SetWriteDeadline(time.Now().Add(inputTimeout))
	_, err := s.ptmx.Write(b)
	_ = s.ptmx.SetWriteDeadline(time.Time{})
	return err
}

func (s *ghosttySession) Send(text string) error {
	s.mu.Lock()
	bracketed := false
	if !s.closed {
		on, err := s.term.Mode(libghostty.ModeBracketedPaste)
		bracketed = err == nil && on
	}
	s.mu.Unlock()
	return s.writeInput([]byte(encodePaste(text, bracketed)))
}

func (s *ghosttySession) Type(text string) error { return s.writeInput([]byte(text)) }

func (s *ghosttySession) SendKeys(keys ...string) error {
	for _, k := range keys {
		b := []byte(k)
		if spec, ok := parseKey(k); ok {
			var err error
			if b, err = s.encodeKey(spec); err != nil {
				return fmt.Errorf("key %q: %w", k, err)
			}
		}
		if err := s.writeInput(b); err != nil {
			return err
		}
	}
	return nil
}

var ghosttyKeys = map[string]libghostty.Key{
	"Enter": libghostty.KeyEnter, "Escape": libghostty.KeyEscape,
	"Tab": libghostty.KeyTab, "BTab": libghostty.KeyTab,
	"BSpace": libghostty.KeyBackspace, "Space": libghostty.KeySpace,
	"Up": libghostty.KeyArrowUp, "Down": libghostty.KeyArrowDown,
	"Left": libghostty.KeyArrowLeft, "Right": libghostty.KeyArrowRight,
	"Home": libghostty.KeyHome, "End": libghostty.KeyEnd,
	"PPage": libghostty.KeyPageUp, "NPage": libghostty.KeyPageDown,
	"DC": libghostty.KeyDelete, "IC": libghostty.KeyInsert,
	"F1": libghostty.KeyF1, "F2": libghostty.KeyF2, "F3": libghostty.KeyF3,
	"F4": libghostty.KeyF4, "F5": libghostty.KeyF5, "F6": libghostty.KeyF6,
	"F7": libghostty.KeyF7, "F8": libghostty.KeyF8, "F9": libghostty.KeyF9,
	"F10": libghostty.KeyF10, "F11": libghostty.KeyF11, "F12": libghostty.KeyF12,
}

// encodeKey encodes a key for the modes the application has set (cursor key
// mode, kitty keyboard protocol, ...).
func (s *ghosttySession) encodeKey(k keySpec) ([]byte, error) {
	if k.name == "" && !k.ctrl && !k.alt {
		return []byte(string(k.char)), nil
	}
	key, mods := libghostty.KeyUnidentified, libghostty.Mods(0)
	char := k.char
	if k.name != "" {
		key = ghosttyKeys[k.name]
		if k.name == "BTab" {
			mods |= libghostty.ModShift
		}
		if k.name == "Space" {
			char = ' '
		}
	} else if char >= 'a' && char <= 'z' {
		key = libghostty.KeyA + libghostty.Key(char-'a')
	} else if k.ctrl && char >= 'A' && char <= 'Z' {
		// tmux reads C-A as C-a.
		char += 'a' - 'A'
		key = libghostty.KeyA + libghostty.Key(char-'a')
	} else {
		// Punctuation depends on a keyboard layout; send what tmux sends.
		var b []byte
		if k.alt {
			b = append(b, 0x1b)
		}
		if !k.ctrl {
			return append(b, string(char)...), nil
		}
		if char == '?' {
			return append(b, 0x7f), nil
		}
		if char < '@' || char > '_' {
			return nil, errors.New("no control character")
		}
		return append(b, byte(char)&0x1f), nil
	}
	if k.ctrl {
		mods |= libghostty.ModCtrl
	}
	if k.alt {
		mods |= libghostty.ModAlt
	}
	if k.shift {
		mods |= libghostty.ModShift
	}
	ev, err := libghostty.NewKeyEvent()
	if err != nil {
		return nil, err
	}
	defer ev.Close()
	enc, err := libghostty.NewKeyEncoder()
	if err != nil {
		return nil, err
	}
	defer enc.Close()
	err = errors.Join(ev.SetAction(libghostty.KeyActionPress), ev.SetKey(key), ev.SetMods(mods))
	if char != 0 {
		err = errors.Join(err, ev.SetUTF8(string(char)), ev.SetUnshiftedCodepoint(char))
	}
	s.mu.Lock()
	if s.closed {
		err = errClosed
	}
	if err == nil {
		err = enc.SetFromTerminal(s.term)
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return enc.Encode(ev)
}

func (s *ghosttySession) Pipe(command string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.eof {
		return errors.New("session exited or closed")
	}
	if s.pipe != nil {
		s.pipe.close()
		s.pipe = nil
	}
	if command == "" {
		return nil
	}
	p, err := startPipe(command, s.pipeEnv)
	if err != nil {
		return err
	}
	s.pipe = p
	return nil
}

func (s *ghosttySession) Piped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pipe != nil && s.pipe.open()
}

func (s *ghosttySession) Resize(cols, rows int) error {
	if err := checkSize(cols, rows); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosed
	}
	if err := s.term.Resize(uint16(cols), uint16(rows), 0, 0); err != nil {
		return err
	}
	s.wake()
	return pty.Setsize(s.ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

// frameInterval caps repaints of an attached client.
const frameInterval = 30 * time.Millisecond

// Attach paints the live screen on w until the session exits, w fails or
// ctx ends. It repaints from the terminal state rather than relaying raw
// output: relayed queries would make the client's terminal answer them too.
func (s *ghosttySession) Attach(ctx context.Context, w io.Writer) error {
	ch, stop := s.Watch()
	defer stop()
	var p Painter
	for {
		// Read before the frame: output that arrives in between is painted.
		s.mu.Lock()
		done, closed := s.exited, s.closed
		s.mu.Unlock()
		if closed {
			return nil
		}
		f, err := s.Frame(FrameRequest{})
		if errors.Is(err, errClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		if out := p.Paint(f); out != "" {
			if _, err := io.WriteString(w, out); err != nil {
				return err
			}
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(frameInterval):
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

func (s *ghosttySession) Exited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited
}

func (s *ghosttySession) WaitIdle(ctx context.Context, idleFor time.Duration) error {
	for {
		if s.Exited() {
			return nil
		}
		s.mu.Lock()
		idle := time.Since(s.lastAt)
		s.mu.Unlock()
		if idle >= idleFor {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (s *ghosttySession) Kill() error {
	if pid := s.cmd.Process.Pid; pid > 1 {
		// pty.Start makes the child a session leader: kill the group so
		// grandchildren do not orphan holding the PTY.
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
			_ = s.cmd.Process.Kill()
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for !s.Exited() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	s.release()
	return nil
}

// release closes the terminal and lets the pipe command finish.
func (s *ghosttySession) release() {
	s.mu.Lock()
	pipe := s.pipe
	if !s.closed {
		s.closed = true
		if pipe != nil {
			pipe.close()
		}
		s.ptmx.Close()
		s.term.Close()
		s.wake()
	}
	s.mu.Unlock()
	if pipe != nil {
		pipe.waitFlushed(time.Second)
	}
}
