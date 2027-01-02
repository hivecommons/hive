package sessionbackend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// scriptedSession is a Session with an attach of its own, so the socket's
// side of attach is tested in builds without libghostty too.
type scriptedSession struct {
	mu     sync.Mutex
	calls  []string
	exited bool
}

func (s *scriptedSession) note(format string, args ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, fmt.Sprintf(format, args...))
	return nil
}

func (s *scriptedSession) seen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.calls, " ")
}

func (s *scriptedSession) ID() string                                    { return "scripted" }
func (s *scriptedSession) Capture() (string, error)                      { return "history", nil }
func (s *scriptedSession) Screen() (string, error)                       { return "screen", nil }
func (s *scriptedSession) Send(text string) error                        { return s.note("send:%s", text) }
func (s *scriptedSession) Type(text string) error                        { return s.note("type:%s", text) }
func (s *scriptedSession) SendKeys(keys ...string) error                 { return s.note("keys:%v", keys) }
func (s *scriptedSession) Pipe(command string) error                     { return s.note("pipe:%s", command) }
func (s *scriptedSession) Piped() bool                                   { return false }
func (s *scriptedSession) WaitIdle(context.Context, time.Duration) error { return nil }
func (s *scriptedSession) Exited() bool                                  { return s.exited }
func (s *scriptedSession) Kill() error                                   { return nil }
func (s *scriptedSession) Resize(cols, rows int) error {
	if err := checkSize(cols, rows); err != nil {
		return err
	}
	return s.note("resize:%dx%d", cols, rows)
}

func (s *scriptedSession) Attach(ctx context.Context, w io.Writer) error {
	if _, err := io.WriteString(w, "PAINT"); err != nil {
		return err
	}
	<-ctx.Done()
	return s.note("detached")
}

func serve(t *testing.T, s Session) string {
	t.Helper()
	dir := shortDir(t)
	c, err := ServeControl(s, KindLibghostty, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return dir
}

func dialAttach(t *testing.T, dir, id string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("unix", ControlSocketPath(dir, id))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	fmt.Fprintln(conn, `{"op":"attach","cols":90,"rows":30}`)
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var reply controlReply
	if err := json.Unmarshal(line, &reply); err != nil || !reply.OK {
		t.Fatalf("attach reply %s: %v", line, err)
	}
	return conn, r
}

func TestControlAttachProtocol(t *testing.T) {
	s := &scriptedSession{}
	dir := serve(t, s)
	conn, r := dialAttach(t, dir, s.ID())
	paint := make([]byte, 5)
	if _, err := io.ReadFull(r, paint); err != nil || string(paint) != "PAINT" {
		t.Fatalf("after the reply: %q, %v; want the screen", paint, err)
	}
	fmt.Fprintln(conn, `{"op":"type","text":"a"}`)
	fmt.Fprintln(conn, `{"op":"resize","cols":100,"rows":40}`)
	eventually(t, "requests in order", func() bool { return s.seen() == "resize:90x30 type:a resize:100x40" })
	conn.Close()
	eventually(t, "a closed client to detach", func() bool { return strings.HasSuffix(s.seen(), "detached") })

	bad, badReader := dialAttach(t, dir, s.ID())
	fmt.Fprintln(bad, "not json")
	if _, err := io.ReadAll(badReader); err != nil {
		t.Fatalf("a client that breaks the protocol should be hung up on: %v", err)
	}
}

func TestControlCloseDropsAttachedClients(t *testing.T) {
	s := &scriptedSession{}
	dir := shortDir(t)
	c, err := ServeControl(s, KindLibghostty, dir)
	if err != nil {
		t.Fatal(err)
	}
	_, r := dialAttach(t, dir, s.ID())
	// The screen follows the reply, so a Close before it arrives may drop it.
	paint := make([]byte, 5)
	if _, err := io.ReadFull(r, paint); err != nil || string(paint) != "PAINT" {
		t.Fatalf("after the reply: %q, %v; want the screen", paint, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(r); err != nil || len(rest) != 0 {
		t.Fatalf("client got %q, %v; want EOF", rest, err)
	}
	if _, err := os.Lstat(ControlSocketPath(dir, s.ID())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
}

func TestControlAttachRefusals(t *testing.T) {
	dir := serve(t, &scriptedSession{})
	if r := call(t, dir, "scripted", `{"op":"attach","cols":1000000,"rows":2}`); r.OK {
		t.Fatalf("absurd size accepted: %+v", r)
	}
	if r := call(t, serve(t, &scriptedSession{exited: true}), "scripted", `{"op":"attach"}`); r.Error != "session exited" {
		t.Fatalf("attach to an ended session = %+v", r)
	}
	if r := call(t, dir, "scripted", "{"); !strings.HasPrefix(r.Error, "bad request") {
		t.Fatalf("broken JSON = %+v", r)
	}
	if r := call(t, dir, "scripted", `{"op":"capture","scrollback":true}`); r.Text != "history" {
		t.Fatalf("scrollback capture = %+v", r)
	}
}

func TestControlSocketDirMustBePrivate(t *testing.T) {
	dir := shortDir(t)
	if err := os.WriteFile(filepath.Join(dir, "sessions"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ServeControl(&scriptedSession{}, KindLibghostty, dir); err == nil {
		t.Fatal("served under a path that is not a directory")
	}
	linked := shortDir(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, "sessions")); err != nil {
		t.Fatal(err)
	}
	if _, err := ServeControl(&scriptedSession{}, KindLibghostty, linked); err == nil {
		t.Fatal("served through a symlinked sessions directory")
	}
	if _, err := ServeControl(&scriptedSession{}, KindLibghostty, filepath.Join(shortDir(t), strings.Repeat("x", 120))); err == nil {
		t.Fatal("a path too long for a socket should fail")
	}
}

func TestSpawnControlledKillsTheSessionItCannotServe(t *testing.T) {
	b := NewTmux()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	dir := shortDir(t)
	opts := SpawnOptions{ID: "taken", Argv: []string{"cat"}}
	first, err := SpawnControlled(NewTmux(), opts, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Kill()
	if _, err := SpawnControlled(b, opts, dir); err == nil {
		t.Fatal("two live sessions share a control socket")
	}
}

func TestOutputPipe(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	p, err := startPipe("cat > "+quote(out), scrubbedEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !p.open() {
		t.Fatal("a running pipe reads as closed")
	}
	p.write([]byte("one "))
	p.write([]byte("two"))
	p.close()
	p.waitFlushed(5 * time.Second)
	p.write([]byte("late"))
	eventually(t, "queued output to arrive", func() bool { return readFile(out) == "one two" })
	if p.open() {
		t.Fatal("a closed pipe reads as open")
	}

	quits, err := startPipe("exec true", scrubbedEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a command that quit to be noticed", func() bool { return !quits.open() })
	quits.waitFlushed(5 * time.Second)

	stuck, err := startPipe("exec sleep 1", scrubbedEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	stuck.write(make([]byte, 1<<20))
	start := time.Now()
	stuck.waitFlushed(50 * time.Millisecond)
	if time.Since(start) > 900*time.Millisecond {
		t.Fatal("waitFlushed ignored its timeout")
	}
	eventually(t, "a write to a command that never read to end", func() bool { return !stuck.open() })
}
