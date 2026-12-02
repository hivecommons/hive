package datajanitor

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=a@b.c", "-c", "user.name=t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func TestHasUnsavedGitWork(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	plain := t.TempDir()
	if HasUnsavedGitWork(plain) {
		t.Fatal("non-git dir must not be guarded")
	}
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasUnsavedGitWork(repo) {
		t.Fatal("untracked file must be guarded")
	}
	gitIn(t, repo, "add", "f")
	gitIn(t, repo, "commit", "-q", "-m", "c")
	if !HasUnsavedGitWork(repo) {
		t.Fatal("unpushed commit must be guarded")
	}
}
