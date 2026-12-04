package agent

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// pluk_dirs_denied_test.go covers #21173: on a spoke where the pluk logs dir
// refuses the hive process write access, every agent launch failed to prepare
// its session log and logged the same WARN, tripping the repeated-error
// self-report, while the fallback `>>` created the log under the pane's umask.

// lockedPlukLogsDir returns a run dir whose logs/ is read+search only, the
// permission shape of a dir owned by another uid whose group excludes us.
func lockedPlukLogsDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permission checks")
	}
	runDir := filepath.Join(t.TempDir(), "pluk")
	if err := ensurePlukRunDirs(runDir); err != nil {
		t.Fatalf("ensure pluk dirs: %v", err)
	}
	logs := filepath.Join(runDir, "logs")
	t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
	return runDir
}

func lockDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("lock %s: %v", dir, err)
	}
}

// TestEnsurePlukLogFileReportsDeniedLogsDir pins the classification for both
// ways the dir refuses us: no log yet (the create is denied) and a log another
// uid left unopenable (the open and its replacement are both denied).
func TestEnsurePlukLogFileReportsDeniedLogsDir(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
	}{
		{"no existing log", false},
		{"unopenable existing log", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runDir := lockedPlukLogsDir(t)
			path := plukSessionLogPath(runDir, "hive-supervisor")
			if tc.existing {
				if err := os.WriteFile(path, nil, 0); err != nil {
					t.Fatalf("seed log: %v", err)
				}
			}
			lockDir(t, filepath.Dir(path))

			got, err := ensurePlukLogFile(runDir, "hive-supervisor")
			if err == nil {
				t.Fatalf("ensure pluk log file succeeded in a read-only logs dir, path=%q", got)
			}
			if !errors.Is(err, errPlukLogsDirDenied) {
				t.Errorf("error not classified as errPlukLogsDirDenied: %v", err)
			}
			if !errors.Is(err, fs.ErrPermission) {
				t.Errorf("underlying permission error not reachable: %v", err)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the log path %q", err, path)
			}
		})
	}
}

// TestLogPlukLogSetupFailureWarnsOnceForDeniedDir pins the reporting contract:
// the deployment-wide denial is one WARN per process, while a per-session
// failure is still a WARN on every launch.
func TestLogPlukLogSetupFailureWarnsOnceForDeniedDir(t *testing.T) {
	var buf bytes.Buffer
	m := testManager(0)
	m.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	agent := &AgentProcess{Name: "supervisor"}

	denied := errors.Join(errPlukLogsDirDenied, fs.ErrPermission)
	for range 3 {
		m.logPlukLogSetupFailure(agent, denied)
	}
	out := buf.String()
	if n := strings.Count(out, "level=WARN"); n != 1 {
		t.Fatalf("denied logs dir logged %d WARNs over 3 launches, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, "level=DEBUG"); n != 2 {
		t.Errorf("repeat launches logged %d DEBUGs, want 2:\n%s", n, out)
	}

	buf.Reset()
	other := errors.New("chmoding log: operation not permitted")
	for range 2 {
		m.logPlukLogSetupFailure(agent, other)
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 2 {
		t.Errorf("per-session failure logged %d WARNs over 2 launches, want 2:\n%s", n, buf.String())
	}
}

// TestPlukPipePaneCmdShellCreatesPeerReadableLog runs the pipe-pane command
// through a shell, as tmux does, under a 0077 umask with no pre-created log: the
// fallback the hive takes when the logs dir refuses it. The `>>` must still
// create a log peer agents can read.
func TestPlukPipePaneCmdShellCreatesPeerReadableLog(t *testing.T) {
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skipf("no true binary: %v", err)
	}
	logFile := filepath.Join(t.TempDir(), "hive-supervisor.jsonl")

	oldUmask := setUmask(0o077)
	defer setUmask(oldUmask)

	if out, err := exec.Command("sh", "-c", plukPipePaneCmd(truePath, "hive-supervisor", "claude", logFile)).CombinedOutput(); err != nil {
		t.Fatalf("pipe-pane command failed: %v\n%s", err, out)
	}
	info, err := os.Stat(logFile)
	if err != nil {
		t.Fatalf("stat %s: %v", logFile, err)
	}
	if got := info.Mode().Perm(); got != plukLogFileMode {
		t.Fatalf("shell-created log mode = %04o, want %04o; under the pane's 0077 umask peers cannot read it", got, plukLogFileMode)
	}
}
