package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSetAgentPausedAndSave_ResumeClearsAgentFilePause reproduces #20628: an
// agent edited from the dashboard while paused had its whole entry, including
// `paused: true`, written to /data/agent-configs/<name>.yaml. The operator's
// resume reached hive.yaml and the dashboard overlay only, and the loader
// carries the file's `paused: true` over both (#18804), so the next load (a
// pod roll, an upgrade) paused the agent again with no trigger or reason.
func TestSetAgentPausedAndSave_ResumeClearsAgentFilePause(t *testing.T) {
	dir := t.TempDir()
	hermeticPersistPaths(t, dir)
	agentsDir := filepath.Join(dir, "agent-configs")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seed := "project:\n  org: testorg\n  repos: [repo1]\ngithub:\n  token: ghp_test123456789\ndata:\n  agents_dir: " + agentsDir + "\nagents:\n  security:\n    backend: copilot\n    model: claude-sonnet-4-6\n"
	overlay := `
project:
  org: testorg
  repos: [repo1]
agents:
  security:
    backend: copilot
    model: claude-sonnet-4-6
    paused: true
`
	file := `
backend: copilot
model: claude-sonnet-4-6
paused: true
sandbox:
  enabled: true
  image: security/sandbox:1
`
	filePath := filepath.Join(agentsDir, "security.yaml")
	if err := os.WriteFile(filePath, []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	seedPath := setupOverlayReviewSandbox(t, seed, overlay)

	cfg, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("LoadWithDashboardOverlay: %v", err)
	}
	if !cfg.Agents["security"].Paused {
		t.Fatal("precondition: the agent file's paused: true must load as paused")
	}

	// The resume path: AgentMgr.Resume -> persistPauseCallback.
	if _, err := cfg.SetAgentPausedAndSave("security", false); err != nil {
		t.Fatalf("SetAgentPausedAndSave: %v", err)
	}

	reloaded, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	a := reloaded.Agents["security"]
	if a.Paused {
		t.Fatal("resumed agent was paused again by its per-agent file on the next load")
	}
	if a.Sandbox == nil || a.Sandbox.Image != "security/sandbox:1" {
		t.Errorf("clearing the pause must keep the rest of the agent file, sandbox = %+v", a.Sandbox)
	}
}

func TestClearAgentFilePause(t *testing.T) {
	dir := t.TempDir()

	if changed, err := ClearAgentFilePause(dir, "missing"); err != nil || changed {
		t.Fatalf("missing file: changed=%v err=%v, want no-op", changed, err)
	}

	unpaused := "backend: copilot\nmodel: m\n"
	if err := os.WriteFile(filepath.Join(dir, "idle.yaml"), []byte(unpaused), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed, err := ClearAgentFilePause(dir, "idle"); err != nil || changed {
		t.Fatalf("unpaused file: changed=%v err=%v, want no-op", changed, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "idle.yaml")); string(got) != unpaused {
		t.Errorf("unpaused file was rewritten: %q", got)
	}

	paused := "backend: copilot\nmodel: m\npaused: true\npause_owner: operator\n"
	path := filepath.Join(dir, "sec.yaml")
	if err := os.WriteFile(path, []byte(paused), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := ClearAgentFilePause(dir, "sec")
	if err != nil || !changed {
		t.Fatalf("paused file: changed=%v err=%v, want changed", changed, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	if !strings.Contains(s, "paused: false") || strings.Contains(s, "paused: true") {
		t.Errorf("paused not cleared: %q", s)
	}
	for _, keep := range []string{"backend: copilot", "model: m", "pause_owner: operator"} {
		if !strings.Contains(s, keep) {
			t.Errorf("lost %q: %q", keep, s)
		}
	}

	if _, err := ClearAgentFilePause(dir, "../escape"); err == nil {
		t.Error("path-escaping name must be refused")
	}
}
