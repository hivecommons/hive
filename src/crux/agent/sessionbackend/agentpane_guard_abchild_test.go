package sessionbackend

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// abChildTmuxDirEnv names the file TestABChildTmuxDir writes the child's
// TMUX_TMPDIR to.
const abChildTmuxDirEnv = "CRUX_SB_AB_CHILD_TMUXDIR_OUT"

// abCrash's child must use the parent's private TMUX_TMPDIR, or the
// parent's kill-server misses the child's tmux server and the child's
// ht-* dir is never removed (hivecommons/hive#26327).
func TestABCrashChildKeepsParentTmuxDir(t *testing.T) {
	out := filepath.Join(t.TempDir(), "tmuxdir")
	child := exec.Command(os.Args[0], "-test.run=^TestABChildTmuxDir$")
	child.Env = append(os.Environ(),
		abDriverEnv+"="+filepath.Join(t.TempDir(), "unused.pid"),
		abChildTmuxDirEnv+"="+out)
	if b, err := child.CombinedOutput(); err != nil {
		t.Fatalf("child test binary failed: %v\n%s", err, b)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := os.Getenv("TMUX_TMPDIR"); string(got) != want {
		t.Fatalf("abCrash child TMUX_TMPDIR = %q, want the parent's %q", got, want)
	}
}

// TestABChildTmuxDir is TestABCrashChildKeepsParentTmuxDir's child process, not a test.
func TestABChildTmuxDir(t *testing.T) {
	out := os.Getenv(abChildTmuxDirEnv)
	if out == "" {
		t.Skip("helper process for TestABCrashChildKeepsParentTmuxDir")
	}
	if err := os.WriteFile(out, []byte(os.Getenv("TMUX_TMPDIR")), 0o600); err != nil {
		t.Fatal(err)
	}
}
