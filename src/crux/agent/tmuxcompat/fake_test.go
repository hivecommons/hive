package tmuxcompat

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
)

// fakeBackend runs commands on real PTYs with a terminal that knows just
// enough for these tests: lines, scrollback, DEC private modes. Builds with
// -tags libghostty run the same tests on the real backend.
type fakeBackend struct{}

func (fakeBackend) Kind() sessionbackend.Kind { return "fake" }

func (fakeBackend) Spawn(o sessionbackend.SpawnOptions) (sessionbackend.Session, error) {
	cmd := exec.Command(o.Argv[0], o.Argv[1:]...)
	cmd.Dir, cmd.Env = o.Dir, o.Env
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(o.Cols), Rows: uint16(o.Rows)})
	if err != nil {
		return nil, err
	}
	p := &fakePane{
		id: o.ID, cmd: cmd, f: f, cols: o.Cols, rows: o.Rows, noAlt: o.NoAlternateScreen,
		copied: o.OnClipboard, lines: []string{""}, modes: map[int]bool{25: true},
		done: make(chan struct{}), watch: map[chan struct{}]bool{}, changed: time.Now(),
	}
	read := make(chan struct{})
	go p.read(read)
	go func() {
		_ = cmd.Wait()
		select {
		case <-read:
		case <-time.After(300 * time.Millisecond):
		}
		p.mu.Lock()
		p.exited = true
		p.notify()
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

type fakePane struct {
	id     string
	cmd    *exec.Cmd
	f      *os.File
	copied func(string)
	done   chan struct{}

	mu         sync.Mutex
	cols, rows int
	lines      []string
	held       string
	modes      map[int]bool
	noAlt, alt bool
	exited     bool
	changed    time.Time
	pipe       *exec.Cmd
	pipeIn     interface {
		Write([]byte) (int, error)
		Close() error
	}
	watch map[chan struct{}]bool
}

func (p *fakePane) notify() {
	p.changed = time.Now()
	for ch := range p.watch {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (p *fakePane) read(done chan struct{}) {
	defer close(done)
	buf := make([]byte, 4096)
	for {
		n, err := p.f.Read(buf)
		p.mu.Lock()
		if p.pipeIn != nil && n > 0 {
			_, _ = p.pipeIn.Write(buf[:n])
		}
		p.output(p.held + string(buf[:n]))
		p.notify()
		p.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (p *fakePane) output(s string) {
	p.held = ""
	for s != "" {
		last := &p.lines[len(p.lines)-1]
		switch {
		case s[0] == '\n':
			p.lines = append(p.lines, "")
		case strings.HasPrefix(s, "\x1b]52;c;"):
			if end := strings.IndexByte(s, 7); end > 0 {
				p.copied("copied")
				s = s[end:]
			}
		case s[0] == 0x1b:
			end := strings.IndexAny(s, "hlJHmKG")
			if end < 0 {
				p.held = s
				return
			}
			if mode, ok := strings.CutPrefix(s[:end], "\x1b[?"); ok {
				n, _ := strconv.Atoi(mode)
				if n == 1049 {
					p.alt = !p.noAlt && s[end] == 'h'
				} else {
					p.modes[n] = s[end] == 'h'
				}
			}
			s = s[end:]
		case s[0] >= ' ':
			*last += s[:1]
		}
		s = s[1:]
	}
}

func (p *fakePane) history() int { return max(0, len(p.lines)-p.rows) }

func (p *fakePane) ID() string { return p.id }
func (p *fakePane) Capture() (string, error) {
	return p.CaptureRange(sessionbackend.CaptureOptions{Start: -1 << 30, End: 1 << 30})
}
func (p *fakePane) Screen() (string, error) {
	return p.CaptureRange(sessionbackend.CaptureOptions{End: 1 << 30})
}
func (p *fakePane) Send(text string) error { return p.Type(text) }

func (p *fakePane) Type(text string) error {
	p.mu.Lock()
	exited := p.exited
	p.mu.Unlock()
	if exited {
		return errors.New("exited")
	}
	_, err := p.f.WriteString(text)
	return err
}

func (p *fakePane) SendKeys(keys ...string) error {
	names := map[string]string{"Enter": "\r", "C-c": "\x03", "Escape": "\x1b"}
	for _, k := range keys {
		if s, ok := names[k]; ok {
			k = s
		}
		if err := p.Type(k); err != nil {
			return err
		}
	}
	return nil
}

func (p *fakePane) Pipe(command string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pipeIn != nil {
		p.pipeIn.Close()
		p.pipeIn = nil
	}
	if command == "" {
		return nil
	}
	p.pipe = exec.Command("sh", "-c", command)
	in, err := p.pipe.StdinPipe()
	if err != nil {
		return err
	}
	p.pipeIn = in
	return p.pipe.Start()
}

func (p *fakePane) Piped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pipeIn != nil
}

func (p *fakePane) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cols, p.rows = cols, rows
	p.notify()
	return pty.Setsize(p.f, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
}

func (p *fakePane) WaitIdle(context.Context, time.Duration) error { return nil }

func (p *fakePane) Exited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exited
}

func (p *fakePane) Kill() error { return p.Hangup() }

func (p *fakePane) Hangup() error {
	if !p.Exited() {
		_ = p.cmd.Process.Signal(syscall.SIGHUP)
	}
	return p.f.Close()
}

func (p *fakePane) PID() int              { return p.cmd.Process.Pid }
func (p *fakePane) Done() <-chan struct{} { return p.done }

// ExitStatus reads cmd.ProcessState, which is only set once the wait
// goroutine reaps the process; a pane marked dead before that (a respawn
// whose spawn failed right after the drop) reports the hangup instead.
func (p *fakePane) ExitStatus() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.exited {
		return 129
	}
	return p.cmd.ProcessState.ExitCode()
}

func (p *fakePane) State() (sessionbackend.PaneState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return sessionbackend.PaneState{
		Cols: p.cols, Rows: p.rows, History: p.history(),
		CursorX: len(p.lines[len(p.lines)-1]), CursorY: min(len(p.lines), p.rows) - 1,
		AltScreen: p.alt, Mouse: p.modes[1000], BracketedPaste: p.modes[2004], Changed: p.changed,
	}, nil
}

func (p *fakePane) CaptureRange(o sessionbackend.CaptureOptions) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h := p.history()
	var b strings.Builder
	for y := max(o.Start, -h); y <= min(o.End, p.rows-1); y++ {
		if h+y < len(p.lines) {
			b.WriteString(p.lines[h+y])
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func (p *fakePane) ClearHistory() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines = p.lines[p.history():]
	return nil
}

func (p *fakePane) SetAlternateScreen(allowed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.noAlt = !allowed
}

func (p *fakePane) Frame(r sessionbackend.FrameRequest) (sessionbackend.Frame, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f := sessionbackend.Frame{Cols: r.Cols, Lines: make([]string, r.Rows), Cursor: true, Modes: map[int]bool{}, Back: r.Back}
	for m, on := range p.modes {
		f.Modes[m] = on
	}
	first := p.history() - r.Back
	for i := range f.Lines {
		if y := first + i; y < len(p.lines) {
			f.Lines[i] = p.lines[y]
		}
	}
	if s := r.Select; s != nil && s.Y0 == s.Y1 {
		line := f.Lines[s.Y0]
		f.Selected = line[min(s.X0, len(line)):min(s.X1+1, len(line))]
	}
	return f, nil
}

func (p *fakePane) Watch() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.watch[ch] = true
	return ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.watch, ch)
	}
}
