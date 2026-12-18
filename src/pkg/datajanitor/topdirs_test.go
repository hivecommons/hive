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
	if !pathProtected(s, filepath.Join(root, "cache/a")) {
		t.Fatal("protected subtree not flagged as protected")
	}
	if pathProtected(s, filepath.Join(root, "other")) {
		t.Fatal("unprotected tree flagged as protected")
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

func TestDirectoryRuleAttribution(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "tree", "child")
	pattern := filepath.Join(root, "tree")
	tests := []struct {
		name     string
		settings Settings
		want     string
	}{
		{"cache unit", Settings{CacheRetention: time.Hour, CacheUnits: []CacheUnit{{Glob: pattern}}}, RuleCaches},
		{"temporary", Settings{TmpRetention: time.Hour, TmpDirs: []string{pattern}}, RuleTmp},
		{"logs", Settings{LogRetention: time.Hour, LogDirs: []string{pattern}}, RuleLogs},
		{"transcripts", Settings{TranscriptRetention: time.Hour, TranscriptDirs: []string{pattern}}, RuleTranscripts},
		{"codex", Settings{CodexSessionRetention: time.Hour, CodexSessionDirs: []string{pattern}}, RuleCodex},
		{"referenced", Settings{TmpRetention: time.Hour, TmpDirs: []string{pattern}, ReferencedPrefix: []string{path}}, ""},
		{"disabled", Settings{TmpDirs: []string{pattern}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.settings.DataRoot = root
			if got := directoryRule(tt.settings, path); got != tt.want {
				t.Fatalf("directoryRule() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTopDirsLimitsAndOrdersResults(t *testing.T) {
	root := t.TempDir()
	for i := range 12 {
		name := filepath.Join(root, string(rune('a'+i)))
		if err := os.Mkdir(name, 0755); err != nil {
			t.Fatal(err)
		}
	}
	got := topDirs(Settings{DataRoot: root}, false)
	if len(got) != 10 {
		t.Fatalf("got %d directories, want 10", len(got))
	}
	for i, d := range got {
		if want := string(rune('a' + i)); d.Path != want || d.Files != 0 || d.Partial {
			t.Fatalf("entry %d = %+v, want complete empty %s", i, d, want)
		}
	}
}

func TestTopDirsCephCappedAndInvalidCounts(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	old := getxattr
	t.Cleanup(func() { getxattr = old })
	getxattr = func(path, name string, dest []byte) (int, error) {
		return copy(dest, "-1"), nil
	}
	got := topDirs(Settings{DataRoot: root, WalkMaxFiles: 1}, true)
	if len(got) != 1 || got[0].Path != "a" || got[0].Files != 0 || !got[0].Partial {
		t.Fatalf("capped Ceph result = %+v", got)
	}
}
