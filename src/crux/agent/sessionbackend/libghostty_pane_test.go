//go:build libghostty

package sessionbackend

// The Pane surface and the tagged backend's failure branches run only in
// this lane: agent/tmuxcompat's suite drives them, but a package's scored
// coverage counts only its own tests, so the shared conformance and parity
// suites left them out of the figure the coverage gate scores — the tagged
// run's denominator includes libghostty.go and libghostty_pane.go (crux
// #613). These tests drive them in the package that owns them.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// asPane narrows a spawned session to the Pane the tagged backend always
// implements, so a change to that fails loudly instead of skipping.
func asPane(t *testing.T, s Session) Pane {
	t.Helper()
	p, ok := s.(Pane)
	if !ok {
		t.Fatalf("%T does not implement Pane", s)
	}
	return p
}

// spawnRows prints n numbered rows (prefix + "01"..) in a 20x6 terminal and
// returns the settled pane: 20 rows in a 6-row terminal leave the first 15 in
// the scrollback, which the range, frame and clear tests need.
func spawnRows(t *testing.T, b Backend, id, prefix string, n int) Pane {
	t.Helper()
	s := spawnIdle(t, b, SpawnOptions{ID: id, Cols: 20, Rows: 6, Argv: []string{"sh", "-c",
		fmt.Sprintf("i=0; while [ $i -lt %d ]; do i=$((i+1)); printf '%s%%02d\\n' $i; done; exec sleep 60", n, prefix)}})
	return asPane(t, s)
}

// refuseClosed asserts every pane operation refuses a released session
// instead of returning a silent success.
func refuseClosed(t *testing.T, p Pane) {
	t.Helper()
	for _, check := range []struct {
		name string
		call func() error
	}{
		{"Type", func() error { return p.Type("x") }},
		{"Send", func() error { return p.Send("x") }},
		{"Pipe", func() error { return p.Pipe("cat") }},
		{"Resize", func() error { return p.Resize(80, 24) }},
		{"ClearHistory", func() error { return p.ClearHistory() }},
	} {
		if err := check.call(); err == nil {
			t.Errorf("%s on a released session succeeded", check.name)
		}
	}
	for _, check := range []struct {
		name string
		call func() error
	}{
		{"Capture", func() error { _, err := p.Capture(); return err }},
		{"Screen", func() error { _, err := p.Screen(); return err }},
		{"State", func() error { _, err := p.State(); return err }},
		{"Frame", func() error { _, err := p.Frame(FrameRequest{}); return err }},
	} {
		if err := check.call(); !errors.Is(err, errClosed) {
			t.Errorf("%s on a released session = %v, want errClosed", check.name, err)
		}
	}
}

func TestLibghosttyPaneState(t *testing.T) {
	b, _ := NewLibghostty()
	if b.Kind() != KindLibghostty {
		t.Fatalf("Kind = %q", b.Kind())
	}
	s := asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-state", Cols: 30, Rows: 10, Argv: []string{"sh", "-c",
		"printf 'hi'; printf '\\033[?1000h\\033[?2004h'; exec sleep 60"}}))
	if pid := s.PID(); pid <= 1 {
		t.Errorf("PID = %d, want a live process", pid)
	}
	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	if st.Cols != 30 || st.Rows != 10 {
		t.Errorf("size = %dx%d, want 30x10", st.Cols, st.Rows)
	}
	if st.CursorX != 2 || st.CursorY != 0 {
		t.Errorf("cursor = %d,%d, want 2,0", st.CursorX, st.CursorY)
	}
	if !st.Mouse || !st.BracketedPaste {
		t.Errorf("mouse = %v, bracketed paste = %v; want both on", st.Mouse, st.BracketedPaste)
	}
	if st.AltScreen || st.History != 0 {
		t.Errorf("alt screen = %v, history = %d; want neither", st.AltScreen, st.History)
	}
	if st.Changed.IsZero() {
		t.Error("Changed was never set")
	}

	// The alternate screen is reported while the command may use it.
	s = asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-state-alt", Argv: []string{"sh", "-c",
		"printf '\\033[?1049halt-out'; exec sleep 60"}}))
	if st, _ = s.State(); !st.AltScreen {
		t.Error("a command on the alternate screen was not reported there")
	}
	// NoAlternateScreen drops the switch, so the output stays visible.
	s = asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-state-noalt", NoAlternateScreen: true,
		Argv: []string{"sh", "-c", "printf '\\033[?1049hno-alt-out'; exec sleep 60"}}))
	if st, _ = s.State(); st.AltScreen {
		t.Error("NoAlternateScreen let the command switch screens")
	}
	if out, _ := s.Capture(); !strings.Contains(out, "no-alt-out") {
		t.Errorf("output vanished with the alternate screen off: %q", out)
	}
	// SetAlternateScreen does the same after spawn, in both directions.
	s = asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-state-setalt", Argv: []string{"sh", "-c",
		"while read -r x; do printf '\\033[?1049hmark'; done"}}))
	s.SetAlternateScreen(false)
	if err := s.Type("one\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the withheld switch's output", func() bool {
		out, _ := s.Capture()
		return strings.Contains(out, "mark")
	})
	if st, _ = s.State(); st.AltScreen {
		t.Error("SetAlternateScreen(false) let the command switch screens")
	}
	s.SetAlternateScreen(true)
	if err := s.Type("two\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the allowed switch", func() bool {
		st, err := s.State()
		return err == nil && st.AltScreen
	})
}

func TestLibghosttyPaneCaptureRange(t *testing.T) {
	b, _ := NewLibghostty()
	s := spawnRows(t, b, "pane-range", "R", 20)
	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	h := st.History
	if h < 10 {
		t.Fatalf("history = %d, want the 20 rows to have scrolled", h)
	}
	// History rows are the first h printed rows; the window is exact.
	for _, tc := range []struct {
		name       string
		opts       CaptureOptions
		wantLines  []string
		wantPrefix bool
	}{
		{"last two history rows", CaptureOptions{Start: -2, End: -1},
			[]string{fmt.Sprintf("R%02d", h-1), fmt.Sprintf("R%02d", h)}, false},
		{"first two history rows", CaptureOptions{Start: -h, End: -h + 1},
			[]string{"R01", "R02"}, false},
		{"a negative start past the history clamps", CaptureOptions{Start: -9999, End: -9999},
			[]string{"R01"}, false},
		{"a start past the screen clamps", CaptureOptions{Start: 9999, End: 9999},
			[]string{""}, false},
		{"a reversed window swaps its ends", CaptureOptions{Start: 3, End: 1},
			[]string{"R17", "R18", "R19"}, false},
		{"the whole capture", CaptureOptions{Start: -h, End: st.Rows - 1},
			[]string{"R01", "R02"}, true},
	} {
		got, err := s.CaptureRange(tc.opts)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want := ""
		for _, line := range tc.wantLines {
			want += line + "\n"
		}
		if tc.wantPrefix {
			if !strings.HasPrefix(got, want) || !strings.Contains(got, "R20\n") {
				t.Errorf("%s = %q, want %q... through R20", tc.name, got, want)
			}
			continue
		}
		if got != want {
			t.Errorf("%s = %q, want %q", tc.name, got, want)
		}
	}

	// A line wider than the terminal joins into one row with Join, and is
	// split without it.
	wide := strings.Repeat("w", 45)
	s = asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-join", Cols: 20, Rows: 6, Argv: []string{"sh", "-c",
		"echo " + wide + "; echo end; exec sleep 60"}}))
	if got, err := s.CaptureRange(CaptureOptions{Start: 0, End: 2, Join: true}); err != nil || got != wide+"\n" {
		t.Errorf("joined capture = %q, %v; want the 45-char run as one line", got, err)
	}
	if got, err := s.CaptureRange(CaptureOptions{Start: 0, End: 0}); err != nil || got != wide[:20]+"\n" {
		t.Errorf("split capture = %q, %v; want the first 20 chars", got, err)
	}

	// Escapes keeps the styling a plain capture drops.
	s = asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-escapes", Argv: []string{"sh", "-c",
		"printf '\\033[31mred\\033[0m plain\\n'; exec sleep 60"}}))
	plain, err := s.CaptureRange(CaptureOptions{Start: 0, End: 0})
	if err != nil || plain != "red plain\n" {
		t.Errorf("plain capture = %q, %v; want red plain", plain, err)
	}
	styled, err := s.CaptureRange(CaptureOptions{Start: 0, End: 0, Escapes: true})
	if err != nil || !strings.Contains(styled, "red") || !strings.Contains(styled, "\x1b[") {
		t.Errorf("escaped capture = %q, %v; want the styling kept", styled, err)
	}
}

func TestLibghosttyPaneFrame(t *testing.T) {
	b, _ := NewLibghostty()
	s := asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-frame", Cols: 20, Rows: 6, Argv: []string{"sh", "-c",
		"printf 'ABCDEFGH\\nIJKLMNOP\\nQRSTUVWX\\nXYZ'; exec sleep 60"}}))
	f, err := s.Frame(FrameRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Cols != 20 || len(f.Lines) != 6 {
		t.Errorf("frame = %dx%d, want the pane's own 20x6", f.Cols, len(f.Lines))
	}
	if got := strings.TrimRight(f.Lines[0], " "); got != "ABCDEFGH" {
		t.Errorf("frame line 0 = %q, want ABCDEFGH", got)
	}
	if f.CursorX != 3 || f.CursorY != 3 || !f.Cursor {
		t.Errorf("cursor = %d,%d visible = %v; want 3,3 visible", f.CursorX, f.CursorY, f.Cursor)
	}
	if _, ok := f.Modes[2004]; !ok {
		t.Errorf("modes = %v, want the attach modes reported", f.Modes)
	}
	// A client smaller than the pane sees the rows around the cursor.
	f, err = s.Frame(FrameRequest{Cols: 10, Rows: 3})
	if err != nil {
		t.Fatal(err)
	}
	if f.Cols != 10 || len(f.Lines) != 3 {
		t.Errorf("small frame = %dx%d, want 10x3", f.Cols, len(f.Lines))
	}
	if got := strings.TrimRight(f.Lines[0], " "); got != "IJKLMNOP" {
		t.Errorf("small frame line 0 = %q, want IJKLMNOP", got)
	}
	if f.CursorX != 3 || f.CursorY != 2 {
		t.Errorf("small frame cursor = %d,%d, want 3,2", f.CursorX, f.CursorY)
	}
	// A selection highlights its span and reports the text under it. A
	// Span includes both ends, so X0:1..X1:3 covers B through D.
	f, err = s.Frame(FrameRequest{Select: &Span{X0: 1, Y0: 0, X1: 3, Y1: 0}})
	if err != nil {
		t.Fatal(err)
	}
	if f.Selected != "BCD" {
		t.Errorf("selected = %q, want BCD", f.Selected)
	}
	for _, want := range []string{"\x1b[0;7mBCD\x1b[0m", "\x1b[2G", "\x1b[5G"} {
		if !strings.Contains(f.Lines[0], want) {
			t.Errorf("highlighted line = %q, lacks %q", f.Lines[0], want)
		}
	}
	// A span across rows reads to the ends of the rows it covers.
	f, err = s.Frame(FrameRequest{Select: &Span{X0: 2, Y0: 0, X1: 4, Y1: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if f.Selected != "CDEFGH\nIJKLM" {
		t.Errorf("multi-row selection = %q, want CDEFGH\\nIJKLM", f.Selected)
	}
	// A span whose end precedes its start selects nothing.
	f, err = s.Frame(FrameRequest{Select: &Span{X0: 5, Y0: 1, X1: 2, Y1: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if f.Selected != "" {
		t.Errorf("reversed selection = %q, want nothing", f.Selected)
	}
	if got := strings.TrimRight(f.Lines[1], " "); got != "IJKLMNOP" {
		t.Errorf("line 1 after an empty selection = %q, want IJKLMNOP unhighlighted", got)
	}

	// Back scrolls into the history, clamped to what there is.
	s = spawnRows(t, b, "pane-frame-back", "F", 20)
	st, _ := s.State()
	f, err = s.Frame(FrameRequest{Rows: 6, Back: st.History})
	if err != nil {
		t.Fatal(err)
	}
	if f.Back != st.History {
		t.Errorf("Back = %d, want %d", f.Back, st.History)
	}
	if got := strings.TrimRight(f.Lines[0], " "); got != "F01" {
		t.Errorf("frame scrolled back = %q, want F01", got)
	}
	f, err = s.Frame(FrameRequest{Back: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if f.Back != st.History {
		t.Errorf("Back past the history = %d, want it clamped to %d", f.Back, st.History)
	}
}

func TestLibghosttyPaneClearHistory(t *testing.T) {
	b, _ := NewLibghostty()
	s := spawnRows(t, b, "pane-clear", "C", 20)
	if err := s.ClearHistory(); err != nil {
		t.Fatal(err)
	}
	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	if st.History != 0 {
		t.Errorf("history after the clear = %d, want 0", st.History)
	}
	out, err := s.Capture()
	if err != nil || !strings.Contains(out, "C20") {
		t.Errorf("Capture after the clear = %q, %v; want the visible screen kept", out, err)
	}
	if strings.Contains(out, "C01") {
		t.Error("the cleared scrollback stayed in the capture")
	}
}

func TestLibghosttyPaneExitStatus(t *testing.T) {
	b, _ := NewLibghostty()
	s, err := b.Spawn(SpawnOptions{ID: "pane-exit", Argv: []string{"sh", "-c", "printf bye; exit 7"}})
	if err != nil {
		t.Fatal(err)
	}
	p := asPane(t, s)
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the command never exited")
	}
	if p.ExitStatus() != 7 {
		t.Errorf("ExitStatus = %d, want 7", p.ExitStatus())
	}
	// WaitIdle returns at once once the command exited.
	if err := p.WaitIdle(context.Background(), time.Hour); err != nil {
		t.Errorf("WaitIdle on an exited session = %v", err)
	}
	// The exited-but-retained session refuses writes and pipes.
	if err := p.Pipe("cat"); err == nil {
		t.Error("Pipe on an exited session succeeded")
	}
	if err := p.Type("x"); err == nil {
		t.Error("Type on an exited session succeeded")
	}
	if out, err := p.Capture(); err != nil || !strings.Contains(out, "bye") {
		t.Errorf("Capture of the exited session = %q, %v; want bye retained", out, err)
	}
	// Hangup on an exited session releases without signalling anything.
	if err := p.Hangup(); err != nil {
		t.Fatalf("Hangup on an exited session = %v", err)
	}
	refuseClosed(t, p)

	// A killed command reports 128 + signal.
	p = asPane(t, spawnIdle(t, b, SpawnOptions{ID: "pane-killed", Argv: []string{"sleep", "60"}}))
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the killed command never exited")
	}
	if p.ExitStatus() != 137 {
		t.Errorf("ExitStatus after Kill = %d, want 137 (128+SIGKILL)", p.ExitStatus())
	}
	refuseClosed(t, p)
}

func TestLibghosttyPaneHangup(t *testing.T) {
	b, _ := NewLibghostty()
	dir := t.TempDir()
	out := filepath.Join(dir, "hup")
	// The pipe rides along so Hangup closes it after the release.
	s, err := b.Spawn(SpawnOptions{ID: "pane-hangup", Env: []string{"OUT=" + out},
		PipeCommand: "cat >'" + filepath.Join(dir, "piped") + "'",
		Argv:        []string{"sh", "-c", `trap 'echo caught >"$OUT"; exit 5' HUP; echo ready; sleep 60`}})
	if err != nil {
		t.Fatal(err)
	}
	// Wait for the trap to be installed before signalling, or a fast HUP
	// would hit the default action instead.
	abWaitFor(t, s, "ready")
	p := asPane(t, s)
	if err := p.Hangup(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the HUP trap", func() bool { return readFile(out) == "caught\n" })
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the command never exited after the hangup")
	}
	if p.ExitStatus() != 5 {
		t.Errorf("ExitStatus after the hangup = %d, want the trap's 5", p.ExitStatus())
	}
	refuseClosed(t, p)
}

// A background child holding the terminal open must not keep an exited
// command "running": the drain window bounds the wait.
func TestLibghosttyExitBehindHoldingChild(t *testing.T) {
	b, _ := NewLibghostty()
	s, err := b.Spawn(SpawnOptions{ID: "drain", Argv: []string{"sh", "-c", "sleep 300 & echo last; exit 0"}})
	if err != nil {
		t.Fatal(err)
	}
	p := asPane(t, s)
	defer p.Kill() // takes the holding child down with the group
	eventually(t, "the exit behind a holding child", p.Exited)
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done never closed behind a holding child")
	}
	if out, err := p.Capture(); err != nil || !strings.Contains(out, "last") {
		t.Errorf("Capture = %q, %v; want last retained", out, err)
	}
}

func TestLibghosttyWaitIdleCancelledContext(t *testing.T) {
	b, _ := NewLibghostty()
	s := spawnIdle(t, b, SpawnOptions{ID: "waitidle-ctx", Argv: []string{"sleep", "60"}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.WaitIdle(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitIdle on a cancelled context = %v, want context.Canceled", err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write refused") }

// attachOf narrows a session to the attacher the tagged backend implements.
func attachOf(t *testing.T, s Session) attacher {
	t.Helper()
	a, ok := s.(attacher)
	if !ok {
		t.Fatalf("%T has no Attach", s)
	}
	return a
}

func TestLibghosttyAttachEnds(t *testing.T) {
	b, _ := NewLibghostty()
	s := spawnIdle(t, b, SpawnOptions{ID: "attach-cancel", Argv: []string{"sleep", "60"}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	a := attachOf(t, s)
	go func() { done <- a.Attach(ctx, io.Discard) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Attach after cancel = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Attach never returned after cancel")
	}
	// A client that stopped reading ends the attach with its error.
	s = spawnIdle(t, b, SpawnOptions{ID: "attach-fail", Argv: []string{"sleep", "60"}})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if err := attachOf(t, s).Attach(ctx2, failingWriter{}); err == nil || !strings.Contains(err.Error(), "write refused") {
		t.Errorf("Attach to a failing writer = %v, want the write error", err)
	}
	// Attaching to a released session returns at once.
	s = spawnIdle(t, b, SpawnOptions{ID: "attach-closed", Argv: []string{"sh", "-c", "printf bye"}})
	eventually(t, "exit", s.Exited)
	_ = s.Kill()
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	if err := attachOf(t, s).Attach(ctx3, io.Discard); err != nil {
		t.Errorf("Attach after release = %v, want nil", err)
	}
}

func TestLibghosttySpawnRefusals(t *testing.T) {
	b, _ := NewLibghostty()
	if _, err := b.Spawn(SpawnOptions{}); err == nil {
		t.Error("Spawn without argv succeeded")
	}
	// A command that cannot start fails the spawn and closes what it
	// already opened: the pipe and the terminal.
	if _, err := b.Spawn(SpawnOptions{ID: "spawn-nobin", Argv: []string{"crux-no-such-binary"},
		PipeCommand: "cat"}); err == nil {
		t.Error("Spawn of a missing binary succeeded")
	}
	s, err := b.Spawn(SpawnOptions{ID: "spawn-live", Argv: []string{"sleep", "60"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill()
	// With nothing on PATH, the pipe command cannot start...
	t.Setenv("PATH", t.TempDir())
	if _, err := b.Spawn(SpawnOptions{ID: "spawn-nopipe", Argv: []string{"sleep", "60"},
		PipeCommand: "cat"}); err == nil || !strings.Contains(err.Error(), "pipe command") {
		t.Errorf("Spawn with an unstartable pipe = %v, want a pipe command error", err)
	}
	// ...and neither can the command itself.
	if _, err := b.Spawn(SpawnOptions{ID: "spawn-nopath", Argv: []string{"sleep", "60"}}); err == nil {
		t.Error("Spawn with nothing on PATH succeeded")
	}
	// A live session's Pipe reports a command that cannot start.
	if err := s.Pipe("cat"); err == nil {
		t.Error("Pipe with an unstartable command succeeded")
	}
}

func TestLibghosttySpawnID(t *testing.T) {
	b, _ := NewLibghostty()
	s, err := b.Spawn(SpawnOptions{Argv: []string{"sleep", "60"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill()
	if s.ID() != "s1" {
		t.Errorf("generated ID = %q, want s1", s.ID())
	}
}

func TestLibghosttyScrollbackLimit(t *testing.T) {
	b, _ := NewLibghostty()
	// libghostty-vt enforces the line limit at page granularity: pruning
	// removes whole historical pages, so it overshoots below the limit and
	// a limit under one page (about 192 rows at the default 120 columns)
	// cannot bind at all. A limit well above a page, with output well past
	// it, bounds the scrollback: 10000 rows in the 40-row default terminal
	// would leave 9961 rows of history unbounded, and land at 769 with the
	// limit — the oldest rows dropped, the newest kept.
	s := asPane(t, spawnIdle(t, b, SpawnOptions{ID: "spawn-scroll", ScrollbackLines: 1000, Argv: []string{"sh", "-c",
		"i=0; while [ $i -lt 10000 ]; do i=$((i+1)); printf 'S%05d\\n' $i; done; exec sleep 60"}}))
	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	if st.History > 1000 {
		t.Errorf("history = %d, want the 1000-row limit", st.History)
	}
	out, _ := s.Capture()
	if strings.Contains(out, "S00001") {
		t.Error("scrollback past the limit was retained")
	}
	if !strings.Contains(out, "S10000") {
		t.Error("the visible screen lost the last rows")
	}
}

// An exact-env session's pipe command still sees the host environment.
func TestLibghosttyExactEnvPipeEnv(t *testing.T) {
	b, _ := NewLibghostty()
	dir := t.TempDir()
	env := filepath.Join(dir, "pipe-env")
	spawnIdle(t, b, SpawnOptions{ID: "spawn-exact", ExactEnv: true, Env: []string{"X=1"},
		PipeCommand: "env >'" + env + "'", Argv: []string{"sleep", "60"}})
	eventually(t, "the pipe's env dump", func() bool { return readFile(env) != "" })
	if dump := readFile(env); !strings.Contains(dump, "PATH=") {
		t.Errorf("the pipe ran without the host env: %q", dump)
	}
}

func TestLibghosttyClipboard(t *testing.T) {
	b, _ := NewLibghostty()
	copied := make(chan string, 1)
	spawnIdle(t, b, SpawnOptions{ID: "clip", OnClipboard: func(text string) { copied <- text },
		Argv: []string{"sh", "-c", "printf '\\033]52;c;aGVsbG8=\\007'; exec sleep 60"}})
	select {
	case text := <-copied:
		if text != "hello" {
			t.Errorf("copied %q, want hello", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the OSC 52 copy never reached OnClipboard")
	}
	// Without a callback the copy is refused, not dropped on the floor: the
	// marker after it proves the sequence was parsed.
	s := spawnIdle(t, b, SpawnOptions{ID: "clip-denied", Argv: []string{"sh", "-c",
		"printf '\\033]52;c;aGVsbG8=\\007marker\\n'; exec sleep 60"}})
	if out := abWaitFor(t, s, "marker"); !strings.Contains(out, "marker") {
		t.Fatalf("the copy without a callback swallowed the output: %q", out)
	}
}

func TestLibghosttySendKeysEdges(t *testing.T) {
	b, _ := NewLibghostty()
	s := spawnIdle(t, b, SpawnOptions{ID: "keys-edges", Argv: []string{"sleep", "60"}})
	// A control character with no encoding is an error naming the key.
	if err := s.SendKeys("C-7"); err == nil || !strings.Contains(err.Error(), "C-7") {
		t.Errorf("SendKeys(C-7) = %v, want an error naming the key", err)
	}
	for _, tc := range []struct{ id, key, want string }{
		{"keys-c-question", "C-?", "\x7f"},
		{"keys-meta-semicolon", "M-;", "\x1b;"},
		{"keys-ctrl-upper", "C-X", "\x18"},
	} {
		rs, out := rawReader(t, b, tc.id, "")
		if err := rs.SendKeys(tc.key); err != nil {
			t.Fatalf("SendKeys(%q): %v", tc.key, err)
		}
		eventually(t, "input", func() bool { return len(readFile(out)) >= len(tc.want) })
		time.Sleep(50 * time.Millisecond)
		if got := readFile(out); got != tc.want {
			t.Errorf("SendKeys(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
}
