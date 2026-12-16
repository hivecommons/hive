package skillreg

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A Bob-style SKILL.md directory is imported byte for byte from git, loads as
// a skill, and its injection names the bundle directory (#24446).
func TestSourceSyncImportsBundleUnmodified(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	skill := "---\nname: ace-e2e\ndescription: Run ACE certification.\nallowed-tools: Bash\n---\nRun scripts/run.sh then read references/notes.md.\n"
	write := func(rel, content string, mode os.FileMode) {
		p := filepath.Join(repo, "skills", "ace-e2e", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("SKILL.md", skill, 0o644)
	write("scripts/run.sh", "#!/bin/sh\necho ok\n", 0o755)
	write("references/notes.md", "notes\n", 0o644)
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}

	dest := t.TempDir()
	src := Source{Name: "ace", URL: repo, Path: "skills"}
	names, err := src.Sync(context.Background(), dest, nil)
	if err != nil || len(names) != 1 || names[0] != "ace-e2e" {
		t.Fatalf("Sync = %v, %v", names, err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "ace-e2e", "SKILL.md"))
	if err != nil || string(got) != skill {
		t.Fatalf("SKILL.md modified: %q %v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dest, "ace-e2e", "scripts", "run.sh"))
	if err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("script missing or not executable: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(dest, ".sources", "ace")); !os.IsNotExist(err) {
		t.Fatal("clone work directory was not cleaned up")
	}

	r := NewRegistry()
	if n, _ := r.Load(dest, nil); n != 1 {
		t.Fatalf("loaded %d skills, want 1", n)
	}
	s, ok := r.Get("ace-e2e")
	if !ok || s.Dir == "" || !strings.Contains(InjectionText([]Skill{s}), "Bundle directory: "+s.Dir) {
		t.Fatalf("bundle skill = %+v ok=%v", s, ok)
	}
}

func TestSourceValidateRejectsUnsafe(t *testing.T) {
	for _, s := range []Source{
		{Name: "ok", URL: "--upload-pack=x"},
		{Name: "ok", URL: "https://x/y", Ref: "-b"},
		{Name: "ok", URL: "https://x/y", Path: "../../etc"},
		{Name: "Bad Name", URL: "https://x/y"},
	} {
		if s.Validate() == nil {
			t.Errorf("Validate(%+v) = nil, want error", s)
		}
	}
}

func TestSourceSyncErrorsAndSkips(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	put := func(rel, content string) {
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("Bad_Name/SKILL.md", "---\nname: x\ndescription: d\n---\nbody\n")
	put("plain/README.md", "no skill file\n")
	put(".hidden/SKILL.md", "---\nname: x\ndescription: d\n---\nbody\n")
	put("good/SKILL.md", "---\nname: good\ndescription: d\n---\nbody\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	dest := t.TempDir()
	names, err := Source{Name: "s", URL: repo}.Sync(context.Background(), dest, nil)
	if err != nil || len(names) != 1 || names[0] != "good" {
		t.Fatalf("Sync = %v, %v", names, err)
	}
	// Re-syncing replaces the earlier copy.
	if names, err = (Source{Name: "s", URL: repo}).Sync(context.Background(), dest, nil); err != nil || len(names) != 1 {
		t.Fatalf("resync = %v, %v", names, err)
	}
	if _, err := (Source{Name: "s", URL: repo, Path: "missing"}).Sync(context.Background(), dest, nil); err == nil {
		t.Error("missing path: want error")
	}
	if _, err := (Source{Name: "s", URL: filepath.Join(repo, "nope")}).Sync(context.Background(), dest, nil); err == nil {
		t.Error("bad remote: want error")
	}
	if _, err := (Source{Name: "s", URL: repo, Ref: "no-such-branch"}).Sync(context.Background(), dest, nil); err == nil {
		t.Error("bad ref: want error")
	}
}

func TestLoadBundleSkipsUnusable(t *testing.T) {
	dir := t.TempDir()
	mk := func(name, content string) {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if err := os.WriteFile(filepath.Join(dir, name, BundleFile), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("empty", "")
	mk("broken", "---\nname: [\n---\nbody\n")
	if _, ok := loadBundle(dir, "empty", nil); ok {
		t.Error("dir without SKILL.md loaded")
	}
	if _, ok := loadBundle(dir, "broken", logger(nil)); ok {
		t.Error("invalid SKILL.md loaded")
	}
	if _, ok := loadBundle(dir, ".sources", nil); ok {
		t.Error("dot dir loaded")
	}
}

func TestReplaceTreeAndCopyFileEdges(t *testing.T) {
	tmp := t.TempDir()
	if err := replaceTree(filepath.Join(tmp, "missing"), filepath.Join(tmp, "dst")); err == nil {
		t.Error("replaceTree of a missing source: want error")
	}
	if err := copyFile(filepath.Join(tmp, "missing"), filepath.Join(tmp, "out")); err == nil {
		t.Error("copyFile of a missing source: want error")
	}
	src := filepath.Join(tmp, "f")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, filepath.Join(tmp, "no-dir", "out")); err == nil {
		t.Error("copyFile into a missing directory: want error")
	}

	// .git directories and symlinks are not copied.
	tree := filepath.Join(tmp, "tree")
	if err := os.MkdirAll(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, ".git", "HEAD"), []byte("h"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "SKILL.md"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src, filepath.Join(tree, "link")); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(tmp, "dst")
	if err := replaceTree(tree, dst); err != nil {
		t.Fatal(err)
	}
	for _, skipped := range []string{".git", "link"} {
		if _, err := os.Lstat(filepath.Join(dst, skipped)); !os.IsNotExist(err) {
			t.Errorf("%s was copied", skipped)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "SKILL.md")); err != nil {
		t.Error(err)
	}
}

func TestSourceSyncRejectsInvalidAndBlockedDest(t *testing.T) {
	if _, err := (Source{Name: "s", URL: "--x"}).Sync(context.Background(), t.TempDir(), nil); err == nil {
		t.Error("invalid source: want error")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (Source{Name: "s", URL: "https://example.invalid/x"}).Sync(context.Background(), file, nil); err == nil {
		t.Error("dest that is a file: want error")
	}
}
