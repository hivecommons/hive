package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestInspectCavemanHooks(t *testing.T) {
	home := t.TempDir()
	plugins := filepath.Join(home, ".claude", "plugins")
	broken := filepath.Join(plugins, "cache", "caveman", "caveman", "4.1.0")
	valid := filepath.Join(plugins, "cache", "caveman", "caveman", "4.2.0")
	tracker := filepath.Join(valid, "src", "hooks", "caveman-mode-tracker.js")
	if err := os.MkdirAll(filepath.Dir(tracker), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tracker, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(plugins, "installed_plugins.json")
	data, err := json.Marshal(map[string]any{"version": 2, "plugins": map[string]any{
		"caveman@caveman": []any{
			map[string]any{"installPath": broken, "scope": "user"},
			map[string]any{"installPath": valid, "scope": "user"},
			map[string]any{"installPath": "/unrelated/project", "scope": "project", "projectPath": "/another/workdir"},
			map[string]any{"installPath": valid, "scope": "project", "projectPath": home},
		},
		"other@market": []any{map[string]any{"installPath": "/missing/other"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := inspectCavemanHooks(home, home, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Missing) != 1 || result.Missing[0] != filepath.Join(broken, "src", "hooks", "caveman-mode-tracker.js") || !result.Healthy {
		t.Fatalf("probe result = %+v", result)
	}
	after, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(data) {
		t.Fatalf("registry was changed: %s", after)
	}
}

func TestInspectCavemanHooksHonorsDisabledPlugin(t *testing.T) {
	home := t.TempDir()
	workdir := filepath.Join(home, "work")
	homeSettings := filepath.Join(home, ".claude")
	projectSettings := filepath.Join(workdir, ".claude")
	for _, dir := range []string{homeSettings, projectSettings, filepath.Join(homeSettings, "plugins")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	registry := filepath.Join(homeSettings, "plugins", "installed_plugins.json")
	if err := os.WriteFile(registry, []byte(`{"plugins":{"caveman@caveman":[{"scope":"user","installPath":"/missing/caveman"}]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeSettings, "settings.json"), []byte(`{"enabledPlugins":{"caveman@caveman":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := inspectCavemanHooks(home, workdir, "")
	if err != nil || len(result.Missing) != 0 {
		t.Fatalf("disabled plugin: %+v, %v", result, err)
	}
	if err := os.WriteFile(filepath.Join(projectSettings, "settings.json"), []byte(`{"enabledPlugins":{"caveman@caveman":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = inspectCavemanHooks(home, workdir, "")
	if err != nil || len(result.Missing) != 1 {
		t.Fatalf("project override: %+v, %v", result, err)
	}
	if err := os.WriteFile(filepath.Join(projectSettings, "settings.local.json"), []byte(`{"enabledPlugins":{"caveman@caveman":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = inspectCavemanHooks(home, workdir, "")
	if err != nil || len(result.Missing) != 0 {
		t.Fatalf("local override: %+v, %v", result, err)
	}
}

func TestInspectCavemanHooksRejectsUnsafeRegistry(t *testing.T) {
	for _, kind := range []string{"fifo", "oversize", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".claude", "plugins")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			registry := filepath.Join(dir, "installed_plugins.json")
			switch kind {
			case "fifo":
				if err := syscall.Mkfifo(registry, 0600); err != nil {
					t.Fatal(err)
				}
			case "oversize":
				if err := os.WriteFile(registry, make([]byte, 1024*1024+1), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("/dev/null", registry); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := inspectCavemanHooks(home, home, ""); err == nil {
				t.Fatal("expected unsafe registry to be rejected")
			}
		})
	}
}

func TestCavemanProbeOutputBounded(t *testing.T) {
	var out cavemanProbeOutput
	data := make([]byte, cavemanProbeOutputLimit+1)
	if n, err := out.Write(data); err != nil || n != len(data) {
		t.Fatalf("write = %d, %v", n, err)
	}
	if !out.truncated || out.Len() != cavemanProbeOutputLimit {
		t.Fatalf("truncated = %v, length = %d", out.truncated, out.Len())
	}
}

func TestCavemanHookSettingsPreservesAdvisor(t *testing.T) {
	settings, err := claudeLaunchSettings(true, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		EnabledPlugins map[string]bool            `json:"enabledPlugins"`
		Hooks          map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settings), &got); err != nil {
		t.Fatal(err)
	}
	if value, ok := got.EnabledPlugins["caveman@caveman"]; !ok || value {
		t.Fatalf("plugin not disabled: %s", settings)
	}
	if len(got.Hooks) == 0 {
		t.Fatalf("advisor hooks lost: %s", settings)
	}
}

// TestDropBrokenCavemanRegistrationLeavesSharedSettings is the per-UID layout
// from #24169: ~/.claude/settings.json is a symlink to a read-only shared
// settings file with caveman enabled. The repair must clear the broken
// registration without writing that file, where `claude plugin uninstall`
// failed with EPERM and left the plugin broken on every launch.
func TestDropBrokenCavemanRegistrationLeavesSharedSettings(t *testing.T) {
	root := t.TempDir()
	sharedDir := filepath.Join(root, "shared", ".claude")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(sharedDir, "settings.json")
	sharedData := []byte(`{"enabledPlugins":{"caveman@caveman":true}}`)
	if err := os.WriteFile(shared, sharedData, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sharedDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sharedDir, 0o755) })

	home := filepath.Join(root, "agent")
	workdir := filepath.Join(root, "work")
	plugins := filepath.Join(home, ".claude", "plugins")
	broken := filepath.Join(plugins, "cache", "caveman", "caveman", "4.1.0")
	if err := os.MkdirAll(filepath.Join(broken, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(home, ".claude", "settings.json")); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(plugins, "installed_plugins.json")
	data, err := json.Marshal(map[string]any{"version": 2, "plugins": map[string]any{
		"caveman@caveman": []any{map[string]any{"installPath": broken, "scope": "user"}},
		"other@market":    []any{map[string]any{"installPath": "/missing/other", "scope": "user"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := inspectCavemanHooks(home, workdir, ""); err != nil || len(result.Missing) != 1 {
		t.Fatalf("setup probe = %+v, %v", result, err)
	}

	if err := dropBrokenCavemanRegistration(home, workdir, ""); err != nil {
		t.Fatal(err)
	}

	if result, err := inspectCavemanHooks(home, workdir, ""); err != nil || len(result.Missing) != 0 {
		t.Fatalf("probe after repair = %+v, %v", result, err)
	}
	var after struct {
		Plugins map[string]any `json:"plugins"`
	}
	raw, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &after); err != nil {
		t.Fatal(err)
	}
	if _, ok := after.Plugins["caveman@caveman"]; ok {
		t.Fatalf("broken caveman registration kept: %s", raw)
	}
	if _, ok := after.Plugins["other@market"]; !ok {
		t.Fatalf("unrelated registration dropped: %s", raw)
	}
	if _, err := os.Stat(broken); !os.IsNotExist(err) {
		t.Fatalf("broken install dir still present: %v", err)
	}
	got, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(sharedData) {
		t.Fatalf("shared settings changed: %s", got)
	}
	info, err := os.Lstat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o444 {
		t.Fatalf("shared settings mode = %v", info.Mode())
	}
}
