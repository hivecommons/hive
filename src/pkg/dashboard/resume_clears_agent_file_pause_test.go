package dashboard

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#20628: a resume of an agent that is already running does
// not call Resume, but a stale `paused: true` in its per-agent file would
// still re-pause it at the next restart. The no-op resume must clear it.
func TestResumeNotPausedAgentClearsStaleFilePause(t *testing.T) {
	s, deps := apiServer(t)
	dir := t.TempDir()
	deps.Config.Data.AgentsDir = dir
	path := filepath.Join(dir, "scanner.yaml")
	if err := os.WriteFile(path, []byte("backend: claude\npaused: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doPost(s, "/api/resume/scanner", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("noop resume = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "paused: true") {
		t.Fatalf("no-op resume left a stale file pause that re-pauses the agent at restart:\n%s", data)
	}
	if !strings.Contains(string(data), "backend: claude") {
		t.Errorf("clearing the pause dropped other keys:\n%s", data)
	}
}
