package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/crux/agent/tmux"
)

// Both kinds of session, with and without their own uid, run on the selected
// program. Only the program differs: sockets and arguments stay the same.
func TestSessionsRunOnTheSelectedBackend(t *testing.T) {
	for backend, want := range map[string]string{"": "tmux", "libghostty": "crux-tmux"} {
		t.Run("backend="+backend, func(t *testing.T) {
			t.Setenv(tmux.BackendEnv, backend)
			m := &Manager{}
			for _, a := range []*AgentProcess{{}, {tmuxSocket: "hive-a"}} {
				if got := m.tmuxBaseArgs(a)[0]; got != want {
					t.Errorf("agent on socket %q runs %q, want %q", a.tmuxSocket, got, want)
				}
			}
			if got := m.tmuxBaseArgs(&AgentProcess{tmuxSocket: "hive-a"}); len(got) != 3 || got[1] != "-L" || got[2] != "hive-a" {
				t.Errorf("socket arguments: %q", got)
			}

			// su-exec's stand-in reports the command it was given.
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, userSuExecBinary), []byte("#!/bin/sh\necho \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":/usr/bin:/bin")
			out, err := execUserSessionTmux(context.Background(), "20001:20001", nil, "", "hive-sess-ab", "kill-server")
			if err != nil || string(out) != "20001:20001 "+want+" -L hive-sess-ab kill-server\n" {
				t.Errorf("user session ran %q, %v", out, err)
			}
		})
	}
}
