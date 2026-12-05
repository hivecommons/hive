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
