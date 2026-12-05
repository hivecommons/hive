package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

func writeSandboxVenv(t *testing.T, workspace string) string {
	t.Helper()
	venv := filepath.Join(workspace, sandboxVenvDir)
	if err := os.MkdirAll(filepath.Join(venv, "lib", "site-packages", "pkg"), 0o770); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"pyvenv.cfg", filepath.Join("lib", "site-packages", "pkg", "__init__.py")} {
		if err := os.WriteFile(filepath.Join(venv, f), []byte("x"), 0o660); err != nil {
			t.Fatal(err)
		}
	}
	return venv
}

func TestPruneFinishedSandboxWorkspace(t *testing.T) {
	t.Run("removes a virtualenv and keeps the rest", func(t *testing.T) {
		ws := t.TempDir()
		venv := writeSandboxVenv(t, ws)
		keep := filepath.Join(ws, "main.py")
		if err := os.WriteFile(keep, []byte("x"), 0o660); err != nil {
			t.Fatal(err)
		}
		got, err := pruneFinishedSandboxWorkspace(ws)
		if err != nil || got != venv {
			t.Fatalf("prune = %q, %v; want %q", got, err, venv)
		}
		if _, err := os.Lstat(venv); !os.IsNotExist(err) {
			t.Fatalf("virtualenv still present: %v", err)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("workspace file removed: %v", err)
		}
	})
	t.Run("leaves a .venv that is not a virtualenv", func(t *testing.T) {
		ws := t.TempDir()
		dir := filepath.Join(ws, sandboxVenvDir)
		if err := os.MkdirAll(dir, 0o770); err != nil {
			t.Fatal(err)
		}
		if got, err := pruneFinishedSandboxWorkspace(ws); err != nil || got != "" {
			t.Fatalf("prune = %q, %v; want nothing", got, err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf(".venv without pyvenv.cfg removed: %v", err)
		}
	})
	t.Run("leaves a symlinked .venv and its target", func(t *testing.T) {
		ws, elsewhere := t.TempDir(), t.TempDir()
		target := writeSandboxVenv(t, elsewhere)
		if err := os.Symlink(target, filepath.Join(ws, sandboxVenvDir)); err != nil {
			t.Fatal(err)
		}
		if got, err := pruneFinishedSandboxWorkspace(ws); err != nil || got != "" {
			t.Fatalf("prune = %q, %v; want nothing", got, err)
		}
		if _, err := os.Stat(filepath.Join(target, "pyvenv.cfg")); err != nil {
			t.Fatalf("symlink target touched: %v", err)
		}
	})
	t.Run("no workspace", func(t *testing.T) {
		if got, err := pruneFinishedSandboxWorkspace(""); err != nil || got != "" {
			t.Fatalf("prune = %q, %v", got, err)
		}
	})
}

// sandboxVenvLauncher builds a virtualenv in the workspace the way a Python
// repo's kick does, then either finishes or waits for cancellation.
type sandboxVenvLauncher struct {
	t             *testing.T
	waitForCancel bool
	venv          *string
}

func (l sandboxVenvLauncher) Run(ctx context.Context, spec sandbox.LaunchSpec) (sandbox.Result, error) {
	*l.venv = writeSandboxVenv(l.t, spec.Workspace)
	if l.waitForCancel {
		<-ctx.Done()
		return sandbox.Result{Stderr: ctx.Err().Error(), ExitCode: -1}, ctx.Err()
	}
	return sandbox.Result{Stdout: "done\n"}, nil
}

// A finished kick's virtualenv is removed from its workspace, which keeps
// its transcript; a kick that timed out keeps it for the hourly sweep
// (hivecommons/hive#21499).
func TestSandboxExecutorPrunesFinishedKickVirtualenv(t *testing.T) {
	var venv string
	exec := &SandboxExecutor{Runner: &sandboxFakeRunner{}, Launcher: sandboxVenvLauncher{t: t, venv: &venv}, Logger: quietTestLogger()}
	res, err := exec.Run(context.Background(), SandboxKickSpec{
		Agent: "quality", AgentConfig: configSnapshot{Backend: "claude"}, Message: "check",
		Org: "kubestellar", Repo: "hive", WorkspaceDir: t.TempDir(), Image: "agent-image",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if venv == "" {
		t.Fatal("launcher never ran")
	}
	if _, err := os.Lstat(venv); !os.IsNotExist(err) {
		t.Fatalf("finished kick's virtualenv still present: %v", err)
	}
	if _, err := os.Stat(res.TranscriptPath); err != nil {
		t.Fatalf("transcript removed with the virtualenv: %v", err)
	}

	venv = ""
	exec = &SandboxExecutor{Runner: &sandboxFakeRunner{}, Launcher: sandboxVenvLauncher{t: t, venv: &venv, waitForCancel: true}, Logger: quietTestLogger()}
	if _, err := exec.Run(context.Background(), SandboxKickSpec{
		Agent: "quality", AgentConfig: configSnapshot{Backend: "claude"}, Message: "check",
		Org: "kubestellar", Repo: "hive", WorkspaceDir: t.TempDir(), Image: "agent-image", Timeout: time.Millisecond,
	}); err == nil {
		t.Fatal("expected the kick to time out")
	}
	if _, err := os.Stat(filepath.Join(venv, "pyvenv.cfg")); err != nil {
		t.Fatalf("timed-out kick's virtualenv was pruned: %v", err)
	}
}
