package agent

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewManagerWarnsOnUnusableUIDMap(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte(`{"agents":`), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		path string
		warn bool
	}{
		{name: "corrupt", path: corrupt, warn: true},
		{name: "missing", path: filepath.Join(dir, "absent.json"), warn: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			NewManagerWithOptions(nil, slog.New(slog.NewTextHandler(&logs, nil)), ProjectContext{}, WithUIDMapPath(tc.path))
			if got := strings.Contains(logs.String(), `level=WARN msg="UID map unusable"`); got != tc.warn {
				t.Fatalf("warned = %v, want %v; logs:\n%s", got, tc.warn, logs.String())
			}
		})
	}
}
