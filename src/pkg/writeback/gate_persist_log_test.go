package writeback

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func persistGate(t *testing.T, path string) (*Gate, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	g := New(Config{}, Deps{Logger: slog.New(slog.NewTextHandler(&buf, nil))}, path)
	return g, &buf
}

func TestLoadMissingFileIsSilent(t *testing.T) {
	_, buf := persistGate(t, filepath.Join(t.TempDir(), "gate.json"))
	if buf.Len() != 0 {
		t.Fatalf("missing state file logged: %s", buf)
	}
}

func TestLoadCorruptFileLogsError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gate.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, buf := persistGate(t, p)
	if !strings.Contains(buf.String(), "level=ERROR") || !strings.Contains(buf.String(), "corrupt") {
		t.Fatalf("expected ERROR log, got %q", buf)
	}
}

func TestSaveFailureLogsWarn(t *testing.T) {
	dir := t.TempDir()
	// A regular file where the parent directory should be makes MkdirAll fail.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	g, buf := persistGate(t, filepath.Join(blocker, "gate.json"))
	g.mu.Lock()
	g.saveLocked()
	g.mu.Unlock()
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "not saved") {
		t.Fatalf("expected WARN log, got %q", buf)
	}
}
