package sessionbackend

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The checks here pin the tmux behaviour pluk relies on. They run against
// every backend with literal expectations, so the tmux run proves the
// expectation and the libghostty run proves the match.

// eventually polls ok until it holds or the deadline passes. The ceiling is
// deliberately generous: these waits succeed in milliseconds, but on a
// loaded macOS CI runner (the whole suite under -race, the parity subtests
// in parallel) the tmux server can need well past ten seconds to reap a
// pipe command and clear #{pane_pipe} (#341), and a slower ceiling only
// delays the report of a wait that would fail anyway.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// rawReader spawns an app that puts the terminal in raw mode, prints setup,
// and records every input byte in the returned file.
func rawReader(t *testing.T, b Backend, id, setup string) (Session, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "input")
	s, err := b.Spawn(SpawnOptions{ID: id, Argv: []string{"sh", "-c",
		"stty raw -echo; printf '" + setup + "ready'; exec cat >'" + out + "'"}})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	t.Cleanup(func() { _ = s.Kill() })
	eventually(t, "raw reader", func() bool {
		screen, _ := s.Screen()
		return strings.Contains(screen, "ready")
	})
	return s, out
}

func parity(t *testing.T, b Backend) {
	for name, check := range map[string]func(*testing.T, Backend){
		"keys": conformKeys, "type": conformType, "paste": conformPaste,
		"queries": conformQueries, "screen": conformScreen, "scrollback": conformScrollback,
		"pipe": conformPipe, "pipe-literal": conformPipeLiteral, "large-input": conformLargeInput,
		"last-output": conformLastOutput, "resize": conformResize,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t, b)
		})
	}
}

func TestTmuxParity(t *testing.T) { parity(t, NewTmux()) }

// The server exits with its last session; one spawned at that moment must
// still start.
func TestTmuxSpawnWhileServerExits(t *testing.T) {
	b := NewTmux()
	var wg sync.WaitGroup
	for g := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 100 {
				s, err := b.Spawn(SpawnOptions{ID: fmt.Sprintf("exit-%d-%d", g, i), Argv: []string{"sleep", "60"}})
				if err != nil {
					t.Errorf("Spawn: %v", err)
					return
				}
				_ = s.Kill()
			}
		}()
	}
	wg.Wait()
}

func TestLibghosttyParity(t *testing.T) {
	b, err := NewLibghostty()
	if err != nil {
		t.Skipf("libghostty not built in: %v", err)
	}
	parity(t, b)
}

func conformKeys(t *testing.T, b Backend) {
	home, end := "\x1b[1~", "\x1b[4~"
	if b.Kind() == KindLibghostty {
		// xterm's encoding, matching the TERM both backends set.
		home, end = "\x1b[H", "\x1b[F"
	}
	for _, tc := range []struct{ name, setup, key, want string }{
		{"enter", "", "Enter", "\r"},
		{"escape", "", "Escape", "\x1b"},
		{"tab", "", "Tab", "\t"},
		{"btab", "", "BTab", "\x1b[Z"},
		{"bspace", "", "BSpace", "\x7f"},
		{"space", "", "Space", " "},
		{"ctrl-c", "", "C-c", "\x03"},
		{"caret-c", "", "^C", "\x03"},
		{"ctrl-d", "", "C-d", "\x04"},
		{"ctrl-u", "", "C-u", "\x15"},
		{"ctrl-bracket", "", "C-[", "\x1b"},
		{"meta-x", "", "M-x", "\x1bx"},
		{"meta-enter", "", "M-Enter", "\x1b\r"},
		{"up", "", "Up", "\x1b[A"},
		{"up-application", `\033[?1h`, "Up", "\x1bOA"},
		{"ctrl-left", "", "C-Left", "\x1b[1;5D"},
		{"home", "", "Home", home},
		{"end", "", "End", end},
		{"page-up", "", "PageUp", "\x1b[5~"},
		{"page-down", "", "NPage", "\x1b[6~"},
		{"delete", "", "DC", "\x1b[3~"},
		{"insert", "", "IC", "\x1b[2~"},
		{"f1", "", "F1", "\x1bOP"},
		{"f5", "", "F5", "\x1b[15~"},
		{"char", "", "y", "y"},
		{"not-a-key", "", "hello there", "hello there"},
		{"dash", "", "-l", "-l"},
		{"semicolon", "", "a;", "a;"},
		{"unicode", "", "é", "é"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, out := rawReader(t, b, "key-"+tc.name, tc.setup)
			if err := s.SendKeys(tc.key); err != nil {
				t.Fatalf("SendKeys(%q): %v", tc.key, err)
			}
			eventually(t, "input", func() bool { return len(readFile(out)) >= len(tc.want) })
			time.Sleep(50 * time.Millisecond)
			if got := readFile(out); got != tc.want {
				t.Fatalf("SendKeys(%q) = %q, want %q", tc.key, got, tc.want)
			}
		})
	}
}

func conformType(t *testing.T, b Backend) {
	// Bracketed paste is on: Type must not use it.
	s, out := rawReader(t, b, "type", `\033[?2004h`)
	want := "-n $HOME `x` \"q\" 'q' \\ ! Enter é;"
	if err := s.Type(want); err != nil {
		t.Fatal(err)
	}
	eventually(t, "typed text", func() bool { return len(readFile(out)) >= len(want) })
	if got := readFile(out); got != want {
		t.Fatalf("Type = %q, want %q", got, want)
	}
}

func conformPaste(t *testing.T, b Backend) {
	for _, tc := range []struct{ name, setup, want string }{
		{"plain", "", "one\rtwo"},
		{"bracketed", `\033[?2004h`, "\x1b[200~one\rtwo\x1b[201~"},
	} {
		s, out := rawReader(t, b, "paste-"+tc.name, tc.setup)
		if err := s.Send("one\ntwo"); err != nil {
			t.Fatal(err)
		}
		eventually(t, "paste", func() bool { return len(readFile(out)) >= len(tc.want) })
		if got := readFile(out); got != tc.want {
			t.Errorf("%s Send = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Agent TUIs ask the terminal questions at startup and some wait for the
// answer, so silence is not an option.
func conformQueries(t *testing.T, b Backend) {
	for _, tc := range []struct{ name, query, prefix, suffix string }{
		{"cursor position", `\033[3;7H\033[6n`, "\x1b[3;7", "R"},
		{"device status", `\033[5n`, "\x1b[0", "n"},
		{"device attributes", `\033[c`, "\x1b[?", "c"},
	} {
		_, out := rawReader(t, b, "query-"+strings.ReplaceAll(tc.name, " ", "-"), tc.query)
		eventually(t, tc.name+" reply", func() bool {
			got := readFile(out)
			return strings.HasPrefix(got, tc.prefix) && strings.HasSuffix(got, tc.suffix)
		})
	}
}

func conformScreen(t *testing.T, b Backend) {
	s := spawnIdle(t, b, SpawnOptions{ID: "screen", Cols: 20, Rows: 6, Argv: []string{"sh", "-c",
		`i=1; while [ $i -le 9 ]; do echo "old $i"; i=$((i+1)); done; printf 'a  \n\n0123456789012345678901234'; sleep 30`}})
	got, err := s.Screen()
	if err != nil {
		t.Fatal(err)
	}
	// The last six rows, wrapped where the terminal wrapped them.
	want := "old 8\nold 9\na\n\n01234567890123456789\n01234\n"
	if trimRows(got) != want {
		t.Fatalf("Screen = %q, want %q", got, want)
	}
	full, err := s.Capture()
	if err != nil || !strings.Contains(full, "old 1\n") || !strings.Contains(full, "0123456789012345678901234") {
		t.Fatalf("Capture = %q, %v; want scrollback and the wrapped line joined", full, err)
	}

	s = spawnIdle(t, b, SpawnOptions{ID: "screen-short", Cols: 20, Rows: 6, Argv: []string{"sh", "-c", "echo top; sleep 30"}})
	if got, _ := s.Screen(); got != "top\n\n\n\n\n\n" {
		t.Fatalf("Screen of a mostly empty terminal = %q, want one line per row", got)
	}
}

func trimRows(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.Join(lines, "\n")
}

func conformScrollback(t *testing.T, b Backend) {
	s := spawnIdle(t, b, SpawnOptions{ID: "scrollback", Argv: []string{"sh", "-c", "seq 1 4900; sleep 30"}})
	got, err := s.Capture()
	if err != nil || !strings.HasPrefix(got, "1\n2\n") || !strings.Contains(got, "\n4900") {
		t.Fatalf("Capture lost scrollback: %d bytes, %v", len(got), err)
	}
}

func conformPipe(t *testing.T, b Backend) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	s, err := b.Spawn(SpawnOptions{ID: "pipe", PipeCommand: "cat >>'" + first + "'; echo EOF >>'" + first + "'",
		Argv: []string{"sh", "-c", `echo very-first-output; stty -echo; while read -r l; do echo "out:$l"; done`}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill()
	eventually(t, "output printed at startup", func() bool { return strings.Contains(readFile(first), "very-first-output\r\n") })
	if !s.Piped() {
		t.Fatal("Piped = false with a pipe open")
	}
	line := func(text string) {
		t.Helper()
		if err := s.Type(text + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	line("one")
	eventually(t, "live output", func() bool { return strings.Contains(readFile(first), "out:one\r\n") })

	if err := s.Pipe("cat >>'" + second + "'"); err != nil {
		t.Fatal(err)
	}
	line("two")
	eventually(t, "output in the new pipe", func() bool { return strings.Contains(readFile(second), "out:two") })
	eventually(t, "EOF on the replaced pipe", func() bool { return strings.HasSuffix(readFile(first), "EOF\n") })
	if strings.Contains(readFile(first), "two") {
		t.Fatal("the replaced pipe still got output")
	}

	if err := s.Pipe(""); err != nil {
		t.Fatal(err)
	}
	eventually(t, "pipe closed", func() bool { return !s.Piped() })
	line("three")
	eventually(t, "output after close", func() bool { c, _ := s.Capture(); return strings.Contains(c, "out:three") })
	if strings.Contains(readFile(second), "three") {
		t.Fatal("a closed pipe still got output")
	}

	// A command that quits ends the pipe, not the session.
	if err := s.Pipe("exit 0"); err != nil {
		t.Fatal(err)
	}
	// tmux only learns that a pipe command has gone when a write to it
	// fails, so output written before the command exits leaves the pipe
	// open for as long as the pane stays quiet. Keep the pane talking.
	eventually(t, "dead pipe noticed", func() bool {
		if !s.Piped() {
			return true
		}
		line("four")
		return false
	})
	line("five")
	eventually(t, "session alive", func() bool { c, _ := s.Capture(); return strings.Contains(c, "out:five") })
}

// tmux expands formats and strftime in a pipe command; callers must not
// have to know which backend they are on.
func conformPipeLiteral(t *testing.T, b Backend) {
	out := filepath.Join(t.TempDir(), "out")
	literal := `#S #{pane_id} #(id) #[bold] ##[x] %H%% 100% ;`
	s, err := b.Spawn(SpawnOptions{ID: "pipe-literal", PipeCommand: "printf %s '" + literal + "' >'" + out + "';",
		Argv: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill()
	eventually(t, "pipe command", func() bool { return readFile(out) != "" })
	if got := readFile(out); got != literal {
		t.Fatalf("pipe command saw %q, want %q", got, literal)
	}
}

// More input than the PTY buffers, to an application that echoes all of it:
// input and output have to be serviced at the same time.
func conformLargeInput(t *testing.T, b Backend) {
	out := filepath.Join(t.TempDir(), "input")
	s, err := b.Spawn(SpawnOptions{ID: "large", Argv: []string{"sh", "-c",
		"stty raw -echo; echo ready; exec tee '" + out + "'"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill()
	eventually(t, "ready", func() bool { c, _ := s.Capture(); return strings.Contains(c, "ready") })
	text := strings.Repeat("0123456789abcdef", 16<<10) // 256 KiB
	start := time.Now()
	if err := s.Send(text); err != nil {
		t.Fatalf("Send of %d bytes: %v", len(text), err)
	}
	eventually(t, "all input", func() bool { return len(readFile(out)) >= len(text) })
	if readFile(out) != text {
		t.Fatal("large input arrived corrupted")
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("large input took %v", d)
	}
}

// Exited must not be reported before the output that preceded it.
func conformLastOutput(t *testing.T, b Backend) {
	for range 10 {
		s, err := b.Spawn(SpawnOptions{ID: "last-output", Argv: []string{"sh", "-c", "seq 1 3000; echo THE-END"}})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "exit", s.Exited)
		out, err := s.Capture()
		_ = s.Kill()
		if err != nil || !strings.Contains(out, "THE-END") {
			t.Fatalf("Capture at exit misses the last output (%d bytes, %v)", len(out), err)
		}
	}
}

func conformResize(t *testing.T, b Backend) {
	s := spawnIdle(t, b, SpawnOptions{ID: "resize", Argv: []string{"sh", "-c",
		"trap 'stty size' WINCH; echo up; while :; do sleep 0.1; done"}})
	if err := s.Resize(90, 25); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the application to see the new size", func() bool { c, _ := s.Capture(); return strings.Contains(c, "25 90") })
	for _, bad := range [][2]int{{0, 10}, {10, -1}, {70000, 10}} {
		if s.Resize(bad[0], bad[1]) == nil {
			t.Errorf("Resize(%v) succeeded, want an error", bad)
		}
	}
}
