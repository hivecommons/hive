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
