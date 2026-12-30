package crux

import (
	"os"
	"path/filepath"
	"testing"
)

// preCreateTokenCache stages the entrypoint's pre-created cache: a 0640 file
// holding a token longer than the one about to be written.
func preCreateTokenCache(t *testing.T) (string, os.FileInfo) {
	t.Helper()
	path := AgentTokenCachePath(t.TempDir(), "scanner")
	if err := os.WriteFile(path, []byte("a-much-longer-stale-token-value"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil { // defeat the umask
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, info
}

// TestWriteAgentTokenCacheKeepsPreCreatedInode pins the delivery invariant
// both token deliverers rely on (hivecommons/hive#28606): the write lands on
// the entrypoint's inode, keeps its group-readable mode, and fully replaces
// a longer old token. A temp-and-rename rewrite fails here.
func TestWriteAgentTokenCacheKeepsPreCreatedInode(t *testing.T) {
	path, before := preCreateTokenCache(t)

	existed, preCreated, err := WriteAgentTokenCache(path, "new-token", false)
	if err != nil {
		t.Fatalf("WriteAgentTokenCache: %v", err)
	}
	if !existed || !preCreated {
		t.Fatalf("existed=%v preCreated=%v, want true/true for the entrypoint's file", existed, preCreated)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the cache file was replaced, not rewritten in place: the entrypoint's ownership is lost")
	}
	if got := after.Mode().Perm(); got != 0o640 {
		t.Fatalf("mode = %o, want 0640 kept from the pre-created file", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new-token" {
		t.Fatalf("content = %q, want the new token with no stale tail", data)
	}
}

// TestWriteAgentTokenCacheOwnerOnlyKeepsInode: shared-UID mode narrows the
// mode to owner-only, still on the same inode.
func TestWriteAgentTokenCacheOwnerOnlyKeepsInode(t *testing.T) {
	path, before := preCreateTokenCache(t)

	if _, _, err := WriteAgentTokenCache(path, "new-token", true); err != nil {
		t.Fatalf("WriteAgentTokenCache: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the cache file was replaced, not rewritten in place")
	}
	if got := after.Mode().Perm(); got != AgentTokenCacheCreatePerms {
		t.Fatalf("mode = %o, want %o in shared-UID mode", got, AgentTokenCacheCreatePerms)
	}
}

// TestWriteAgentTokenCacheCreatesMissingOwnerOnly: a cache the entrypoint
// did not make is created owner-only and is not reported pre-created, on
// this write or the next one.
func TestWriteAgentTokenCacheCreatesMissingOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gh-token-scanner.cache")

	existed, preCreated, err := WriteAgentTokenCache(path, "tok", false)
	if err != nil {
		t.Fatalf("WriteAgentTokenCache: %v", err)
	}
	if existed || preCreated {
		t.Fatalf("existed=%v preCreated=%v, want false/false for a missing file", existed, preCreated)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != AgentTokenCacheCreatePerms {
		t.Fatalf("mode = %o, want %o", got, AgentTokenCacheCreatePerms)
	}

	existed, preCreated, err = WriteAgentTokenCache(path, "tok2", false)
	if err != nil {
		t.Fatalf("second WriteAgentTokenCache: %v", err)
	}
	if !existed || preCreated {
		t.Fatalf("second write existed=%v preCreated=%v, want true/false: a self-created file is not the entrypoint's", existed, preCreated)
	}
}

// TestWriteAgentTokenCacheMissingDir: the caller owns the directory; a
// missing one is an open error, not a silent mkdir.
func TestWriteAgentTokenCacheMissingDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "gh-token-scanner.cache")
	if _, _, err := WriteAgentTokenCache(path, "tok", false); err == nil {
		t.Fatal("want an error for a missing cache directory")
	}
}
