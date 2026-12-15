package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// Every Claude settings file hive seeds turns Claude Code's commit and PR
// attribution off (hivecommons/hive#20620).

func assertClaudeAttributionOff(t *testing.T, path string) {
	t.Helper()
	parsed := readSettingsMap(t, path)
	want := map[string]any{"commit": "", "pr": ""}
	if got, ok := parsed[claudeAttributionKey].(map[string]any); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: %s = %#v, want %#v (no Co-Authored-By trailer, no Generated with footer)", path, claudeAttributionKey, parsed[claudeAttributionKey], want)
	}
	if v, ok := parsed[claudeIncludeCoAuthoredByKey]; !ok || v != false {
		t.Fatalf("%s: %s = %v (present %v), want false", path, claudeIncludeCoAuthoredByKey, v, ok)
	}
}

func TestEnsureClaudeSettingsTurnsAttributionOff(t *testing.T) {
	orig := inferenceHomePrefixOverride
	inferenceHomePrefixOverride = filepath.Join(t.TempDir(), "inference-home") + "-"
	t.Cleanup(func() { inferenceHomePrefixOverride = orig })
	os.Remove(claudeInferenceSettingsPath)

	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})
	m.ensureClaudeSettings("attr-off", 0)

	assertClaudeAttributionOff(t, filepath.Join(inferenceHomePath("attr-off"), ".claude", "settings.json"))
	assertClaudeAttributionOff(t, claudeInferenceSettingsPath)
}

func TestSharedClaudeSettingsTurnAttributionOff(t *testing.T) {
	path := withSharedClaudeDir(t)
	if err := os.WriteFile(path, []byte(`{"theme":"dark"}`), 0o666); err != nil {
		t.Fatal(err)
	}
	m := quietManager()
	m.ensureClaudeRemoteControlDefault(rcTestAgent())
	assertClaudeAttributionOff(t, path)
	if readSettingsMap(t, path)["theme"] != "dark" {
		t.Fatal("sibling key clobbered")
	}
	// Idempotent across relaunches.
	m.ensureClaudeRemoteControlDefault(rcTestAgent())
	assertClaudeAttributionOff(t, path)
}

// A sandbox Job seeds no settings file, so its claude command line must turn
// attribution off itself, with the same keys as the seed.
func TestSandboxClaudeCommandTurnsAttributionOff(t *testing.T) {
	var inline map[string]any
	if err := json.Unmarshal([]byte(claudeAttributionSettingsJSON), &inline); err != nil {
		t.Fatalf("inline settings are not JSON: %v", err)
	}
	seed := claudeAttributionSeed()
	if !reflect.DeepEqual(inline[claudeAttributionKey], seed[claudeAttributionKey]) || inline[claudeIncludeCoAuthoredByKey] != seed[claudeIncludeCoAuthoredByKey] {
		t.Fatalf("inline settings %v drift from the seed %v", inline, seed)
	}
	for _, backend := range []string{"", "claude"} {
		cmd, err := sandboxCommand(configSnapshot{Backend: backend, Model: "opus"}, sandboxPromptRelPath, false)
		if err != nil {
			t.Fatalf("sandboxCommand(%q): %v", backend, err)
		}
		if !strings.Contains(cmd[2], "--settings "+shellQuote(claudeAttributionSettingsJSON)) {
			t.Fatalf("sandbox claude command %q must carry the attribution-off settings", cmd[2])
		}
	}
}
