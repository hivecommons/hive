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
