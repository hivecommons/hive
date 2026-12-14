package sandbox

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o660); err != nil {
		t.Fatal(err)
	}
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission-denied branches need a non-root user")
	}
}

func TestVenvCacheRoot(t *testing.T) {
	if got := VenvCacheRoot("/mnt/cache", "/data/agents"); got != "/mnt/cache" {
		t.Fatalf("configured root = %q", got)
	}
	if got := VenvCacheRoot("", "/data/agents"); got != "/data/cache/sandbox-venvs" {
		t.Fatalf("default root = %q", got)
	}
	if got := VenvCacheRoot(" ", ""); got != "/data/cache/sandbox-venvs" {
		t.Fatalf("empty workDir root = %q", got)
	}
}

func TestVenvCacheKey(t *testing.T) {
	ws := t.TempDir()
	if _, ok := VenvCacheKey("o/r", ws); ok {
		t.Fatal("a repo with no lockfile must not get a key")
	}
	writeFile(t, filepath.Join(ws, "uv.lock"), "a=1\n")
	k1, ok := VenvCacheKey("o/r", ws)
	if !ok || len(k1) != 16 {
		t.Fatalf("key = %q, %v", k1, ok)
	}
	// Repository identity participates in the key.
	kOther, _ := VenvCacheKey("o/other", ws)
	if kOther == k1 {
		t.Fatal("repo identity did not change the key")
	}
	// A second lockfile participates.
	writeFile(t, filepath.Join(ws, "poetry.lock"), "b=1\n")
	k2, _ := VenvCacheKey("o/r", ws)
	if k2 == k1 {
		t.Fatal("second lockfile did not change the key")
	}
	// Changing a lockfile changes the key.
	writeFile(t, filepath.Join(ws, "uv.lock"), "a=2\n")
	k3, _ := VenvCacheKey("o/r", ws)
	if k3 == k2 {
		t.Fatal("lockfile content did not change the key")
	}
}

func TestVenvCacheKeyExtraFiles(t *testing.T) {
	ws := t.TempDir()
	writeFile(t, filepath.Join(ws, "runtime", "python-version"), "3.12")
	if _, ok := VenvCacheKey("o/r", ws, "runtime/python-version"); ok {
		t.Fatal("extra file alone must not enable Python sharing")
	}

	writeFile(t, filepath.Join(ws, "uv.lock"), "locked")
	legacy, ok := VenvCacheKey("o/r", ws)
	if !ok {
		t.Fatal("lockfile should enable sharing")
	}
	k1, ok := VenvCacheKey("o/r", ws, "runtime/python-version")
	if !ok || k1 == legacy {
		t.Fatal("extra file must contribute to the key")
	}
	if _, ok := VenvCacheKey("o/r", ws, "runtime/python-version", "missing"); ok {
		t.Fatal("a missing second extra file must disable sharing")
	}
	writeFile(t, filepath.Join(ws, "runtime", "python-version"), "3.13")
	k2, ok := VenvCacheKey("o/r", ws, "runtime/python-version")
	if !ok || k2 == k1 {
		t.Fatal("runtime update must change the key")
	}
	if err := os.Remove(filepath.Join(ws, "runtime", "python-version")); err != nil {
		t.Fatal(err)
	}
	if _, ok := VenvCacheKey("o/r", ws, "runtime/python-version"); ok {
		t.Fatal("missing extra file must disable sharing")
	}
}

func TestVenvCacheKeyExtraFilePaths(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(ws, "uv.lock"), "locked")
	writeFile(t, filepath.Join(ws, "runtime"), "3.12")
	writeFile(t, filepath.Join(outside, "runtime"), "3.13")
	if err := os.Symlink("runtime", filepath.Join(ws, "inside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "runtime"), filepath.Join(ws, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "outside-dir")); err != nil {
		t.Fatal(err)
	}
	if _, ok := VenvCacheKey("o/r", ws, "inside"); !ok {
		t.Fatal("symlink within workspace should be readable")
	}
	for _, name := range []string{"", "../runtime", filepath.Join(outside, "runtime"), "outside", "outside-dir/runtime", "."} {
		t.Run(name, func(t *testing.T) {
			if _, ok := VenvCacheKey("o/r", ws, name); ok {
				t.Fatalf("unsafe or non-file path %q must disable sharing", name)
			}
		})
	}
}

func TestVenvCacheKeyUnreadableExtraFile(t *testing.T) {
	skipIfRoot(t)
	ws := t.TempDir()
	writeFile(t, filepath.Join(ws, "uv.lock"), "locked")
	path := filepath.Join(ws, "runtime")
	writeFile(t, path, "3.12")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok := VenvCacheKey("o/r", ws, "runtime"); ok {
		t.Fatal("unreadable extra file must disable sharing")
	}
}

func TestPrepareVenvExtraFiles(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	nonPython := t.TempDir()
	writeFile(t, filepath.Join(nonPython, "runtime"), "3.12")
	if dir, ok, err := PrepareVenv(nonPython, cache, "o/r", time.Now(), "runtime"); err != nil || ok || dir != "" {
		t.Fatalf("non-Python prepare: %q, %v, %v", dir, ok, err)
	}

	ws := t.TempDir()
	writeFile(t, filepath.Join(ws, "uv.lock"), "locked")
	writeFile(t, filepath.Join(ws, "runtime"), "3.12")
	dir1, ok, err := PrepareVenv(ws, cache, "o/r", time.Now(), "runtime")
	if err != nil || !ok {
		t.Fatalf("first prepare: %q, %v, %v", dir1, ok, err)
	}

	ws2 := t.TempDir()
	writeFile(t, filepath.Join(ws2, "uv.lock"), "locked")
	writeFile(t, filepath.Join(ws2, "runtime"), "3.13")
	dir2, ok, err := PrepareVenv(ws2, cache, "o/r", time.Now(), "runtime")
	if err != nil || !ok || dir1 == dir2 {
		t.Fatalf("changed runtime prepare: %q, %v, %v", dir2, ok, err)
	}
	ws3 := t.TempDir()
	writeFile(t, filepath.Join(ws3, "uv.lock"), "locked")
	if dir, ok, err := PrepareVenv(ws3, cache, "o/r", time.Now(), "runtime"); err != nil || ok || dir != "" {
		t.Fatalf("missing runtime prepare: %q, %v, %v", dir, ok, err)
	}
	if _, err := os.Lstat(filepath.Join(ws3, ".venv")); !os.IsNotExist(err) {
		t.Fatalf("missing runtime created .venv: %v", err)
	}
}

func TestPrepareVenvLinksIdempotentlyAndLeavesRealDir(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "venvs")
	ws := t.TempDir()
	writeFile(t, filepath.Join(ws, "uv.lock"), "v=1\n")
	writeFile(t, filepath.Join(ws, ".git", "config"), "")

	dir, ok, err := PrepareVenv(ws, cache, "o/r", time.Now())
	if err != nil || !ok {
		t.Fatalf("PrepareVenv = %q, %v, %v", dir, ok, err)
	}
	target, err := os.Readlink(filepath.Join(ws, ".venv"))
	if err != nil || target != dir {
		t.Fatalf("link = %q, %v", target, err)
	}
	if _, ok, err := PrepareVenv(ws, cache, "o/r", time.Now()); err != nil || !ok {
		t.Fatalf("idempotent PrepareVenv = %v, %v", ok, err)
	}
	// The exclude file got the entry and a second call does not duplicate it.
	data, err := os.ReadFile(filepath.Join(ws, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range splitLines(string(data)) {
		if line == "/"+VenvDirName {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("exclude has %d .venv lines: %q", count, data)
	}

	// A symlink pointing elsewhere is left alone.
	ws2 := t.TempDir()
	writeFile(t, filepath.Join(ws2, "uv.lock"), "v=1\n")
	other := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(other, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(ws2, ".venv")); err != nil {
		t.Fatal(err)
	}
	if dir, ok, err := PrepareVenv(ws2, cache, "o/r", time.Now()); err != nil || ok || dir != "" {
		t.Fatalf("foreign symlink was replaced: %q, %v, %v", dir, ok, err)
	}

	// A real directory is left alone.
	ws3 := t.TempDir()
	writeFile(t, filepath.Join(ws3, "uv.lock"), "v=1\n")
	if err := os.MkdirAll(filepath.Join(ws3, ".venv"), 0o770); err != nil {
		t.Fatal(err)
	}
	if dir, ok, err := PrepareVenv(ws3, cache, "o/r", time.Now()); err != nil || ok || dir != "" {
		t.Fatalf("real .venv was replaced: %q, %v, %v", dir, ok, err)
	}

	// Empty cache root is a no-op.
	if dir, ok, err := PrepareVenv(ws, "", "o/r", time.Now()); err != nil || ok || dir != "" {
		t.Fatalf("empty cache root = %q, %v, %v", dir, ok, err)
	}
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func TestPrepareVenvErrors(t *testing.T) {
	ws := t.TempDir()
	writeFile(t, filepath.Join(ws, "uv.lock"), "v=1\n")

	// cacheRoot is a regular file, so MkdirAll fails.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	writeFile(t, blocker, "x")
	if _, _, err := PrepareVenv(ws, blocker, "o/r", time.Now()); err == nil {
		t.Fatal("expected mkdir error when cache root is a file")
	}

	// Workspace cannot create the .venv link.
	skipIfRoot(t)
	ro := t.TempDir()
	writeFile(t, filepath.Join(ro, "uv.lock"), "v=1\n")
	cache := filepath.Join(t.TempDir(), "venvs")
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	if _, _, err := PrepareVenv(ro, cache, "o/r", time.Now()); err == nil {
		t.Fatal("expected symlink error in a read-only workspace")
	}
}

func TestExcludeVenvBranches(t *testing.T) {
	// No .git: returns without writing.
	ws := t.TempDir()
	excludeVenv(ws)
	if _, err := os.Stat(filepath.Join(ws, ".git", "info", "exclude")); !os.IsNotExist(err) {
		t.Fatal("exclude written without a .git directory")
	}

	// .git is a file (linked worktree): returns.
	wt := t.TempDir()
	writeFile(t, filepath.Join(wt, ".git"), "gitdir: elsewhere\n")
	excludeVenv(wt)

	// An existing entry is not duplicated.
	ws2 := t.TempDir()
	writeFile(t, filepath.Join(ws2, ".git", "info", "exclude"), "/.venv\n")
	excludeVenv(ws2)
	data, _ := os.ReadFile(filepath.Join(ws2, ".git", "info", "exclude"))
	if string(data) != "/.venv\n" {
		t.Fatalf("exclude = %q", data)
	}

	// info/ cannot be created: best effort, no panic.
	skipIfRoot(t)
	ws3 := t.TempDir()
	writeFile(t, filepath.Join(ws3, ".git", "config"), "")
	if err := os.Chmod(filepath.Join(ws3, ".git"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(ws3, ".git"), 0o700) })
	excludeVenv(ws3)

	// info/ exists but is read-only: OpenFile fails, no panic.
	ws4 := t.TempDir()
	writeFile(t, filepath.Join(ws4, ".git", "info", "x"), "")
	if err := os.Chmod(filepath.Join(ws4, ".git", "info"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(ws4, ".git", "info"), 0o700) })
	excludeVenv(ws4)
}

func TestRetainTranscript(t *testing.T) {
	root := t.TempDir()
	agent := "deps-quality"
	ws := filepath.Join(root, agent+"-1700000000000000000")
	writeFile(t, filepath.Join(ws, filepath.FromSlash(TranscriptRelPath)), "stdout: hi\n")

	if RetainedTranscriptsKeep() <= 0 {
		t.Fatal("retained keep must be positive")
	}
	if want := filepath.Join(root, retainedTranscriptsSubdir); RetainedTranscriptDir(root) != want {
		t.Fatalf("RetainedTranscriptDir = %q", RetainedTranscriptDir(root))
	}

	path, err := RetainTranscript(root, agent, ws, 1)
	if err != nil || path == "" {
		t.Fatalf("RetainTranscript = %q, %v", path, err)
	}
	// Teardown removes the live workspace; the retained copy is then the one
	// the dashboard finds.
	if err := os.Remove(filepath.Join(ws, filepath.FromSlash(TranscriptRelPath))); err != nil {
		t.Fatal(err)
	}
	if got, ok := LatestTranscript(root, agent); !ok || got != path {
		t.Fatalf("LatestTranscript = %q, %v; want %q", got, ok, path)
	}

	// A missing transcript is not an error.
	if p, err := RetainTranscript(root, agent, filepath.Join(root, "missing"), 1); err != nil || p != "" {
		t.Fatalf("missing transcript = %q, %v", p, err)
	}

	// A directory where the transcript should be is a read error.
	bad := filepath.Join(root, "bad-1")
	if err := os.MkdirAll(filepath.Join(bad, filepath.FromSlash(TranscriptRelPath)), 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := RetainTranscript(root, "bad", bad, 1); err == nil {
		t.Fatal("expected a read error for a transcript directory")
	}
}

func TestRetainTranscriptErrorsAndPrune(t *testing.T) {
	// Retained dir cannot be created because root is a file.
	fileRoot := filepath.Join(t.TempDir(), "root-file")
	writeFile(t, fileRoot, "")
	ws := filepath.Join(t.TempDir(), "deps-1")
	writeFile(t, filepath.Join(ws, filepath.FromSlash(TranscriptRelPath)), "x")
	if _, err := RetainTranscript(fileRoot, "deps", ws, 0); err == nil {
		t.Fatal("expected mkdir error when root is a file")
	}

	// WriteFile fails in a read-only retained dir.
	skipIfRoot(t)
	root := t.TempDir()
	dir := RetainedTranscriptDir(root)
	if err := os.MkdirAll(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	ws2 := filepath.Join(root, "deps-2")
	writeFile(t, filepath.Join(ws2, filepath.FromSlash(TranscriptRelPath)), "x")
	if _, err := RetainTranscript(root, "deps", ws2, 0); err == nil {
		t.Fatal("expected write error in a read-only retained dir")
	}

	// Pruning keeps the newest N and tolerates a Glob error.
	root2 := t.TempDir()
	for i := 0; i < 4; i++ {
		ws := filepath.Join(root2, "deps-"+itoa(i))
		writeFile(t, filepath.Join(ws, filepath.FromSlash(TranscriptRelPath)), "x")
		if _, err := RetainTranscript(root2, "deps", ws, 2); err != nil {
			t.Fatal(err)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(RetainedTranscriptDir(root2), "deps-*.log"))
	if len(matches) != 2 {
		t.Fatalf("retained = %d files, want 2", len(matches))
	}
	// Bad glob pattern is ignored.
	pruneRetainedTranscripts(RetainedTranscriptDir(root2), "[", 1)
}

func TestRetainedStampFallback(t *testing.T) {
	if got := retainedStamp("/tmp/deps-123", "deps"); got != "123" {
		t.Fatalf("stamp = %q", got)
	}
	if got := retainedStamp("/tmp/other-name", "deps"); got == "" {
		t.Fatal("fallback stamp is empty")
	}
}

func TestRemoveWorkspaceTree(t *testing.T) {
	if err := RemoveWorkspaceTree(""); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "ws")
	writeFile(t, filepath.Join(dir, "f"), "x")
	if err := RemoveWorkspaceTree(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("workspace not removed")
	}

	skipIfRoot(t)
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	if err := os.MkdirAll(child, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	if err := RemoveWorkspaceTree(child); err == nil {
		t.Fatal("expected removal error under a read-only parent")
	}
}

func TestLockVenv(t *testing.T) {
	unlock := LockVenv("")
	unlock() // empty is a no-op
	dir := filepath.Join(t.TempDir(), "entry")
	unlock = LockVenv(dir)
	unlock()
	unlock = LockVenv(dir)
	unlock()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// TestLatestTranscriptRetainedEdgeCases covers the retained-scan guards: a
// malformed glob, non-numeric names and directories that look like
// transcripts.
func TestLatestTranscriptRetainedEdgeCases(t *testing.T) {
	if _, ok := LatestTranscript(filepath.Join(t.TempDir(), "bad["), "deps"); ok {
		t.Fatal("malformed workspace glob returned a transcript")
	}

	root := t.TempDir()
	dir := RetainedTranscriptDir(root)
	if err := os.MkdirAll(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "deps-nope.log"), "x") // non-numeric suffix
	if err := os.MkdirAll(filepath.Join(dir, "deps-42.log"), 0o770); err != nil {
		t.Fatal(err) // a directory is not a transcript
	}
	writeFile(t, filepath.Join(dir, "deps-7.log"), "x")
	got, ok := LatestTranscript(root, "deps")
	if !ok || filepath.Base(got) != "deps-7.log" {
		t.Fatalf("LatestTranscript = %q, %v", got, ok)
	}
}

// TestPruneSkipsUnreadableEntries keeps a dangling retained transcript from
// breaking the LRU prune.
func TestPruneSkipsUnreadableEntries(t *testing.T) {
	dir := RetainedTranscriptDir(t.TempDir())
	if err := os.MkdirAll(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "deps-1.log"), "x")
	writeFile(t, filepath.Join(dir, "deps-2.log"), "x")
	writeFile(t, filepath.Join(dir, "deps-3.log"), "x")
	if err := os.Symlink(filepath.Join(dir, "missing-target"), filepath.Join(dir, "deps-4.log")); err != nil {
		t.Fatal(err)
	}
	pruneRetainedTranscripts(dir, "deps", 2)
	pruneRetainedTranscripts(dir, "deps", 0) // zero keeps the default
}

// TestPrepareVenvNoLockfileAndZeroNow covers the two short-circuits in
// PrepareVenv and the zero-time LRU stamp.
func TestPrepareVenvNoLockfileAndZeroNow(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "venvs")
	if dir, ok, err := PrepareVenv(t.TempDir(), cache, "o/r", time.Now()); err != nil || ok || dir != "" {
		t.Fatalf("no-lockfile PrepareVenv = %q, %v, %v", dir, ok, err)
	}
	ws := t.TempDir()
	writeFile(t, filepath.Join(ws, "uv.lock"), "v=1\n")
	if _, ok, err := PrepareVenv(ws, cache, "o/r", time.Time{}); err != nil || !ok {
		t.Fatalf("zero-time PrepareVenv ok=%v err=%v", ok, err)
	}
}
