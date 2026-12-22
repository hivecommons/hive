//go:build libghostty

package sessionbackend

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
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
// The mitigation is shared-supervisor + task retry (the host re-queues
// the agent's task); a dtach-style shim is the fallback if retry is not
// enough. tmux stays the default until A/B proves the switch.
type LibghosttyBackend struct{ seq atomic.Int64 }

func NewLibghostty() (Backend, error) { return &LibghosttyBackend{}, nil }

func (b *LibghosttyBackend) Kind() Kind { return KindLibghostty }

type ghosttySession struct {
	id     string
	cmd    *exec.Cmd
	ptmx   *os.File
	term   *libghostty.Terminal
	mu     sync.Mutex
	ptyMu  sync.Mutex
	lastAt time.Time
	exited bool
	closed bool
}

func (b *LibghosttyBackend) Spawn(opts SpawnOptions) (Session, error) {
	if err := opts.defaults(); err != nil {
		return nil, err
	}
	// Retention matches the tmux backend's history-limit (scrollbackRows
	// lines), and the byte cap is lifted because tmux's limit is
	// lines-only: the library default (10 KB of scrollback) would prune
	// long before the line limit and Capture would lose history tmux
	// keeps.
	term, err := libghostty.NewTerminal(
		libghostty.WithSize(uint16(opts.Cols), uint16(opts.Rows)),
		libghostty.WithMaxScrollbackLines(scrollbackRows),
		libghostty.WithMaxScrollbackBytes(math.MaxUint),
	)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(opts.Argv[0], opts.Argv[1:]...)
	cmd.Dir = opts.Dir
	cmd.Env = scrubbedEnv(opts.Env)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(opts.Rows), Cols: uint16(opts.Cols)})
	if err != nil {
		term.Close()
		return nil, err
	}
	id := opts.ID
	if id == "" {
		id = fmt.Sprintf("s%d", b.seq.Add(1))
	}
	s := &ghosttySession{id: id, cmd: cmd, ptmx: ptmx, term: term, lastAt: time.Now()}
	// Answer terminal queries (DSR cursor-position, DA, mode reports):
	// a real TUI that waits for a reply stalls or exits without one.
	// Registered before the read loop starts, so no query is processed
	// before the handler exists.
	term.SetEffectWritePty(func(_ *libghostty.Terminal, data []byte) {
		// Runs inside term.Write on the read loop while s.mu is held:
		// must not take s.mu. writePty only touches the PTY.
		_ = s.writePty(data)
	})
	go func() {
		buf := make([]byte, 32768)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				s.mu.Lock()
				if !s.closed {
					term.Write(buf[:n])
					s.lastAt = time.Now()
				}
				s.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		s.exited = true
		s.mu.Unlock()
	}()
	return s, nil
}

func (s *ghosttySession) ID() string { return s.id }

func (s *ghosttySession) Capture() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errors.New("session closed")
	}
	opts := []libghostty.FormatterOption{
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		// Unwrap soft-wrapped lines and trim trailing whitespace, the
		// same text tmux's capture-pane -p -J returns.
		libghostty.WithFormatterUnwrap(true),
		libghostty.WithFormatterTrim(true),
	}
	// On the primary screen, select the visible rows plus the newest
	// captureHistoryRows of scrollback (tmux's -S -5000) instead of the
	// default active screen only, or Capture loses history tmux keeps.
	// The alternate screen a TUI draws on keeps no scrollback; format it
	// whole, as capture-pane does.
	screen, err := s.term.ActiveScreen()
	if err != nil {
		return "", err
	}
	if screen == libghostty.ScreenPrimary {
		sel, err := s.screenSelection()
		if err != nil {
			return "", err
		}
		opts = append(opts, libghostty.WithFormatterSelection(sel))
	}
	f, err := libghostty.NewFormatter(s.term, opts...)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return f.FormatString()
}

// screenSelection spans the newest captureHistoryRows rows of history
// plus the visible screen, in screen coordinates (PointTagScreen counts
// scrollback and active area as one grid). Caller holds s.mu, so the
// borrowed grid references stay valid through formatting.
func (s *ghosttySession) screenSelection() (*libghostty.Selection, error) {
	cols, err := s.term.Cols()
	if err != nil {
		return nil, err
	}
	rows, err := s.term.Rows()
	if err != nil {
		return nil, err
	}
	total, err := s.term.TotalRows()
	if err != nil {
		return nil, err
	}
	startY := uint32(0)
	if hist := total - uint(rows); hist > captureHistoryRows {
		startY = uint32(hist - captureHistoryRows)
	}
	start, err := s.term.GridRef(libghostty.Point{Tag: libghostty.PointTagScreen, X: 0, Y: startY})
	if err != nil {
		return nil, err
	}
	end, err := s.term.GridRef(libghostty.Point{
		Tag: libghostty.PointTagScreen, X: cols - 1, Y: uint32(total) - 1})
	if err != nil {
		return nil, err
	}
	return &libghostty.Selection{Start: *start, End: *end}, nil
}

// writePty writes to the PTY master, serialized against the write-pty
// effect callback. It takes no lock the callback could re-enter: the
// callback runs inside term.Write on the read loop, which holds s.mu.
// The deadline keeps a child that never reads its input from wedging
// the writer for good; a closed PTY returns ErrFileClosed.
func (s *ghosttySession) writePty(b []byte) error {
	s.ptyMu.Lock()
	defer s.ptyMu.Unlock()
	_ = s.ptmx.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := s.ptmx.Write(b)
	_ = s.ptmx.SetWriteDeadline(time.Time{})
	return err
}

func (s *ghosttySession) writeInput(text string) error {
	s.mu.Lock()
	if s.closed || s.exited {
		s.mu.Unlock()
		return errors.New("session exited or closed")
	}
	s.mu.Unlock()
	if err := s.writePty([]byte(text)); err != nil {
		return err
	}
	// Input is activity: WaitIdle must measure quiet from the write,
	// not from the last output, or it returns before the reply (echo,
	// the agent's answer) has been read back from the PTY.
	s.mu.Lock()
	s.lastAt = time.Now()
	s.mu.Unlock()
	return nil
}

func (s *ghosttySession) Send(text string) error {
	s.mu.Lock()
	bracketed := false
	if !s.closed {
		on, err := s.term.Mode(libghostty.ModeBracketedPaste)
		bracketed = err == nil && on
	}
	s.mu.Unlock()
	return s.writeInput(encodePaste(text, bracketed))
}

var keyBytes = map[string]string{
	"Enter": "\r", "C-c": "\x03", "C-d": "\x04", "Escape": "\x1b",
	"Tab": "\t", "BSpace": "\x7f", "Space": " ",
	"Up": "\x1b[A", "Down": "\x1b[B", "Right": "\x1b[C", "Left": "\x1b[D",
}

func (s *ghosttySession) SendKeys(keys ...string) error {
	for _, k := range keys {
		b, ok := keyBytes[k]
		if !ok {
			return fmt.Errorf("unsupported key %q", k)
		}
		if err := s.writeInput(b); err != nil {
			return err
		}
	}
	return nil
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
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		s.ptmx.Close()
		s.term.Close()
	}
	s.mu.Unlock()
	return nil
}
