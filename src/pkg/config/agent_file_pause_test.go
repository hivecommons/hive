package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for hivecommons/hive#20628: an agent whose per-agent file
// (/data/agent-configs/<name>.yaml) said `paused: true` came back paused after
// every restart, however often the owner resumed it from the dashboard. The
// load carries a file pause over every other layer (#18804), and the resume
// persisted only to hive.yaml and the dashboard overlay, so the file kept
// re-pausing the agent. The owner saw it "pause itself" once a day.

const agentFilePauseFile = `# operator notes stay put
id: sec-check
backend: claude
model: claude-sonnet-4-6
paused: true
pause_owner: operator
description: |
    Security lane.
`

func writeAgentFilePauseFixture(t *testing.T, file string) (seedPath, agentsDir string) {
	t.Helper()
	dir := t.TempDir()
	agentsDir = filepath.Join(dir, "agent-configs")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seedPath = filepath.Join(dir, "hive.yaml.runtime")
	seed := `
project:
  org: testorg
  repos: [repo1]
github:
  token: ghp_test123456789
data:
  agents_dir: ` + agentsDir + `
agents:
  sec-check:
    backend: claude
    model: claude-sonnet-4-6
  scanner:
    backend: claude
    model: claude-sonnet-4-6
`
	if err := os.WriteFile(seedPath, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	if file != "" {
		if err := os.WriteFile(filepath.Join(agentsDir, "sec-check.yaml"), []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	overlayPath := filepath.Join(dir, "hive.yaml.dashboard")
	origOverlay := DashboardOverlayFile
	DashboardOverlayFile = overlayPath
	t.Cleanup(func() { DashboardOverlayFile = origOverlay })
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	return seedPath, agentsDir
}

func TestAgentFilePause_ResumeSurvivesRestart(t *testing.T) {
	seedPath, agentsDir := writeAgentFilePauseFixture(t, agentFilePauseFile)
	filePath := filepath.Join(agentsDir, "sec-check.yaml")

	cfg, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("LoadWithDashboardOverlay: %v", err)
	}
	if !cfg.Agents["sec-check"].Paused {
		t.Fatalf("per-agent file paused: true not carried at load")
	}
	if got := cfg.AgentFilePauses["sec-check"]; got != filePath {
		t.Fatalf("AgentFilePauses[sec-check] = %q, want %q (boot cannot name the cause)", got, filePath)
	}
	if _, ok := cfg.AgentFilePauses["scanner"]; ok {
		t.Fatalf("scanner has no per-agent file but was recorded as file-paused")
	}

	changed, err := cfg.SetAgentPausedAndSave("sec-check", false)
	if err != nil {
		t.Fatalf("SetAgentPausedAndSave(resume): %v", err)
	}
	if !changed {
		t.Fatalf("resume reported no change")
	}
	if _, ok := cfg.AgentFilePauses["sec-check"]; ok {
		t.Errorf("AgentFilePauses still names sec-check after the resume cleared its file")
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "paused: true") {
		t.Fatalf("resume left paused: true in the per-agent file:\n%s", text)
	}
	for _, keep := range []string{"# operator notes stay put", "pause_owner: operator", "model: claude-sonnet-4-6", "Security lane."} {
		if !strings.Contains(text, keep) {
			t.Errorf("clearing the pause dropped %q from the per-agent file:\n%s", keep, text)
		}
	}

	// The restart: the resume must hold.
	reloaded, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.Agents["sec-check"].Paused {
		t.Fatalf("sec-check came back paused after restart although the owner resumed it (#20628)")
	}
	if len(reloaded.AgentFilePauses) != 0 {
		t.Errorf("AgentFilePauses = %v after reload, want empty", reloaded.AgentFilePauses)
	}
}

// A pause keeps the per-agent file as it is: only a resume clears it, and a
// pause persisted to hive.yaml still survives the restart.
func TestAgentFilePause_PauseLeavesFileAndPersists(t *testing.T) {
	seedPath, agentsDir := writeAgentFilePauseFixture(t, "")
	cfg, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("LoadWithDashboardOverlay: %v", err)
	}
	if _, err := cfg.SetAgentPausedAndSave("sec-check", true); err != nil {
		t.Fatalf("SetAgentPausedAndSave(pause): %v", err)
	}
	if _, err := os.Stat(filepath.Join(agentsDir, "sec-check.yaml")); !os.IsNotExist(err) {
		t.Fatalf("pause created a per-agent file (stat err %v)", err)
	}
	reloaded, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !reloaded.Agents["sec-check"].Paused {
		t.Fatalf("pause did not survive restart")
	}
	if len(reloaded.AgentFilePauses) != 0 {
		t.Errorf("a hive.yaml pause was attributed to a per-agent file: %v", reloaded.AgentFilePauses)
	}
}

// A stale file pause is repaired by the next resume even when the in-memory
// flag already says running.
func TestAgentFilePause_ResumeClearsFileWhenMemoryAlreadyRunning(t *testing.T) {
	seedPath, agentsDir := writeAgentFilePauseFixture(t, agentFilePauseFile)
	cfg, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("LoadWithDashboardOverlay: %v", err)
	}
	ac := cfg.Agents["sec-check"]
	ac.Paused = false
	cfg.Agents["sec-check"] = ac

	changed, err := cfg.SetAgentPausedAndSave("sec-check", false)
	if err != nil {
		t.Fatalf("SetAgentPausedAndSave: %v", err)
	}
	if changed {
		t.Errorf("changed = true with the in-memory flag already false")
	}
	data, err := os.ReadFile(filepath.Join(agentsDir, "sec-check.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "paused: true") {
		t.Fatalf("stale file pause not cleared:\n%s", data)
	}
}

func TestClearAgentFilePause(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name+".yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if changed, err := ClearAgentFilePause(dir, "missing"); err != nil || changed {
		t.Errorf("missing file: changed=%v err=%v, want false, nil", changed, err)
	}

	runningBody := "backend: claude\npaused: false\n"
	running := write("running", runningBody)
	if changed, err := ClearAgentFilePause(dir, "running"); err != nil || changed {
		t.Errorf("paused: false file: changed=%v err=%v, want false, nil", changed, err)
	}
	if data, _ := os.ReadFile(running); string(data) != runningBody {
		t.Errorf("file without a pause was rewritten:\n%s", data)
	}

	paused := write("paused", "backend: claude\npaused: true\n")
	changed, err := ClearAgentFilePause(dir, "paused")
	if err != nil || !changed {
		t.Fatalf("paused file: changed=%v err=%v, want true, nil", changed, err)
	}
	info, err := os.Stat(paused)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, want 0600 preserved", info.Mode().Perm())
	}
	files, err := LoadAgentOverrides(dir)
	if err != nil {
		t.Fatalf("LoadAgentOverrides after clear: %v", err)
	}
	if files["paused"].Paused {
		t.Errorf("file still loads as paused after clear")
	}
	if files["paused"].Backend != "claude" {
		t.Errorf("backend lost: %q", files["paused"].Backend)
	}

	write("broken", "paused: [true\n")
	if _, err := ClearAgentFilePause(dir, "broken"); err == nil {
		t.Errorf("unparseable file: want an error")
	}

	for _, bad := range []string{"../x", "a/b", `a\b`} {
		if _, err := ClearAgentFilePause(dir, bad); err == nil {
			t.Errorf("name %q: want invalid-name error", bad)
		}
	}
}

// A dashboard edit of a paused agent must not write the in-memory pause into
// its per-agent file: that file pause is what kept re-pausing the reporter's
// agent after every resume (#20628). The file's own value is kept.
func TestSaveAgentFile_KeepsFilePauseValue(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sec-check.yaml")

	edited := AgentConfig{Backend: "claude", Model: "claude-sonnet-4-6", Paused: true}
	if err := SaveAgentFile(dir, "sec-check", edited); err != nil {
		t.Fatalf("SaveAgentFile (new file): %v", err)
	}
	files, err := LoadAgentOverrides(dir)
	if err != nil {
		t.Fatal(err)
	}
	if files["sec-check"].Paused {
		t.Fatalf("an edit of a paused agent wrote paused: true into a new per-agent file")
	}

	if err := os.WriteFile(path, []byte("backend: claude\npaused: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edited.Paused = false
	if err := SaveAgentFile(dir, "sec-check", edited); err != nil {
		t.Fatalf("SaveAgentFile (hand-paused file): %v", err)
	}
	files, err = LoadAgentOverrides(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !files["sec-check"].Paused {
		t.Errorf("an edit dropped the pause an operator wrote into the file")
	}
	if files["sec-check"].Model != "claude-sonnet-4-6" {
		t.Errorf("edit not written: model = %q", files["sec-check"].Model)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestClearAgentFilePauseFor(t *testing.T) {
	seedPath, agentsDir := writeAgentFilePauseFixture(t, agentFilePauseFile)
	cfg, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("LoadWithDashboardOverlay: %v", err)
	}
	if err := cfg.ClearAgentFilePauseFor("ghost"); err != nil {
		t.Errorf("unknown agent: %v", err)
	}
	if err := cfg.ClearAgentFilePauseFor("sec-check"); err != nil {
		t.Fatalf("ClearAgentFilePauseFor: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(agentsDir, "sec-check.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "paused: true") {
		t.Fatalf("file pause not cleared:\n%s", data)
	}
	if _, ok := cfg.AgentFilePauses["sec-check"]; ok {
		t.Errorf("AgentFilePauses still names sec-check")
	}
}
