package serve

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/agent/tmux"
	"github.com/hivecommons/hive/crux/api"
)

// fakeTmuxDir returns a directory holding an executable named tmux, for a
// PATH that resolves it without needing a real install.
func fakeTmuxDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHealthTmuxMissingIs503(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var h api.Health
	newFamServer(t).expect(http.MethodGet, api.PathHealth, nil, http.StatusServiceUnavailable, &h)
	if h.Tmux != "" || h.Version != api.Version {
		t.Fatalf("health: %+v", h)
	}
	// The body is also an api.Error, so api.Client callers see the cause.
	// The exact text pins the single wrap — tmux.LookPath's "<program> not
	// found on PATH: <cause>" quoted verbatim — so a health check that
	// re-wraps it (the doubled prefix) or a funnel that drops its wrap
	// both fail here.
	if h.Code != api.CodeUnavailable || h.Error != `tmux not found on PATH: exec: "tmux": executable file not found in $PATH` {
		t.Fatalf("health error: %+v", h)
	}
}

// An unknown CRUX_SESSION_BACKEND is its own cause: the error names the
// variable, not a program missing from PATH.
func TestHealthUnknownBackendIs503(t *testing.T) {
	t.Setenv("PATH", fakeTmuxDir(t))
	t.Setenv(tmux.BackendEnv, "screen")
	var h api.Health
	newFamServer(t).expect(http.MethodGet, api.PathHealth, nil, http.StatusServiceUnavailable, &h)
	if h.Tmux != "" || h.Code != api.CodeUnavailable || !strings.Contains(h.Error, "unknown "+tmux.BackendEnv) {
		t.Fatalf("health: %+v", h)
	}
	if strings.Contains(h.Error, "not found on PATH") {
		t.Fatalf("a backend-value error misread as a missing binary: %s", h.Error)
	}
}

func TestHealthTmuxPresentIs200(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	var h api.Health
	newFamServer(t).expect(http.MethodGet, api.PathHealth, nil, http.StatusOK, &h)
	if h.Tmux == "" {
		t.Fatalf("health: %+v", h)
	}
}
