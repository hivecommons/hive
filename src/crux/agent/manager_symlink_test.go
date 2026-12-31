package agent

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func quietManager() *Manager {
	return &Manager{logger: quietLogger()}
}

func assertWorldWritableTargetMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()

	if got := statMode(t, path); got != want {
		t.Fatalf("%s mode = %v, want %v: ensureWorldWritable followed a symlink (CWE-59 regression)",
			filepath.Base(path), got, want)
	}
}

func TestEnsureWorldWritableSkipsSymlinkToOutsideFile(t *testing.T) {
	root := t.TempDir()

	target := filepath.Join(root, "outside-target")
	if err := os.WriteFile(target, []byte("sensitive"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatalf("chmod target: %v", err)
	}

	watched := filepath.Join(root, "watched")
	if err := os.Mkdir(watched, 0o755); err != nil {
		t.Fatalf("mkdir watched: %v", err)
	}
	link := filepath.Join(watched, "planted-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	quietManager().ensureWorldWritable(watched)

	assertWorldWritableTargetMode(t, target, 0o600)
}

func TestEnsureWorldWritableSkipsRelativeSymlinkToOutsideFile(t *testing.T) {
	root := t.TempDir()
	watched := filepath.Join(root, "watched")
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(watched, 0o755); err != nil {
		t.Fatalf("mkdir watched: %v", err)
	}
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	target := filepath.Join(outside, "secret")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatalf("chmod target: %v", err)
	}

	link := filepath.Join(watched, "relative-link")
	if err := os.Symlink(filepath.Join("..", "outside", "secret"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	quietManager().ensureWorldWritable(watched)

	assertWorldWritableTargetMode(t, target, 0o600)
}

func TestEnsureWorldWritableSkipsSymlinkToOutsideDirectory(t *testing.T) {
	root := t.TempDir()
	watched := filepath.Join(root, "watched")
	targetDir := filepath.Join(root, "outside-dir")
	if err := os.Mkdir(watched, 0o755); err != nil {
		t.Fatalf("mkdir watched: %v", err)
	}
	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatalf("mkdir target dir: %v", err)
	}
	if err := os.Chmod(targetDir, 0o700); err != nil {
		t.Fatalf("chmod target dir: %v", err)
	}

	link := filepath.Join(watched, "dir-link")
	if err := os.Symlink(targetDir, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	quietManager().ensureWorldWritable(watched)

	assertWorldWritableTargetMode(t, targetDir, 0o700)
}

// racedEntry is the state a won TOCTOU race leaves behind (#29219, CWE-367):
// the walk read a regular entry, but by the time the chmod runs the name has
// been swapped for a symlink. It reports the PRE-swap DirEntry, exactly as
// the walk's ReadDir saw it, so the widen path can be exercised with the
// swap already in place — no scheduling luck needed.
type racedEntry struct {
	name string
	info os.FileInfo
}

func (e racedEntry) Name() string               { return e.name }
func (e racedEntry) IsDir() bool                { return false }
func (e racedEntry) Type() fs.FileMode          { return 0 } // regular file
func (e racedEntry) Info() (fs.FileInfo, error) { return e.info, nil }

// TestWidenWalkedEntrySwappedForSymlinkCannotChmodOutsideTree pins the
// confinement half of the #29219 fix: the chmod the widening walk issues
// goes through the walk's os.Root, so when the raced entry has become a
// symlink aimed outside the tree, the operation is refused instead of
// following the link. With a pathname os.Chmod here, the hive-owned victim
// outside the tree turns 0666 — the privilege escalation the issue describes.
func TestWidenWalkedEntrySwappedForSymlinkCannotChmodOutsideTree(t *testing.T) {
	root := t.TempDir()
	watched := filepath.Join(root, "watched")
	if err := os.Mkdir(watched, 0o755); err != nil {
		t.Fatalf("mkdir watched: %v", err)
	}

	// The entry the walk saw: a regular 0600 file inside the tree.
	swapped := filepath.Join(watched, "swapped.json")
	if err := os.WriteFile(swapped, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write swapped: %v", err)
	}
	walkedInfo, err := os.Lstat(swapped)
	if err != nil {
		t.Fatalf("lstat swapped: %v", err)
	}

	// The agent wins the race: the name is now a symlink pointing outside.
	victim := filepath.Join(root, "victim.txt")
	if err := os.WriteFile(victim, []byte("hive-owned secret"), 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	if err := os.Chmod(victim, 0o600); err != nil {
		t.Fatalf("chmod victim: %v", err)
	}
	if err := os.Remove(swapped); err != nil {
		t.Fatalf("remove swapped: %v", err)
	}
	if err := os.Symlink(victim, swapped); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	r, err := os.OpenRoot(watched)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer func() { _ = r.Close() }()

	widenWalkedEntry(r, "swapped.json", racedEntry{name: "swapped.json", info: walkedInfo})

	if got := statMode(t, victim); got != 0o600 {
		t.Fatalf("victim.txt mode = %v, want 0600: the hive's chmod escaped the agent tree through a raced symlink (CWE-367 regression)", got)
	}

	// Positive control: the same call on a genuine entry still widens it,
	// so the assertion above cannot pass because the repair stopped working.
	genuine := filepath.Join(watched, "genuine.json")
	if err := os.WriteFile(genuine, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write genuine: %v", err)
	}
	var genuineEntry fs.DirEntry
	for _, e := range mustReadDir(t, watched) {
		if e.Name() == "genuine.json" {
			genuineEntry = e
		}
	}
	if genuineEntry == nil {
		t.Fatalf("genuine.json missing from readdir")
	}
	widenWalkedEntry(r, "genuine.json", genuineEntry)
	if got := statMode(t, genuine); got != 0o666 {
		t.Fatalf("genuine.json mode = %v, want 0666: the confined chmod no longer repairs a real file", got)
	}
}

// TestEnsureWorldWritableSkipsSymlinkedRoot pins the root guard of the
// #29219 rewrite: the walk runs through os.OpenRoot, which follows symlinks
// in the name it is given, so the root is Lstat'd first and a symlinked HOME
// stays a no-op exactly as it was for the old filepath.WalkDir walk.
func TestEnsureWorldWritableSkipsSymlinkedRoot(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	realFile := filepath.Join(home, "settings.json")
	if err := os.WriteFile(realFile, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write real file: %v", err)
	}
	if err := os.Chmod(realFile, 0o600); err != nil {
		t.Fatalf("chmod real file: %v", err)
	}
	link := filepath.Join(root, "home-link")
	if err := os.Symlink(home, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	quietManager().ensureWorldWritable(link)

	if got := statMode(t, realFile); got != 0o600 {
		t.Fatalf("settings.json mode = %v, want 0600: ensureWorldWritable followed a symlinked HOME root", got)
	}
}

func mustReadDir(t *testing.T, dir string) []fs.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	return entries
}
