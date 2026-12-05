package sandbox

import (
	"path/filepath"
	"testing"
)

func TestActivityRegistryRefCounting(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "agent-1")
	MarkActive("", "   ") // ignored
	MarkActive(ws)
	MarkActive(ws) // reference counted
	if !PathActive(ws) {
		t.Fatal("marked path not active")
	}
	ClearActive(ws)
	if !PathActive(ws) {
		t.Fatal("one release must not free a twice-marked path")
	}
	ClearActive(ws)
	if PathActive(ws) {
		t.Fatal("released path still active")
	}
	ClearActive("", "   ") // empty paths are ignored
	ClearActive(ws)        // extra release is a no-op
	if len(ActivePaths()) != 0 {
		t.Fatalf("ActivePaths = %v", ActivePaths())
	}
}

func TestPathActiveContainment(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "cache", "abc")
	MarkActive(child)
	defer ClearActive(child)

	if PathActive("") {
		t.Fatal("empty path reported active")
	}
	if !PathActive(child) || !PathActive(filepath.Join(child, "lib")) {
		t.Fatal("active path or child not active")
	}
	if !PathActive(root) {
		t.Fatal("parent of an active path not active")
	}
	if PathActive(filepath.Join(root, "other")) {
		t.Fatal("unrelated sibling reported active")
	}
	if !PathActive("  " + child + "  ") {
		t.Fatal("whitespace around a path was not trimmed")
	}
}

func TestActivePathsSnapshot(t *testing.T) {
	a := filepath.Join(t.TempDir(), "a")
	b := filepath.Join(t.TempDir(), "b")
	MarkActive(a, b)
	defer ClearActive(a, b)
	got := ActivePaths()
	if len(got) != 2 {
		t.Fatalf("ActivePaths = %v", got)
	}
}
