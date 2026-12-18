package dashboard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDataJanitorRemoveTreeUsesPinnedParent(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "cache")
	protected := filepath.Join(root, "protected")
	for _, dir := range []string{filepath.Join(parent, "entry"), filepath.Join(protected, "entry")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(protected, "entry", "important")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := os.Rename(parent, parent+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(protected, parent); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(dir, "entry"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("protected data changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent+"-moved", "entry")); !os.IsNotExist(err) {
		t.Fatalf("selected entry remains: %v", err)
	}
}

func TestMakeAnchoredTreeWritable(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "su-exec"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	parent := filepath.Join(root, "parent")
	tree := filepath.Join(parent, "tree")
	outside := filepath.Join(root, "outside")
	for _, path := range []string{tree, outside} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
	}
	if err := os.Symlink(outside, filepath.Join(parent, "link")); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	makeAnchoredTreeWritable(dir, "tree", "test-owner")
	makeAnchoredTreeWritable(dir, "link", "test-owner")
	for path, want := range map[string]os.FileMode{tree: 0o755, outside: 0o555} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: mode = %v, err = %v; want %o", path, info, err, want)
		}
	}
}
