package skillreg

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestListFilesReportsMalformedAsSkipped is the core of the Settings → Skills
// list: every *.md is returned, and a file the loader would skip carries a
// reason instead of vanishing from the count.
func TestListFilesReportsMalformedAsSkipped(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "good.md", goTestingSkill)
	writeSkill(t, dir, "broken.md", "---\nname: [oops\n\tbad yaml\n---\nbody")
	writeSkill(t, dir, "Bad_Name.md", "no metadata here")

	entries, err := ListFiles(dir)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3 (every .md listed)", len(entries))
	}
	byFile := map[string]FileEntry{}
	for _, e := range entries {
		byFile[e.File] = e
	}
	good := byFile["good.md"]
	if !good.Loaded || good.Name != "go-testing" || good.Version != "1.2.0" || len(good.Tags) != 3 {
		t.Errorf("good.md = %+v, want loaded with parsed metadata", good)
	}
	if good.BodyBytes == 0 {
		t.Error("good.md bodyBytes must be > 0")
	}
	broken, ok := byFile["broken.md"]
	if !ok || broken.Loaded {
		t.Fatalf("broken.md = %+v, want present and not loaded", broken)
	}
	if !strings.Contains(broken.SkipReason, "malformed front matter") {
		t.Errorf("broken.md skipReason = %q, want malformed front matter", broken.SkipReason)
	}
	badName := byFile["Bad_Name.md"]
	if badName.Loaded || !strings.Contains(badName.SkipReason, "invalid skill name") {
		t.Errorf("Bad_Name.md = %+v, want invalid-name skip", badName)
	}
}

func TestListFilesReportsSymlinkAsSkipped(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "real.md")
	if err := os.WriteFile(target, []byte(goTestingSkill), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "linked.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	entries, err := ListFiles(dir)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(entries) != 1 || entries[0].Loaded || !strings.Contains(entries[0].SkipReason, "symlink") {
		t.Fatalf("entries = %+v, want one skipped symlink", entries)
	}
}

func TestWriteReadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	entry, err := Write(dir, WriteRequest{
		Name:        "go-testing",
		Version:     "1.2.0",
		Description: "How this repo writes Go tests.",
		Tags:        []string{"go", "testing"},
		Body:        "Prefer t.TempDir.\n",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !entry.Loaded || entry.Name != "go-testing" || entry.Version != "1.2.0" {
		t.Errorf("Write entry = %+v, want loaded parsed metadata", entry)
	}
	info, err := os.Stat(filepath.Join(dir, "go-testing.md"))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Errorf("mode = %o, want 644", got)
	}
	// The loader sees exactly what was written, without a restart.
	r := NewRegistry()
	if n, err := r.Load(dir, nil); err != nil || n != 1 {
		t.Fatalf("Load = %d, %v; want 1, nil", n, err)
	}
	got, ok := r.Get("go-testing")
	if !ok || got.Body != "Prefer t.TempDir." {
		t.Errorf("registry skill = %+v, ok=%v", got, ok)
	}
}

func TestWriteRejectsOversizeBody(t *testing.T) {
	dir := t.TempDir()
	_, err := Write(dir, WriteRequest{Name: "huge", Body: strings.Repeat("x", MaxInjectionBytes+1)})
	if !errors.Is(err, ErrSkillTooLarge) {
		t.Fatalf("err = %v, want ErrSkillTooLarge", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "huge.md")); !os.IsNotExist(statErr) {
		t.Error("a rejected oversized write must not create a file")
	}
}

func TestWriteRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../evil", "a/b", ".hidden", "UPPER", ""} {
		if _, err := Write(dir, WriteRequest{Name: name, Body: "x"}); !errors.Is(err, ErrInvalidSkillName) {
			t.Errorf("name %q: err = %v, want ErrInvalidSkillName", name, err)
		}
	}
	if _, err := skillPath(dir, "../evil"); !errors.Is(err, ErrInvalidSkillName) && !errors.Is(err, ErrUnsafePath) {
		t.Errorf("skillPath traversal err = %v, want a refusal", err)
	}
}

func TestDeleteRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "real.md")
	if err := os.WriteFile(target, []byte(goTestingSkill), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linked.md")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := Delete(dir, "linked"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Delete symlink err = %v, want ErrSymlink", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("the symlink itself must survive: %v", err)
	}
}
