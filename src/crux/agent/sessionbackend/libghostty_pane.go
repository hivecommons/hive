//go:build libghostty

package sessionbackend

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"

	"go.mitchellh.com/libghostty"
)

var _ Pane = (*ghosttySession)(nil)

func exitStatus(st *os.ProcessState) int {
	if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return st.ExitCode()
}

func (s *ghosttySession) PID() int              { return s.cmd.Process.Pid }
func (s *ghosttySession) Done() <-chan struct{} { return s.done }

func (s *ghosttySession) ExitStatus() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *ghosttySession) Watch() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.watchers[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.watchers, ch)
		s.mu.Unlock()
	}
}

func (s *ghosttySession) SetAlternateScreen(allowed bool) {
	s.mu.Lock()
	s.noAlt = !allowed
	s.mu.Unlock()
}

// rewrite is screenFilter's hook. mu is held.
func (s *ghosttySession) rewrite(seq []byte) []byte {
	return rewriteCSI(seq, !s.noAlt, func() bool {
		x, errX := s.term.CursorX()
		y, errY := s.term.CursorY()
		return errX == nil && errY == nil && x == 0 && y == 0
	}, func() bool { return !s.altScreen() })
}

func (s *ghosttySession) altScreen() bool {
	screen, err := s.term.ActiveScreen()
	return err == nil && screen == libghostty.ScreenAlternate
}

func (s *ghosttySession) ClearHistory() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosed
	}
	_, err := s.term.Write([]byte("\x1b[3J"))
	s.wake()
	return err
}

func (s *ghosttySession) State() (PaneState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return PaneState{}, errClosed
	}
	cols, rows, err := s.size()
	history, errH := s.term.ScrollbackRows()
	x, errX := s.term.CursorX()
	y, errY := s.term.CursorY()
	mouse, errM := s.term.MouseTracking()
	paste, errP := s.term.Mode(libghostty.ModeBracketedPaste)
	return PaneState{
		Cols: cols, Rows: rows, History: int(history), CursorX: int(x), CursorY: int(y),
		AltScreen: s.altScreen(), Mouse: mouse, BracketedPaste: paste, Changed: s.lastAt,
	}, errors.Join(err, errH, errX, errY, errM, errP)
}

// cells formats columns x0 to x1 of row y. mu is held.
func (s *ghosttySession) cells(tag libghostty.PointTag, y, x0, x1 int, opts ...libghostty.FormatterOption) (string, error) {
	return s.block(tag, x0, y, x1, y, opts...)
}

func (s *ghosttySession) block(tag libghostty.PointTag, x0, y0, x1, y1 int, opts ...libghostty.FormatterOption) (string, error) {
	start, err := s.term.GridRef(libghostty.Point{Tag: tag, X: uint16(x0), Y: uint32(y0)})
	if err != nil {
		return "", err
	}
	end, err := s.term.GridRef(libghostty.Point{Tag: tag, X: uint16(x1), Y: uint32(y1)})
	if err != nil {
		return "", err
	}
	out, err := s.format(&libghostty.Selection{Start: *start, End: *end}, opts...)
	return strings.Trim(out, "\r\n"), err
}

func (s *ghosttySession) wrapped(y int) (bool, error) {
	ref, err := s.term.GridRef(libghostty.Point{Tag: libghostty.PointTagScreen, Y: uint32(y)})
	if err != nil {
		return false, err
	}
	row, err := ref.Row()
	if err != nil {
		return false, err
	}
	return row.Wrap()
}

var (
	plainText  = libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain)
	styledText = libghostty.WithFormatterFormat(libghostty.FormatterFormatVT)
	noExtras   = libghostty.WithFormatterExtras(libghostty.FormatterExtrasNone)
	trimmed    = libghostty.WithFormatterTrim(true)
	untrimmed  = libghostty.WithFormatterTrim(false)
)

func (s *ghosttySession) CaptureRange(o CaptureOptions) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errClosed
	}
	cols, rows, err := s.size()
	if err != nil {
		return "", err
	}
	history, err := s.term.ScrollbackRows()
	if err != nil {
		return "", err
	}
	first := max(0, min(max(o.Start, -int(history)), rows-1)+int(history))
	last := max(0, min(max(o.End, -int(history)), rows-1)+int(history))
	if last < first {
		first, last = last, first
	}
	opts := []libghostty.FormatterOption{plainText, trimmed}
	if o.Escapes {
		opts = []libghostty.FormatterOption{styledText, noExtras, trimmed}
	}
	var b strings.Builder
	if !o.Join {
		for y := first; y <= last; y++ {
			line, err := s.cells(libghostty.PointTagScreen, y, 0, cols-1, opts...)
			if err != nil {
				return "", err
			}
			if !o.Escapes {
				line = strings.TrimRight(line, " ")
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
		return b.String(), nil
	}
	opts[len(opts)-1] = untrimmed
	for y := first; y <= last; y++ {
		from := y
		for y < last {
			wrap, err := s.wrapped(y)
			if err != nil {
				return "", err
			}
			if !wrap {
				break
			}
			y++
		}
		line, err := s.block(libghostty.PointTagScreen, 0, from, cols-1, y, append(opts, libghostty.WithFormatterUnwrap(true))...)
		if err != nil {
			return "", err
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func (s *ghosttySession) Frame(r FrameRequest) (Frame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Frame{}, errClosed
	}
	cols, rows, err := s.size()
	if err != nil {
		return Frame{}, err
	}
	history, err := s.term.ScrollbackRows()
	if err != nil {
		return Frame{}, err
	}
	x, errX := s.term.CursorX()
	y, errY := s.term.CursorY()
	visible, errV := s.term.CursorVisible()
	if err := errors.Join(errX, errY, errV); err != nil {
		return Frame{}, err
	}
	if r.Cols == 0 {
		r.Cols = cols
	}
	if r.Rows == 0 {
		r.Rows = rows
	}
	f := Frame{Cols: r.Cols, Lines: make([]string, r.Rows), Modes: map[int]bool{}, Back: max(0, min(r.Back, int(history)))}
	for _, m := range attachModes {
		if f.Modes[m], err = s.term.Mode(libghostty.NewMode(uint16(m), false)); err != nil {
			return Frame{}, err
		}
	}
	// A client shorter than the pane sees the part the cursor is in.
	top := max(0, int(y)-r.Rows+1)
	first := int(history) + top - f.Back
	total := int(history) + rows
	width := min(cols, r.Cols)
	var selected []string
	for i := range f.Lines {
		if first+i >= total {
			break
		}
		if f.Lines[i], err = s.cells(libghostty.PointTagScreen, first+i, 0, width-1, styledText, noExtras, untrimmed); err != nil {
			return Frame{}, err
		}
		if r.Select != nil && i >= r.Select.Y0 && i <= r.Select.Y1 {
			text, err := s.highlight(&f, i, first+i, width, r.Select)
			if err != nil {
				return Frame{}, err
			}
			selected = append(selected, text)
		}
	}
	f.Selected = strings.Join(selected, "\n")
	f.CursorX, f.CursorY = min(int(x), r.Cols-1), int(y)-top+f.Back
	f.Cursor = visible && f.CursorY < r.Rows
	f.CursorY = min(f.CursorY, r.Rows-1)
	return f, nil
}

// highlight reverses the selected part of line i (screen row y) and returns
// its text.
func (s *ghosttySession) highlight(f *Frame, i, y, width int, sel *Span) (string, error) {
	x0, x1 := 0, width-1
	if i == sel.Y0 {
		x0 = min(max(sel.X0, 0), width-1)
	}
	if i == sel.Y1 {
		x1 = min(max(sel.X1, 0), width-1)
	}
	if x1 < x0 {
		return "", nil
	}
	text, err := s.cells(libghostty.PointTagScreen, y, x0, x1, plainText, trimmed)
	if err != nil {
		return "", err
	}
	line := "\x1b[0;7m" + text + "\x1b[0m"
	if x0 > 0 {
		before, err := s.cells(libghostty.PointTagScreen, y, 0, x0-1, styledText, noExtras, untrimmed)
		if err != nil {
			return "", err
		}
		// Unwritten cells are not in before: position by column.
		line = before + "\x1b[" + strconv.Itoa(x0+1) + "G" + line
	}
	if x1 < width-1 {
		after, err := s.cells(libghostty.PointTagScreen, y, x1+1, width-1, styledText, noExtras, untrimmed)
		if err != nil {
			return "", err
		}
		line += "\x1b[" + strconv.Itoa(x1+2) + "G" + after
	}
	f.Lines[i] = line
	return text, nil
}

func (s *ghosttySession) Hangup() error {
	s.mu.Lock()
	pipe := s.pipe
	s.mu.Unlock()
	// The command's whole process group, as the kernel signals a
	// terminal's foreground one when it hangs up: pty.Start makes the
	// command a session leader but never sets the slave's foreground
	// group, so closing the master reaches nobody, and the leader alone
	// would leave a foreground child running — and the command's HUP trap
	// waiting on it — past the hangup.
	if pid := s.cmd.Process.Pid; pid > 1 && !s.Exited() {
		_ = syscall.Kill(-pid, syscall.SIGHUP)
	}
	s.release()
	if pipe != nil {
		pipe.close()
	}
	return nil
}
