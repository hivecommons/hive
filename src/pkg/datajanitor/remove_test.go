package datajanitor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemovalDoesNotFollowReplacedParent(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(map[bool]string{false: "tree", true: "empty directory"}[empty], func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "cache", "job")
			victim := filepath.Join(root, "protected")
			if err := os.MkdirAll(filepath.Join(parent, "entry"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(victim, "entry"), 0o755); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(victim, "entry", "important")
			if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			remove := removeAnchored
			if empty {
				remove = removeEmptyAnchored
			}
			err := withParent(root, filepath.Join(parent, "entry"), func(dir *os.File, name string) error {
				if err := os.Rename(parent, parent+"-moved"); err != nil {
					return err
				}
				if err := os.Symlink(victim, parent); err != nil {
					return err
				}
				return remove(dir, name)
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("protected data changed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(parent+"-moved", "entry")); !os.IsNotExist(err) {
				t.Fatalf("selected entry remains: %v", err)
			}
		})
	}
}

func TestRemovalRejectsSymlinkedAncestor(t *testing.T) {
	root := t.TempDir()
	victim := t.TempDir()
	marker := filepath.Join(victim, "important")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(root, "cache")); err != nil {
		t.Fatal(err)
	}
	if err := withParent(root, filepath.Join(root, "cache", "important"), removeAnchored); err == nil {
		t.Fatal("symlinked ancestor was accepted")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("protected data changed: %v", err)
	}
}

func TestRemovalUnlinksFinalSymlinkWithoutFollowingIt(t *testing.T) {
	root := t.TempDir()
	victim := t.TempDir()
	marker := filepath.Join(victim, "important")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "entry")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := withParent(root, link, removeAnchored); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("protected data changed: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("link remains: %v", err)
	}
}
