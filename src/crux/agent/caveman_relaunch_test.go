package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Tests for #24347: the caveman repair must leave a registration that is still
// healthy at the next launch, and a repair whose reinstall installed nothing
// must not be reported healthy.

func writeCavemanTracker(t *testing.T, installPath string) {
	t.Helper()
	tracker := filepath.Join(installPath, "src", "hooks", "caveman-mode-tracker.js")
	if err := os.MkdirAll(filepath.Dir(tracker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tracker, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeCavemanRegistry(t *testing.T, home string, entries ...map[string]any) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "plugins")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	plugins := map[string]any{}
	if len(entries) > 0 {
		list := make([]any, len(entries))
		for i, e := range entries {
			list[i] = e
		}
		plugins["caveman@caveman"] = list
	}
	data, err := json.Marshal(map[string]any{"version": 2, "plugins": plugins})
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(dir, "installed_plugins.json")
	if err := os.WriteFile(registry, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return registry
}

func cavemanCacheDir(home, version string) string {
	return filepath.Join(home, ".claude", "plugins", "cache", "caveman", "caveman", version)
}

// Two launches of one agent with a healthy user registration: the second
// launch's probe finds nothing missing and nothing in the launch path's
// repair step touches the registration.
func TestCavemanRelaunchKeepsHealthyRegistration(t *testing.T) {
	home := t.TempDir()
	valid := cavemanCacheDir(home, "4.1.0")
	writeCavemanTracker(t, valid)
	registry := writeCavemanRegistry(t, home, map[string]any{"scope": "user", "version": "4.1.0", "installPath": valid})
	before, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	for launch := 1; launch <= 2; launch++ {
		result, err := inspectCavemanHooks(home, home, "")
		if err != nil {
			t.Fatal(err)
		}
		missing, healthy, unregistered := cavemanProbeVerdict(result, true)
		if missing || !healthy || unregistered {
			t.Fatalf("launch %d: verdict = (%v,%v,%v), want healthy; probe %+v", launch, missing, healthy, unregistered, result)
		}
		if len(result.Entries) != 1 || result.Entries[0].Version != "4.1.0" || !result.Entries[0].Exists {
			t.Fatalf("launch %d: entries = %+v", launch, result.Entries)
		}
		repaired := false
		probeAndRepairCaveman(func() (bool, bool) { return missing, healthy }, func() { repaired = true }, true)
		if repaired {
			t.Fatalf("launch %d: repair ran on a healthy registration", launch)
		}
		// The drop is the only part of the repair hive owns; on a healthy
		// registration it must be a no-op.
		if err := dropBrokenCavemanRegistration(home, home, ""); err != nil {
			t.Fatal(err)
		}
	}
	after, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("registry changed across launches:\n%s\n%s", before, after)
	}
	if _, err := os.Stat(valid); err != nil {
		t.Fatalf("healthy install dir removed: %v", err)
	}
}

// A registration pointing at an older version directory that no longer
// exists while a newer one does: the repair drops the stale entry, keeps the
// newer directory, and once the forced reinstall registers it the next
// launch's probe is healthy.
func TestCavemanRepairOfStaleVersionStaysHealthy(t *testing.T) {
	home := t.TempDir()
	stale := cavemanCacheDir(home, "4.1.0")
	newer := cavemanCacheDir(home, "4.2.0")
	writeCavemanTracker(t, newer)
	registry := writeCavemanRegistry(t, home, map[string]any{"scope": "user", "version": "4.1.0", "installPath": stale})

	result, err := inspectCavemanHooks(home, home, "")
	if err != nil {
		t.Fatal(err)
	}
	if missing, _, _ := cavemanProbeVerdict(result, true); !missing {
		t.Fatalf("stale entry not reported missing: %+v", result)
	}
	if err := dropBrokenCavemanRegistration(home, home, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(newer); err != nil {
		t.Fatalf("drop removed the newer version directory: %v", err)
	}

	// An installer that skipped (the pre-#24347 unforced reinstall) leaves
	// no registration: that must not count as repaired.
	result, err = inspectCavemanHooks(home, home, "")
	if err != nil {
		t.Fatal(err)
	}
	if missing, healthy, unregistered := cavemanProbeVerdict(result, true); missing || healthy || !unregistered {
		t.Fatalf("skipped reinstall: verdict = (%v,%v,%v), want unregistered", missing, healthy, unregistered)
	}

	// The forced reinstall registers the version it installed.
	data, err := json.Marshal(map[string]any{"version": 2, "plugins": map[string]any{
		"caveman@caveman": []any{map[string]any{"scope": "user", "version": "4.2.0", "installPath": newer}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"after repair", "next launch"} {
		result, err = inspectCavemanHooks(home, home, "")
		if err != nil {
			t.Fatal(err)
		}
		if missing, healthy, _ := cavemanProbeVerdict(result, true); missing || !healthy {
			t.Fatalf("%s: verdict not healthy: %+v", stage, result)
		}
		if err := dropBrokenCavemanRegistration(home, home, ""); err != nil {
			t.Fatal(err)
		}
	}
}

// After a repair, the condition is cleared only on a healthy probe. A repair
// that left no registration is not healthy, so the next launch cannot see a
// cleared condition over a plugin that is still absent; a healthy one is, so
// the next launch raises nothing.
func TestCavemanProbeVerdict(t *testing.T) {
	missingHook := []string{"/x/src/hooks/caveman-mode-tracker.js"}
	cases := []struct {
		name                           string
		result                         cavemanHookProbeResult
		want                           bool
		missing, healthy, unregistered bool
	}{
		{"healthy", cavemanHookProbeResult{Healthy: true}, true, false, true, false},
		{"missing", cavemanHookProbeResult{Missing: missingHook}, true, true, false, false},
		{"ambiguous", cavemanHookProbeResult{Missing: missingHook, Healthy: true}, true, false, false, false},
		{"unregistered after install", cavemanHookProbeResult{}, true, false, false, true},
		{"disabled in settings", cavemanHookProbeResult{Disabled: true}, true, false, true, false},
		{"not wanted, none registered", cavemanHookProbeResult{}, false, false, true, false},
		{"not wanted, broken registration", cavemanHookProbeResult{Missing: missingHook}, false, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			missing, healthy, unregistered := cavemanProbeVerdict(tc.result, tc.want)
			if missing != tc.missing || healthy != tc.healthy || unregistered != tc.unregistered {
				t.Fatalf("got (%v,%v,%v), want (%v,%v,%v)", missing, healthy, unregistered, tc.missing, tc.healthy, tc.unregistered)
			}
		})
	}
}

func TestInspectCavemanHooksReportsDisabled(t *testing.T) {
	home := t.TempDir()
	writeCavemanRegistry(t, home, map[string]any{"scope": "user", "installPath": "/missing"})
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"enabledPlugins":{"caveman@caveman":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := inspectCavemanHooks(home, home, "")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Disabled || result.Healthy || len(result.Missing) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

// The repair reinstall is forced: unforced, the installer skips `claude
// plugin install` when `claude plugin list` mentions caveman at all.
func TestCavemanInstallArgvForce(t *testing.T) {
	for _, backend := range []string{"claude", "copilot", "gemini"} {
		if argv := cavemanInstallArgvForce(backend, "full", "hive-scanner", true); !slices.Contains(argv, "--force") {
			t.Errorf("%s: forced argv lacks --force: %v", backend, argv)
		}
		if argv := cavemanInstallArgv(backend, "full", "hive-scanner"); slices.Contains(argv, "--force") {
			t.Errorf("%s: normal install must not force: %v", backend, argv)
		}
	}
	for _, backend := range []string{"goose", "codex", "aider"} {
		if argv := cavemanInstallArgvForce(backend, "full", "", true); slices.Contains(argv, "--force") {
			t.Errorf("%s: skills add does not take --force: %v", backend, argv)
		}
	}
}
