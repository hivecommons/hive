package hivectl

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckBackendRecordsOnlyWhenFound(t *testing.T) {
	dir := t.TempDir()
	store := NewProfileStore(dir)
	found := func(bin string) (string, error) { return "/usr/bin/" + bin, nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }

	res, err := store.CheckBackend("kiro", true, found)
	if err != nil || !res.Found || !res.Recorded || res.Binary != "kiro-cli" {
		t.Fatalf("found check = %+v, %v", res, err)
	}
	if _, err := store.CheckBackend("kiro", true, found); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, checkedBackendsFileName))
	if err != nil || string(data) != "kiro\n" {
		t.Fatalf("checked-backends = %q, %v; want one kiro line", data, err)
	}

	res, err = store.CheckBackend("claude", true, missing)
	if err != nil || res.Found || res.Recorded {
		t.Fatalf("missing check = %+v, %v", res, err)
	}
	if got, _ := store.CheckedBackends(); len(got) != 1 {
		t.Fatalf("checked = %v, want only kiro", got)
	}
	if _, err := store.CheckBackend("nope", true, found); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("unknown backend err = %v", err)
	}
}

func TestListBackendsSortsCheckedFirst(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	look := func(bin string) (string, error) {
		if bin == "goose" {
			return "/usr/bin/goose", nil
		}
		return "", errors.New("not found")
	}
	if _, err := store.CheckBackend("goose", true, look); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListBackends(look)
	if err != nil || len(rows) != len(KnownBackends) {
		t.Fatalf("rows = %d, %v", len(rows), err)
	}
	if rows[0].Backend != "goose" || !rows[0].Found || !rows[0].Checked || rows[1].Checked {
		t.Fatalf("rows[0:2] = %+v %+v", rows[0], rows[1])
	}
	if _, err := store.ListBackends(nil); err != nil {
		t.Fatal(err)
	}
}

func TestCheckBackendRecordFailureIsReported(t *testing.T) {
	file := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewProfileStore(filepath.Join(file, "cfg"))
	found := func(bin string) (string, error) { return "/usr/bin/" + bin, nil }
	if _, err := store.CheckBackend("claude", true, found); err == nil {
		t.Fatal("recording under a file must fail")
	}
}
