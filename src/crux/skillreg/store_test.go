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

// TestWriteValidatesVersion proves the version is checked at write, not left as
// free text: only one to three dotted numeric parts, with empty meaning the
// default.
func TestWriteValidatesVersion(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"1.x", "v1", "1.2.3.4"} {
		_, err := Write(dir, WriteRequest{Name: "demo", Version: bad, Body: "x"})
		if !errors.Is(err, ErrInvalidSkillVersion) {
			t.Errorf("version %q: err = %v, want ErrInvalidSkillVersion", bad, err)
			continue
		}
		if !strings.Contains(err.Error(), bad) {
			t.Errorf("version %q: error %q must name the offending value", bad, err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "demo.md")); !os.IsNotExist(statErr) {
			t.Fatalf("a rejected version must not create a file")
		}
	}
	for _, good := range []string{"", "1", "1.2", "1.2.3"} {
		req := WriteRequest{Name: "demo", Version: good, Body: "x"}
		if _, err := Write(dir, req); err != nil {
			t.Errorf("version %q: Write err = %v, want accepted", good, err)
		}
		if err := os.Remove(filepath.Join(dir, "demo.md")); err != nil {
			t.Fatal(err)
		}
	}
}

// TestListFilesReportsInvalidVersionAsSkipped proves a hand-placed file with a
// bad front-matter version is reported, not silently defaulted.
func TestListFilesReportsInvalidVersionAsSkipped(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "typo.md", "---\nname: typo\nversion: 1.x\n---\nbody")

	entries, err := ListFiles(dir)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want one", entries)
	}
	if entries[0].Loaded {
		t.Fatalf("entry = %+v, want not loaded", entries[0])
	}
	if want := `invalid version "1.x": expected 1, 1.2 or 1.2.3`; entries[0].SkipReason != want {
		t.Errorf("skipReason = %q, want %q", entries[0].SkipReason, want)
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

func TestListFilesMissingDirIsEmpty(t *testing.T) {
	entries, err := ListFiles(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("ListFiles missing dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries = %v, want none", entries)
	}
}

func TestListFilesRefusesSymlinkDir(t *testing.T) {
	realDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "skills-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ListFiles(link); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ListFiles symlinked dir err = %v, want ErrSymlink", err)
	}
}

func TestListFilesReportsUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "locked.md")
	if err := os.WriteFile(path, []byte("body"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	entries, err := ListFiles(dir)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %v, want one", entries)
	}
	if entries[0].Loaded {
		t.Skip("running as root bypasses file permissions")
	}
	if !strings.Contains(entries[0].SkipReason, "unreadable") {
		t.Errorf("skipReason = %q, want unreadable", entries[0].SkipReason)
	}
}

// TestWriteCreatesDirectory covers the absent-directory path (and ensures the
// operator does not have to pre-create /data/skills).
func TestWriteCreatesDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "skills")
	if _, err := Write(dir, WriteRequest{Name: "demo", Body: "body"}); err != nil {
		t.Fatalf("Write into absent dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "demo.md")); err != nil {
		t.Errorf("skill not created: %v", err)
	}
}

func TestWriteRefusesSymlinkDir(t *testing.T) {
	realDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "skills-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Write(link, WriteRequest{Name: "demo", Body: "x"}); !errors.Is(err, ErrSymlink) {
		t.Fatalf("err = %v, want ErrSymlink", err)
	}
}

func TestWriteRefusesSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(t.TempDir(), "real.md")
	if err := os.WriteFile(real, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "demo.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Write(dir, WriteRequest{Name: "demo", Body: "new"}); !errors.Is(err, ErrSymlink) {
		t.Fatalf("err = %v, want ErrSymlink", err)
	}
}

func TestWriteRefusesDirectoryTarget(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "demo.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(dir, WriteRequest{Name: "demo", Body: "x"}); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
}

func TestWriteRefusesNonDirectoryPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, WriteRequest{Name: "demo", Body: "x"}); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
}

func TestReadFileRoundTripAndErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := Write(dir, WriteRequest{Name: "demo", Version: "2.0.0", Description: "d", Tags: []string{"t"}, Body: "the body"}); err != nil {
		t.Fatal(err)
	}
	entry, body, err := ReadFile(dir, "demo")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !entry.Loaded || entry.Name != "demo" || entry.Version != "2.0.0" || body != "the body" {
		t.Errorf("entry=%+v body=%q", entry, body)
	}
	if _, _, err := ReadFile(dir, "Bad_Name"); !errors.Is(err, ErrInvalidSkillName) {
		t.Errorf("invalid name err = %v", err)
	}
	if _, _, err := ReadFile(dir, "missing"); !os.IsNotExist(err) {
		t.Errorf("missing file err = %v, want not-exist", err)
	}
	real := filepath.Join(t.TempDir(), "real.md")
	if err := os.WriteFile(real, []byte("body"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "linked.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := ReadFile(dir, "linked"); !errors.Is(err, ErrSymlink) {
		t.Errorf("symlink err = %v, want ErrSymlink", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFile(dir, "adir"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("directory err = %v, want ErrNotRegular", err)
	}
}

func TestDeleteRoundTripAndErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := Write(dir, WriteRequest{Name: "demo", Body: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := Delete(dir, "demo"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "demo.md")); !os.IsNotExist(err) {
		t.Error("file should be gone")
	}
	if err := Delete(dir, "demo"); !os.IsNotExist(err) {
		t.Errorf("delete missing err = %v, want not-exist", err)
	}
	if err := Delete(dir, "Bad_Name"); !errors.Is(err, ErrInvalidSkillName) {
		t.Errorf("invalid name err = %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Delete(dir, "adir"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("directory err = %v, want ErrNotRegular", err)
	}
}

func TestRenderFileEmitsFrontMatter(t *testing.T) {
	content, err := RenderFile(WriteRequest{Name: "demo", Version: "1.0.0", Description: "desc", Tags: []string{" a ", "", "b"}, Body: "body\n\n"})
	if err != nil {
		t.Fatalf("RenderFile: %v", err)
	}
	for _, want := range []string{"---\n", "name: demo", "version: 1.0.0", "description: desc", "- a", "- b", "body"} {
		if !strings.Contains(content, want) {
			t.Errorf("rendered file missing %q:\n%s", want, content)
		}
	}
	if strings.HasSuffix(content, "\n\n") {
		t.Error("RenderFile should not leave a blank trailing line")
	}
}
