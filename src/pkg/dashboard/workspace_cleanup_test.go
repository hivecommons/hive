package dashboard

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

func TestIsSkippedEntry(t *testing.T) {
	skipped := []string{
		".cache", ".config", ".npm-cache", "bin",
		"beads.json", "stats.json",
		".agents", ".cursor", ".windsurf", ".clinerules", ".github", ".opencode",
		".copilot-session",
		".some-dotfile",
	}
	for _, name := range skipped {
		if !isSkippedEntry(name) {
			t.Errorf("expected %q to be skipped", name)
		}
	}

	notSkipped := []string{
		"console-fix-20041", "scanner-fix-20053", "docs-repo",
		"console", "fix-pr", "go-build-cache", "repos",
		"analysis.txt", "create_pr.py",
	}
	for _, name := range notSkipped {
		if isSkippedEntry(name) {
			t.Errorf("expected %q to NOT be skipped", name)
		}
	}
}

func TestRemoveTree(t *testing.T) {
	root := t.TempDir()

	// Create a nested directory tree
	nested := filepath.Join(root, "stale-workspace", "sub", "deep")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "file.txt"), []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(root, "stale-workspace")
	if err := removeTree(target); err != nil {
		t.Fatalf("removeTree failed: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected target to be removed, got: %v", err)
	}
}

func TestRemoveTreeReadOnlyDir(t *testing.T) {
	root := t.TempDir()

	dir := filepath.Join(root, "readonly-dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "locked.txt"), []byte("test"), 0o444); err != nil {
		t.Fatal(err)
	}
	// Make dir read-only so os.RemoveAll would fail without chmod
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}

	if err := removeTree(dir); err != nil {
		t.Fatalf("removeTree failed on read-only dir: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected dir to be removed")
	}
}

func TestRemoveTreeAsOwnerReadOnlySymlink(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(root, "commands")
	shim := "#!/bin/sh\nshift\nprintf '%s\\n' \"$1\" >> \"$CLEANUP_COMMAND_LOG\"\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "su-exec"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLEANUP_COMMAND_LOG", logPath)

	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o755) })
	externalFile := filepath.Join(outside, "file")
	if err := os.WriteFile(externalFile, []byte("keep"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o555); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, "workspace")
	module := filepath.Join(tree, "pkg", "mod")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "file"), []byte("module"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(module, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(module, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(module, 0o755) })

	if err := removeTreeAsOwner(tree, "test-owner"); err != nil {
		t.Fatalf("owner removal failed: %v", err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatalf("workspace remains: %v", err)
	}
	commands, err := os.ReadFile(logPath)
	if err != nil || string(commands) != "chmod\nrm\n" {
		t.Fatalf("owner commands = %q, err = %v; want chmod then rm", commands, err)
	}
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o555 {
		t.Fatalf("symlink target permissions changed: info = %v, err = %v", info, err)
	}
	data, err := os.ReadFile(externalFile)
	if err != nil || string(data) != "keep" {
		t.Fatalf("symlink target contents = %q, err = %v", data, err)
	}
	link := filepath.Join(root, "root-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := removeTreeAsOwner(link, "test-owner"); err != nil {
		t.Fatalf("owner removal of symlink failed: %v", err)
	}
	info, err = os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o555 {
		t.Fatalf("root symlink target permissions changed: info = %v, err = %v", info, err)
	}
	commands, err = os.ReadFile(logPath)
	if err != nil || string(commands) != "chmod\nrm\nrm\n" {
		t.Fatalf("owner commands = %q, err = %v; want no chmod for root symlink", commands, err)
	}
}

func TestFileOwnerName(t *testing.T) {
	f := filepath.Join(t.TempDir(), "owned.txt")
	if err := os.WriteFile(f, []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := fileOwnerName(f)
	if err != nil {
		t.Fatalf("fileOwnerName failed: %v", err)
	}
	if name == "" {
		t.Fatal("expected non-empty owner name")
	}
}

func TestFileOwnerNameNotExist(t *testing.T) {
	_, err := fileOwnerName("/nonexistent/path/xyz")
	if err == nil {
		t.Fatal("expected error for non-existent path")
	}
}

func TestSweepWorkspacesSkipsRecent(t *testing.T) {
	root := t.TempDir()

	// Create agent dir with a recent workspace
	agentDir := filepath.Join(root, "test-agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsDir := filepath.Join(agentDir, "recent-workspace")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Verify the recent workspace would not be removed by age check
	info, err := os.Stat(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	age := time.Since(info.ModTime())
	if age >= workspaceMaxAge() {
		t.Fatalf("test workspace should be recent, got age %v", age)
	}
}

// sweepTestLogger returns a logger that discards output, for driving
// sweepWorkspaces directly in tests.
func sweepTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func setAgentWorkspaceRootForTest(t *testing.T, root string) {
	t.Helper()
	agentWorkspaceRootMu.Lock()
	orig := agentWorkspaceRoot
	agentWorkspaceRoot = root
	agentWorkspaceRootMu.Unlock()
	t.Cleanup(func() {
		agentWorkspaceRootMu.Lock()
		agentWorkspaceRoot = orig
		agentWorkspaceRootMu.Unlock()
	})
}

// newSweepAgentDir points agentWorkspaceRoot at a fresh temp root (restored on
// cleanup) and creates one agent workspace under it, populated with a stale
// directory (with a file inside) and a stale top-level file. It returns the
// agent dir plus the two stale paths.
func newSweepAgentDir(t *testing.T, agent string) (agentDir, staleDir, staleFile string) {
	t.Helper()
	root := t.TempDir()
	setAgentWorkspaceRootForTest(t, root)

	agentDir = filepath.Join(root, agent)
	staleDir = filepath.Join(agentDir, "src")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "handler.go"), []byte("package x"), 0o644); err != nil {
		t.Fatal(err)
	}
	staleFile = filepath.Join(agentDir, "main.go")
	if err := os.WriteFile(staleFile, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * workspaceMaxAge())
	for _, p := range []string{staleDir, staleFile} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	return agentDir, staleDir, staleFile
}

// TestSweepSkipsGitCloneWorkspaceDir is the regression test for the vllmd-07
// incident: an agent workspace root that is itself a git clone (sec-check's
// workspace WAS its clone of the tenant repo) must not be swept, no matter how
// stale its tracked entries look. Before the git-clone guard, sweepWorkspaces
// deleted both stale entries here — this test fails against the unfixed code.
func TestSweepSkipsGitCloneWorkspaceDir(t *testing.T) {
	agentDir, staleDir, staleFile := newSweepAgentDir(t, "sec-check")
	if err := os.MkdirAll(filepath.Join(agentDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	sweepWorkspaces(sweepTestLogger(), nil)

	if _, err := os.Stat(staleDir); err != nil {
		t.Errorf("stale dir inside git clone was removed: %v", err)
	}
	if _, err := os.Stat(staleFile); err != nil {
		t.Errorf("stale file inside git clone was removed: %v", err)
	}
}

// TestSweepSkipsGitCloneWorkspaceWorktreeFile covers the linked-worktree case:
// a .git FILE (a "gitdir:" pointer), not a directory, must also trigger the
// guard. Fails against the unfixed code the same way as the dir case.
func TestSweepSkipsGitCloneWorkspaceWorktreeFile(t *testing.T) {
	agentDir, staleDir, staleFile := newSweepAgentDir(t, "quality")
	if err := os.WriteFile(filepath.Join(agentDir, ".git"),
		[]byte("gitdir: /data/agents/quality/.repos/ui/.git/worktrees/wt1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sweepWorkspaces(sweepTestLogger(), nil)

	if _, err := os.Stat(staleDir); err != nil {
		t.Errorf("stale dir inside git worktree was removed: %v", err)
	}
	if _, err := os.Stat(staleFile); err != nil {
		t.Errorf("stale file inside git worktree was removed: %v", err)
	}
}

// TestSweepStillCleansNonGitWorkspace guards the feature itself: a workspace
// with NO .git entry must still have its stale entries removed.
func TestSweepStillCleansNonGitWorkspace(t *testing.T) {
	_, staleDir, staleFile := newSweepAgentDir(t, "scratch-agent")

	sweepWorkspaces(sweepTestLogger(), nil)

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("stale dir in non-git workspace should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Errorf("stale file in non-git workspace should be removed, stat err=%v", err)
	}
}

// writeAgentNote writes an agent note file under agentDir and backdates it by
// age. Returns its path.
func writeAgentNote(t *testing.T, agentDir, name string, age time.Duration) string {
	t.Helper()
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(agentDir, name)
	if err := os.WriteFile(p, []byte("# NO-GITHUB MODE: No gh commands\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-age)
	if err := os.Chtimes(p, ts, ts); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestIsAgentNoteFile pins which dotfiles count as agent-authored kick notes
// (#19559). Hive-managed and CLI dotfiles must not match.
func TestIsAgentNoteFile(t *testing.T) {
	for _, name := range []string{".kick", ".kick.fixed", ".kick.bak"} {
		if !isAgentNoteFile(name) {
			t.Errorf("isAgentNoteFile(%q) = false, want true", name)
		}
		if isSkippedEntry(name) {
			t.Errorf("isSkippedEntry(%q) = true; agent kick notes must be swept", name)
		}
	}
	for _, name := range []string{".kickstart", ".claude", ".claude.json", ".gitconfig", "kick", ".cache"} {
		if isAgentNoteFile(name) {
			t.Errorf("isAgentNoteFile(%q) = true, want false", name)
		}
	}
}

// TestSweepRemovesStaleKickNotes is the #19559 regression: an agent-written
// .kick survived every sweep because all dotfiles were skipped, so each fresh
// session re-read one session's false belief. A stale note must go; a recent
// one and other dotfiles must stay.
func TestSweepRemovesStaleKickNotes(t *testing.T) {
	agentDir, _, _ := newSweepAgentDir(t, "scanner")
	stale := writeAgentNote(t, agentDir, ".kick", 2*workspaceMaxAge())
	staleFixed := writeAgentNote(t, agentDir, ".kick.fixed", 2*workspaceMaxAge())
	recent := writeAgentNote(t, agentDir, ".kick.recent", time.Minute)
	otherDot := writeAgentNote(t, agentDir, ".gitconfig", 2*workspaceMaxAge())

	sweepWorkspaces(sweepTestLogger(), nil)

	for _, p := range []string{stale, staleFixed} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("stale agent note %s should be removed, stat err=%v", filepath.Base(p), err)
		}
	}
	for _, p := range []string{recent, otherDot} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s should survive the sweep: %v", filepath.Base(p), err)
		}
	}
}

// TestSweepRemovesStaleKickNotesInGitClone: the git-clone guard keeps the
// working tree intact, but a stale .kick at the workspace root is still
// removed — one agent in #19559 had turned its workspace into a clone.
func TestSweepRemovesStaleKickNotesInGitClone(t *testing.T) {
	agentDir, staleDir, staleFile := newSweepAgentDir(t, "ci-maintainer")
	if err := os.MkdirAll(filepath.Join(agentDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := writeAgentNote(t, agentDir, ".kick", 2*workspaceMaxAge())
	recent := writeAgentNote(t, agentDir, ".kick.new", time.Minute)

	sweepWorkspaces(sweepTestLogger(), nil)

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale .kick in git-clone workspace should be removed, stat err=%v", err)
	}
	for _, p := range []string{recent, staleDir, staleFile, filepath.Join(agentDir, ".git")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s inside git clone should survive: %v", filepath.Base(p), err)
		}
	}
}

// TestStartWorkspaceCleanupDisabled verifies the config gate: with
// HIVE_WORKSPACE_CLEANUP_ENABLED=false, StartWorkspaceCleanup returns without
// running even the initial sweep, so stale entries survive.
func TestStartWorkspaceCleanupDisabled(t *testing.T) {
	_, staleDir, staleFile := newSweepAgentDir(t, "scratch-agent")
	t.Setenv(workspaceCleanupEnabledEnv, "false")

	// Cancelled context: if the gate were broken, the enabled path would still
	// run its initial sweep before returning.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	StartWorkspaceCleanup(ctx, sweepTestLogger(), nil)

	if _, err := os.Stat(staleDir); err != nil {
		t.Errorf("sweep ran while disabled; stale dir removed: %v", err)
	}
	if _, err := os.Stat(staleFile); err != nil {
		t.Errorf("sweep ran while disabled; stale file removed: %v", err)
	}
}

// TestWorkspaceCleanupEnvKnobs covers the env parsing: enable/disable values
// and duration overrides with fallback to defaults on bad input.
func TestWorkspaceCleanupEnvKnobs(t *testing.T) {
	for _, v := range []string{"", "1", "true", "yes", "on", "garbage"} {
		t.Setenv(workspaceCleanupEnabledEnv, v)
		if !workspaceCleanupEnabled() {
			t.Errorf("value %q: expected enabled", v)
		}
	}
	for _, v := range []string{"0", "false", "no", "off", " OFF "} {
		t.Setenv(workspaceCleanupEnabledEnv, v)
		if workspaceCleanupEnabled() {
			t.Errorf("value %q: expected disabled", v)
		}
	}

	t.Setenv(workspaceCleanupIntervalEnv, "30m")
	if got := workspaceCleanupInterval(); got != 30*time.Minute {
		t.Errorf("interval override: got %v, want 30m", got)
	}
	t.Setenv(workspaceCleanupIntervalEnv, "not-a-duration")
	if got := workspaceCleanupInterval(); got != workspaceCleanupIntervalDefault {
		t.Errorf("bad interval: got %v, want default %v", got, workspaceCleanupIntervalDefault)
	}
	t.Setenv(workspaceMaxAgeEnv, "6h")
	if got := workspaceMaxAge(); got != 6*time.Hour {
		t.Errorf("max-age override: got %v, want 6h", got)
	}
	t.Setenv(workspaceMaxAgeEnv, "-1h")
	if got := workspaceMaxAge(); got != workspaceMaxAgeDefault {
		t.Errorf("negative max-age: got %v, want default %v", got, workspaceMaxAgeDefault)
	}
}

func TestSweepSkipsDotPrefixedAgentDir(t *testing.T) {
	root := t.TempDir()
	setAgentWorkspaceRootForTest(t, root)
	stale := filepath.Join(root, ".gomodcache-scanner", "sigs.k8s.io")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	sweepWorkspaces(sweepTestLogger(), nil)

	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("expected dot-prefixed agent dir contents to be kept: %v", err)
	}
}

func TestLogRemoveFailureWarnsOncePerPermError(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	path := filepath.Join(t.TempDir(), "locked")
	permErr := errors.New("os.RemoveAll: " + os.ErrPermission.Error())
	wrapped := fmtWrapPerm(permErr)

	logRemoveFailure(logger, path, wrapped, "first")
	logRemoveFailure(logger, path, wrapped, "second")

	out := buf.String()
	if !strings.Contains(out, "level=WARN msg=first") {
		t.Errorf("expected first failure at WARN, got: %s", out)
	}
	if !strings.Contains(out, "level=DEBUG msg=second") {
		t.Errorf("expected repeat failure at DEBUG, got: %s", out)
	}
}

func fmtWrapPerm(err error) error {
	return errors.Join(err, os.ErrPermission)
}

// TestSweepSkipsLiveSandboxWorkspace is the #21499 liveness guard: a kick that
// has run longer than the sweep threshold must not lose its workspace.
func TestSweepSkipsLiveSandboxWorkspace(t *testing.T) {
	root := t.TempDir()
	setAgentWorkspaceRootForTest(t, root)
	ws := filepath.Join(root, sandboxWorkspaceDirName, "deps-quality-1700000000000000000")
	if err := os.MkdirAll(ws, 0o770); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * workspaceFailedMaxAge())
	if err := os.Chtimes(ws, old, old); err != nil {
		t.Fatal(err)
	}

	sandbox.MarkActive(ws)
	sweepWorkspaces(sweepTestLogger(), nil)
	sandbox.ClearActive(ws)

	if _, err := os.Stat(ws); err != nil {
		t.Fatalf("live workspace was removed by the sweep: %v", err)
	}

	// Once the kick ends, the same tree is stale and reaped.
	if err := os.Chtimes(ws, old, old); err != nil {
		t.Fatal(err)
	}
	sweepWorkspaces(sweepTestLogger(), nil)
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatalf("idle stale workspace was not removed: %v", err)
	}
}

// TestSweepUsesFailedTTLForSandboxRoot pins the split: sandbox workspaces get
// the long failed-kick TTL, other agent scratch still uses the short one.
func TestSweepUsesFailedTTLForSandboxRoot(t *testing.T) {
	root := t.TempDir()
	setAgentWorkspaceRootForTest(t, root)
	threeHoursAgo := time.Now().Add(-3 * time.Hour)

	sandboxWS := filepath.Join(root, sandboxWorkspaceDirName, "deps-quality-1700000000000000000")
	scratch := filepath.Join(root, "scanner", "scratch-dir")
	for _, p := range []string{sandboxWS, scratch} {
		if err := os.MkdirAll(p, 0o770); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, threeHoursAgo, threeHoursAgo); err != nil {
			t.Fatal(err)
		}
	}

	sweepWorkspaces(sweepTestLogger(), nil)

	if _, err := os.Stat(sandboxWS); err != nil {
		t.Fatalf("3h-old failed sandbox workspace should survive the 48h TTL: %v", err)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Fatalf("3h-old scratch dir should be swept at the 2h default: %v", err)
	}
}
