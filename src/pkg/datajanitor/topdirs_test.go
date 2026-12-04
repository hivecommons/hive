package datajanitor

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestTopDirsWalkAndRules(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"cache/a/deep", "cache/b", "other"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"cache/a/deep/file", "cache/a/file", "other/file"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	s := Settings{DataRoot: root, CacheDirs: []string{filepath.Join(root, "cache", "*")}, CacheRetention: time.Hour}
	got := topDirs(s, false)
	if len(got) != 5 || got[0].Path != "cache" || got[0].Files != 5 || got[0].Rule != "" {
		t.Fatalf("unexpected counts: %+v", got)
	}
	if got[1].Path != "cache/a" || got[1].Files != 3 || got[1].Rule != RuleCaches {
		t.Fatalf("unexpected rule or count: %+v", got[1])
	}
	for _, d := range got {
		if d.Partial {
			t.Fatalf("complete walk marked partial: %+v", d)
		}
	}
	s.WalkMaxFiles = 3
	for _, d := range topDirs(s, false) {
		if !d.Partial {
			t.Fatalf("capped walk not marked partial: %+v", d)
		}
	}
	s.CacheRetention = 0
	if rule := directoryRule(s, filepath.Join(root, "cache/a")); rule != "" {
		t.Fatalf("disabled rule attributed: %s", rule)
	}
	s.CacheRetention = time.Hour
	s.ProtectedPaths = []string{filepath.Join(root, "cache/a/secret")}
	if rule := directoryRule(s, filepath.Join(root, "cache/a")); rule != "" {
		t.Fatalf("protected subtree attributed: %s", rule)
	}
}

func TestTopDirsCephCountsAndDepth(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a/b/c/deeper", "z"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	old := getxattr
	t.Cleanup(func() { getxattr = old })
	getxattr = func(path, name string, dest []byte) (int, error) {
		if path == filepath.Join(root, "a/b/c/deeper") {
			t.Fatal("descended beyond third level")
		}
		if path == filepath.Join(root, "z") && name == xattrRSubdirs {
			return 0, errors.New("unavailable")
		}
		n := 2
		if name == xattrRSubdirs {
			n = 3
		}
		return copy(dest, strconv.Itoa(n)), nil
	}
	got := topDirs(Settings{DataRoot: root}, true)
	if len(got) != 4 {
		t.Fatalf("unexpected directories: %+v", got)
	}
	for _, d := range got {
		if d.Path == "z" {
			if d.Files != 2 || !d.Partial {
				t.Fatalf("missing xattr not reported: %+v", d)
			}
		} else if d.Files != 5 || d.Partial {
			t.Fatalf("unexpected Ceph count: %+v", d)
		}
	}
}
