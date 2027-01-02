package sessionbackend

import (
	"strings"
	"testing"
)

// Closes crux#595's sessionbackend residue: tmuxSession.run's failure arm —
// the wrapped error a failed tmux command returns — which the interface's
// other tests reach only through methods whose happy paths cover it first.

// run's failure names the command and carries tmux's own message, the way
// the methods built on it report a dead target.
func TestTmuxRunFailureIsWrapped(t *testing.T) {
	s := &tmuxSession{backend: NewTmux(), id: "crux-sb-no-such-session"}
	err := s.run("send-keys", "-t", exact(s.id), "--", "x")
	if err == nil {
		t.Fatal("run against a dead session succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "tmux send-keys") {
		t.Fatalf("error does not name the command: %v", err)
	}
}
