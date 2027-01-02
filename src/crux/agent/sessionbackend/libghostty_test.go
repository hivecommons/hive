//go:build libghostty

package sessionbackend

import (
	"strings"
	"testing"
	"time"
)

// An application that never reads must cost the sender a bounded wait, and
// must not block capture or kill meanwhile.
func TestLibghosttySendToStuckApp(t *testing.T) {
	b, _ := NewLibghostty()
	s := spawnIdle(t, b, SpawnOptions{ID: "stuck", Argv: []string{"sh", "-c", "stty raw -echo; echo up; sleep 60"}})
	sent := make(chan error, 1)
	go func() { sent <- s.Type(strings.Repeat("x", 1<<20)) }()
	time.Sleep(200 * time.Millisecond)
	if out, err := s.Capture(); err != nil || !strings.Contains(out, "up") {
		t.Fatalf("Capture during a blocked send = %q, %v", out, err)
	}
	select {
	case err := <-sent:
		if err == nil {
			t.Fatal("a send nobody read succeeded")
		}
	case <-time.After(inputTimeout + 5*time.Second):
		t.Error("a send nobody read never returned")
	}
	start := time.Now()
	_ = s.Kill()
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Kill took %v", d)
	}
}
