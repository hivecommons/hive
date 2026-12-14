package beads

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadArchive(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	read := func() error {
		ids = nil
		return s.ReadArchive(func(a ArchivedBead) { ids = append(ids, a.ID) })
	}
	if err := read(); err != nil || len(ids) != 0 {
		t.Fatalf("missing archive: ids=%v err=%v", ids, err)
	}
	path := filepath.Join(dir, archiveFileName)
	// A bad line, an ID-less record and an unterminated last line.
	if err := os.WriteFile(path, []byte("{\"id\":\"a\"}\nnot json\n{}\n\n{\"id\":\"b\"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := read(); err != nil || len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := read(); err == nil {
		t.Fatal("unreadable archive: want an error")
	}
}
