package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("CRUX_TMUX_TEST_MAIN") != "" {
		main()
	}
	os.Exit(m.Run())
}

func TestExitStatusAndStreams(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	for _, tc := range []struct {
		args           []string
		code           int
		stdout, stderr string
	}{
		{[]string{"-V"}, 0, "tmux crux", ""},
		{[]string{"-S", socket, "has-session", "-t", "x"}, 1, "", "error connecting to " + socket},
	} {
		cmd := exec.Command(os.Args[0], tc.args...)
		cmd.Env = append(os.Environ(), "CRUX_TMUX_TEST_MAIN=1")
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		if cmd.ProcessState.ExitCode() != tc.code || !strings.HasPrefix(stdout.String(), tc.stdout) || !strings.HasPrefix(stderr.String(), tc.stderr) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", tc.args, cmd.ProcessState.ExitCode(), stdout.String(), stderr.String())
		}
	}
}
