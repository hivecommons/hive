package testutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ratchetWalk wraps a source ratchet's WalkDirFunc. It skips directories
// whose name starts with "." below root (.git, and the .lane-fixture-*
// JetStream stores lane tests create inside the source tree; Go's own tooling
// ignores dot-directories too), and it ignores an entry that disappears during
// the walk, from the walk itself or from fn, because a concurrently running
// test may delete its fixture at any time. Any other error is returned.
func ratchetWalk(root string, fn fs.WalkDirFunc) fs.WalkDirFunc {
	return func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path != root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if err := fn(path, d, nil); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		return nil
	}
}

func TestRatchetWalkSkipsDotDirectories(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"pkg/keep.go", "pkg/.lane-fixture-x/js/hidden.go", ".git/x.go"} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	err := filepath.WalkDir(root, ratchetWalk(root, func(path string, d fs.DirEntry, err error) error {
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			seen = append(seen, filepath.ToSlash(rel))
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "pkg/keep.go" {
		t.Fatalf("seen = %v, want only pkg/keep.go", seen)
	}
}

func TestRatchetWalkRejectsMissingRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	err := filepath.WalkDir(root, ratchetWalk(root, func(string, fs.DirEntry, error) error {
		t.Fatal("missing scan root reached fn")
		return nil
	}))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing scan root: err = %v, want fs.ErrNotExist", err)
	}
}

func TestRatchetWalkToleratesVanishedEntries(t *testing.T) {
	called := false
	walk := ratchetWalk("root", func(string, fs.DirEntry, error) error {
		called = true
		return nil
	})
	// The walk could not open an entry that was deleted after it was listed.
	gone := &fs.PathError{Op: "open", Path: "root/gone", Err: fs.ErrNotExist}
	if err := walk("root/gone", nil, gone); err != nil {
		t.Fatalf("vanished entry from the walk: err = %v, want nil", err)
	}
	if called {
		t.Fatal("fn must not be called for an entry the walk could not open")
	}
	// fn read a file that was deleted after it was listed (os.ReadFile or a
	// parser error wrapping it with %w).
	root := t.TempDir()
	p := filepath.Join(root, "gone.go")
	if err := os.WriteFile(p, []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ReadDir = %v, %v", entries, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	readWalk := ratchetWalk(root, func(path string, _ fs.DirEntry, _ error) error {
		_, err := os.ReadFile(path)
		return err
	})
	if err := readWalk(p, entries[0], nil); err != nil {
		t.Fatalf("vanished file read by fn: err = %v, want nil", err)
	}
}

func TestRatchetWalkReturnsOtherErrors(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: "root/x", Err: fs.ErrPermission}
	if err := ratchetWalk("root", nil)("root/x", nil, denied); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("walk error: err = %v, want the permission error back", err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	failing := errors.New("parse failed")
	err := filepath.WalkDir(root, ratchetWalk(root, func(path string, d fs.DirEntry, err error) error {
		if d.IsDir() {
			return nil
		}
		return failing
	}))
	if !errors.Is(err, failing) {
		t.Fatalf("fn error: err = %v, want it returned", err)
	}
}
