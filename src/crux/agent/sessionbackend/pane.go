package sessionbackend

import (
	"fmt"
	"strings"
	"time"
)

// Pane is what a terminal multiplexer needs from a session beyond Session.
// agent/tmuxcompat builds its tmux-compatible server on it.
type Pane interface {
	Session
	// PID is the process id of the session's command.
	PID() int
	// Done is closed once the command has exited and its output is read.
	Done() <-chan struct{}
	// ExitStatus is the command's exit code (128+n after signal n).
	ExitStatus() int
	State() (PaneState, error)
	CaptureRange(CaptureOptions) (string, error)
	// ClearHistory drops the scrollback, keeping the visible screen.
	ClearHistory() error
	// SetAlternateScreen says whether the command may switch to the
	// alternate screen (tmux's alternate-screen option).
	SetAlternateScreen(allowed bool)
	// Frame renders what a client of the requested size should show.
	Frame(FrameRequest) (Frame, error)
	// Watch returns a channel that receives after every change, and a
	// function that ends the subscription.
	Watch() (changed <-chan struct{}, stop func())
	// Hangup closes the terminal, as a tmux server does when a session is
	// killed: the kernel sends SIGHUP and the command may clean up.
	Hangup() error
}

// PaneState describes a pane's terminal.
type PaneState struct {
	Cols, Rows       int
	History          int // scrollback rows above the screen
	CursorX, CursorY int
	AltScreen        bool
	Mouse            bool      // the command asked for mouse events
	BracketedPaste   bool      // the command wants pastes marked
	Changed          time.Time // last input or output
}

// CaptureOptions selects rows the way tmux capture-pane -S and -E do: row 0
// is the first visible row, negative rows are scrollback. Rows out of range
// are clamped.
type CaptureOptions struct {
	Start, End int
	Join       bool // join wrapped lines and keep trailing spaces (-J)
	Escapes    bool // include colours and attributes (-e)
}

// FrameRequest asks for a client's view of a pane.
type FrameRequest struct {
	Cols, Rows int   // client size; 0 means the pane's own
	Back       int   // rows scrolled back into history
	Select     *Span // highlighted text, in frame coordinates
}

// Span is a run of cells from (X0, Y0) to (X1, Y1), both included, in
// reading order.
type Span struct{ X0, Y0, X1, Y1 int }

// Frame is a rendered view.
type Frame struct {
	Cols     int
	Lines    []string // one styled line per row
	Selected string   // the text under FrameRequest.Select
	CursorX  int
	CursorY  int
	Cursor   bool // cursor visible
	// Modes holds the DEC private modes a client's terminal has to share so
	// that it encodes keys, pastes and mouse events for the command.
	Modes map[int]bool
	Back  int // FrameRequest.Back, limited to the history there is
}

// Painter turns frames into the bytes that update one terminal.
type Painter struct {
	cols   int
	lines  []string
	modes  map[int]bool
	cursor string
}

// Paint returns the bytes that bring the terminal up to date with f, or ""
// when nothing changed.
func (p *Painter) Paint(f Frame) string {
	var b strings.Builder
	if p.modes == nil {
		p.modes = map[int]bool{}
	}
	for _, m := range attachModes {
		if on := f.Modes[m]; on != p.modes[m] {
			p.modes[m] = on
			fmt.Fprintf(&b, "\x1b[?%d%c", m, map[bool]byte{true: 'h', false: 'l'}[on])
		}
	}
	if len(p.lines) != len(f.Lines) || p.cols != f.Cols {
		b.WriteString("\x1b[0m\x1b[2J")
		p.lines, p.cols, p.cursor = make([]string, len(f.Lines)), f.Cols, ""
	}
	for y, line := range f.Lines {
		if line != p.lines[y] {
			p.lines[y] = line
			// Clear first: after a full-width line the cursor still sits on
			// the last cell, which a trailing erase would wipe.
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m\x1b[2K%s\x1b[0m", y+1, line)
		}
	}
	cursor := fmt.Sprintf("\x1b[%d;%dH\x1b[?25%c", f.CursorY+1, f.CursorX+1, map[bool]byte{true: 'h', false: 'l'}[f.Cursor])
	if b.Len() == 0 && cursor == p.cursor {
		return ""
	}
	p.cursor = cursor
	return "\x1b[?2026h\x1b[?25l" + b.String() + cursor + "\x1b[?2026l"
}

// attachModes are the command's input modes an attached terminal must
// share: cursor keys, keypad, X10 to any-event mouse tracking, focus events,
// SGR mouse encoding and bracketed paste.
var attachModes = []int{1, 66, 1000, 1002, 1003, 1004, 1006, 2004}

// screenFilter adjusts a command's output where libghostty-vt and tmux treat
// the same sequence differently. It passes everything to write unchanged
// except CSI sequences ending in h, l or J, which csi may rewrite. A
// sequence split over two reads is held back until it is complete.
type screenFilter struct{ held []byte }

// maxCSI is the longest sequence worth holding back.
const maxCSI = 64

func (f *screenFilter) feed(b []byte, write func([]byte), csi func([]byte) []byte) {
	if len(f.held) > 0 {
		b = append(f.held, b...)
		f.held = nil
	}
	start := 0 // first byte not yet written
	for i := 0; i < len(b); {
		if b[i] != 0x1b {
			i++
			continue
		}
		end, complete := csiEnd(b[i:])
		if !complete {
			if i > start {
				write(b[start:i])
			}
			f.held = append([]byte(nil), b[i:]...)
			return
		}
		seq := b[i : i+end]
		if last := seq[len(seq)-1]; end > 2 && (last == 'h' || last == 'l' || last == 'J') {
			if i > start {
				write(b[start:i])
			}
			if out := csi(seq); len(out) > 0 {
				write(out)
			}
			start = i + end
		}
		i += end
	}
	if start < len(b) {
		write(b[start:])
	}
}

// csiEnd returns the length of the CSI sequence b starts with, or 1 if the
// escape starts something else. complete is false if more input is needed.
func csiEnd(b []byte) (n int, complete bool) {
	if len(b) == 1 {
		return 0, false
	}
	if b[1] != '[' {
		return 1, true
	}
	for i := 2; i < len(b) && i < maxCSI; i++ {
		switch c := b[i]; {
		case c >= 0x40 && c <= 0x7e:
			return i + 1, true
		case c < 0x20 || c > 0x3f:
			return 1, true
		}
	}
	return 1, len(b) >= maxCSI
}

// rewriteCSI applies tmux's rules to one sequence: with the alternate screen
// off the switch to it is ignored, and clearing the whole main screen moves
// its text into the scrollback first (CSI 22 J), so redraws stay readable.
func rewriteCSI(seq []byte, altAllowed bool, home, mainScreen func() bool) []byte {
	params := string(seq[2 : len(seq)-1])
	if seq[len(seq)-1] == 'J' {
		if (params == "2" || ((params == "" || params == "0") && home())) && mainScreen() {
			return []byte("\x1b[22J")
		}
		return seq
	}
	if altAllowed || !strings.HasPrefix(params, "?") {
		return seq
	}
	var keep []string
	for _, p := range strings.Split(params[1:], ";") {
		if p != "47" && p != "1047" && p != "1049" {
			keep = append(keep, p)
		}
	}
	if len(keep) == 0 {
		return nil
	}
	return []byte("\x1b[?" + strings.Join(keep, ";") + string(seq[len(seq)-1]))
}
