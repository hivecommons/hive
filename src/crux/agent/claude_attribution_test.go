package agent

import (
	"os"
	"path/filepath"
	"reflect"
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

func TestInferenceSettingsSeedTurnsAttributionOff(t *testing.T) {
	seed := inferenceSettingsSeed()
	if !reflect.DeepEqual(seed[claudeAttributionKey], map[string]any{"commit": "", "pr": ""}) {
		t.Fatalf("inferenceSettingsSeed[%s] = %#v", claudeAttributionKey, seed[claudeAttributionKey])
	}
	if seed[claudeIncludeCoAuthoredByKey] != false {
		t.Fatalf("inferenceSettingsSeed[%s] = %v, want false", claudeIncludeCoAuthoredByKey, seed[claudeIncludeCoAuthoredByKey])
	}
	// The attribution keys join the seed; they never replace its other keys.
	if seed["skipDangerousModePermissionPrompt"] != true || seed[remoteControlSettingKey] != false {
		t.Fatalf("existing seed keys lost: %#v", seed)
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
