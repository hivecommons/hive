package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
)

// Tests for #24347: the caveman repair must leave a registration that is still
// healthy at the next launch, and a repair whose reinstall installed nothing
// must not be reported healthy.
//
// The launch tests run the launch's own caveman steps (installCavemanForLaunch,
// then checkCavemanForLaunch, then the condition clear launchInTmux does once
// the CLI is started) against a temp home, with the installer exec stubbed by
// fakeCavemanInstaller. The real probe and drop scripts run under node.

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

// writeCavemanEnabledSettings writes the hive-owned shared settings that
// enable caveman@caveman, which `claude plugin list` reports even when the
// agent's registry has no entry.
func writeCavemanEnabledSettings(t *testing.T, home string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"enabledPlugins":{"caveman@caveman":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func cavemanCacheDir(home, version string) string {
	return filepath.Join(home, ".claude", "plugins", "cache", "caveman", "caveman", version)
}

// fakeCavemanInstaller models the pinned installer (bin/install.js at
// 0d95a81, installClaude): unforced, it skips the plugin install when
// `claude plugin list` mentions caveman, which it does when the registry or
// the settings name caveman@caveman. Otherwise `claude plugin install`
// installs version into the plugin cache and registers it at user scope,
// unless registers is false (an install that fails to register).
type fakeCavemanInstaller struct {
	t         *testing.T
	home      string
	version   string
	registers bool
	calls     [][]string
}

func (f *fakeCavemanInstaller) run(cmd *exec.Cmd) ([]byte, error) {
	f.calls = append(f.calls, cmd.Args)
	if !slices.Contains(cmd.Args, "--force") && f.pluginListMentionsCaveman() {
		return []byte("caveman plugin already installed (use --force to reinstall)"), nil
	}
	if !f.registers {
		return []byte("claude plugin install failed"), nil
	}
	installPath := cavemanCacheDir(f.home, f.version)
	writeCavemanTracker(f.t, installPath)
	writeCavemanRegistry(f.t, f.home, map[string]any{"scope": "user", "version": f.version, "installPath": installPath})
	return []byte("installed: claude"), nil
}

func (f *fakeCavemanInstaller) pluginListMentionsCaveman() bool {
	for _, file := range []string{
		filepath.Join(f.home, ".claude", "plugins", "installed_plugins.json"),
		filepath.Join(f.home, ".claude", "settings.json"),
	} {
		if data, err := os.ReadFile(file); err == nil && strings.Contains(string(data), "caveman@caveman") {
			return true
		}
	}
	return false
}

// forced returns, for each installer call, whether it was the forced repair.
func (f *fakeCavemanInstaller) forced() []bool {
	out := make([]bool, len(f.calls))
	for i, args := range f.calls {
		out[i] = slices.Contains(args, "--force")
	}
	return out
}

// newCavemanLaunchManager returns a manager with one shared-UID claude agent
// whose home is a temp dir, a condition recorder and a fake installer.
func newCavemanLaunchManager(t *testing.T, mode string) (*Manager, *AgentProcess, *conditionRecorder, *fakeCavemanInstaller) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home) // shared-UID agents use the manager's HOME
	m := NewManager(map[string]config.AgentConfig{"scanner": {Backend: "claude", CavemanMode: mode}}, discardLogger(), ProjectContext{})
	m.workDir = t.TempDir()
	rec := &conditionRecorder{}
	m.SetConditionReporter(rec)
	m.mu.RLock()
	agent := m.agents["scanner"]
	m.mu.RUnlock()
	agent.UID = 0
	installer := &fakeCavemanInstaller{t: t, home: home, version: "4.2.0", registers: true}
	m.caveman.installExec = installer.run
	return m, agent, rec, installer
}

// runCavemanLaunch runs one launch's caveman steps as launchInTmux does.
func runCavemanLaunch(m *Manager, agent *AgentProcess) (cavemanVerdict, bool) {
	m.installCavemanForLaunch(agent, "claude", false)
	verdict, repaired := m.checkCavemanForLaunch(agent)
	if verdict == cavemanVerdictHealthy {
		// launchInTmux clears the condition once the fresh CLI is started.
		m.clearCondition(crux.ClassCavemanPluginMissing, agent.Name)
	}
	return verdict, repaired
}

// Issue test 1: two launches of one agent with a healthy user registration.
// The launch's install runs and leaves it alone; neither probe finds a
// missing hook, no repair runs and no condition is raised.
func TestCavemanLaunchKeepsHealthyRegistration(t *testing.T) {
	m, agent, rec, installer := newCavemanLaunchManager(t, "full")
	home := installer.home
	valid := cavemanCacheDir(home, "4.2.0")
	writeCavemanTracker(t, valid)
	writeCavemanEnabledSettings(t, home)
	registry := writeCavemanRegistry(t, home, map[string]any{"scope": "user", "version": "4.2.0", "installPath": valid})
	before, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	for launch := 1; launch <= 2; launch++ {
		verdict, repaired := runCavemanLaunch(m, agent)
		if verdict != cavemanVerdictHealthy || repaired {
			t.Fatalf("launch %d: verdict %v repaired %v, want healthy with no repair", launch, verdict, repaired)
		}
	}
	if got, want := installer.forced(), []bool{false, false}; !slices.Equal(got, want) {
		t.Fatalf("installer calls forced = %v, want %v (one normal install per launch); calls %v", got, want, installer.calls)
	}
	after, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("registry changed across launches:\n%s\n%s", before, after)
	}
	if obs := rec.observations(crux.ClassCavemanPluginMissing); len(obs) != 0 {
		t.Fatalf("healthy launches raised caveman_plugin_missing: %+v", obs)
	}
}

// Issue tests 2 and 3, and the #24347 recurrence: the registration points at
// an older version directory that is gone while the shared settings still
// enable caveman. The launch's unforced install skips; the probe reports the
// hook missing; the repair drops the entry and its forced reinstall registers
// the current version. The next launch is healthy, runs no repair and raises
// nothing.
func TestCavemanLaunchRepairOfStaleVersionStaysHealthy(t *testing.T) {
	m, agent, rec, installer := newCavemanLaunchManager(t, "full")
	home := installer.home
	stale := cavemanCacheDir(home, "4.1.0")
	writeCavemanTracker(t, cavemanCacheDir(home, "4.2.0"))
	writeCavemanEnabledSettings(t, home)
	writeCavemanRegistry(t, home, map[string]any{"scope": "user", "version": "4.1.0", "installPath": stale})

	verdict, repaired := runCavemanLaunch(m, agent)
	if verdict != cavemanVerdictHealthy || !repaired {
		t.Fatalf("launch 1: verdict %v repaired %v, want healthy after a repair", verdict, repaired)
	}
	if got, want := installer.forced(), []bool{false, true}; !slices.Equal(got, want) {
		t.Fatalf("launch 1: installer calls forced = %v, want %v; calls %v", got, want, installer.calls)
	}
	repairArgs := installer.calls[1]
	if !slices.Contains(repairArgs, "--minimal") || slices.Contains(repairArgs, "--all") {
		t.Fatalf("repair reinstall must force only the plugin install (--minimal, no --all): %v", repairArgs)
	}
	if obs := rec.observations(crux.ClassCavemanPluginMissing); len(obs) != 1 {
		t.Fatalf("launch 1: want the missing hook observed once, got %+v", obs)
	}
	if active := rec.active(crux.ClassCavemanPluginMissing); len(active) != 0 {
		t.Fatalf("launch 1: condition still raised after a healthy repair: %+v", active)
	}

	verdict, repaired = runCavemanLaunch(m, agent)
	if verdict != cavemanVerdictHealthy || repaired {
		t.Fatalf("launch 2: verdict %v repaired %v, want healthy with no repair", verdict, repaired)
	}
	if got, want := installer.forced(), []bool{false, true, false}; !slices.Equal(got, want) {
		t.Fatalf("launch 2: installer calls forced = %v, want %v", got, want)
	}
	if obs := rec.observations(crux.ClassCavemanPluginMissing); len(obs) != 1 {
		t.Fatalf("launch 2 raised caveman_plugin_missing again: %+v", obs)
	}
	result, err := inspectCavemanHooks(home, filepath.Join(m.workDir, agent.Name), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 1 || result.Entries[0].Version != "4.2.0" || !result.Entries[0].Exists {
		t.Fatalf("registry after relaunch = %+v, want the repaired 4.2.0 entry", result.Entries)
	}
}

// A repair whose reinstall registers nothing is not healthy: the condition
// stays raised with the unregistered text, and every later launch tries the
// forced reinstall again instead of leaving it there. Once an install
// registers the plugin, the launch clears the condition.
func TestCavemanLaunchUnregisteredIsRepairedEachLaunch(t *testing.T) {
	m, agent, rec, installer := newCavemanLaunchManager(t, "full")
	home := installer.home
	installer.registers = false
	writeCavemanEnabledSettings(t, home)
	writeCavemanRegistry(t, home, map[string]any{"scope": "user", "version": "4.1.0", "installPath": cavemanCacheDir(home, "4.1.0")})

	for launch := 1; launch <= 2; launch++ {
		verdict, repaired := runCavemanLaunch(m, agent)
		if verdict != cavemanVerdictUnregistered || !repaired {
			t.Fatalf("launch %d: verdict %v repaired %v, want unregistered after a repair", launch, verdict, repaired)
		}
		active := rec.active(crux.ClassCavemanPluginMissing)
		if len(active) == 0 || !strings.Contains(active[len(active)-1].Message, "not registered") {
			t.Fatalf("launch %d: want the unregistered condition raised, got %+v", launch, active)
		}
	}
	if got, want := installer.forced(), []bool{false, true, false, true}; !slices.Equal(got, want) {
		t.Fatalf("installer calls forced = %v, want %v (a forced reinstall every launch)", got, want)
	}

	installer.registers = true
	verdict, repaired := runCavemanLaunch(m, agent)
	if verdict != cavemanVerdictHealthy || !repaired {
		t.Fatalf("launch 3: verdict %v repaired %v, want healthy after a repair", verdict, repaired)
	}
	if active := rec.active(crux.ClassCavemanPluginMissing); len(active) != 0 {
		t.Fatalf("launch 3: condition still raised after the plugin registered: %+v", active)
	}
}

// An agent without caveman mode gets the drop only (#23846): no installer
// runs and the second probe, finding no registration, is healthy.
func TestCavemanLaunchWithoutModeDropsOnly(t *testing.T) {
	m, agent, _, installer := newCavemanLaunchManager(t, "")
	home := installer.home
	writeCavemanRegistry(t, home, map[string]any{"scope": "user", "version": "4.1.0", "installPath": cavemanCacheDir(home, "4.1.0")})

	verdict, repaired := runCavemanLaunch(m, agent)
	if verdict != cavemanVerdictHealthy || !repaired {
		t.Fatalf("verdict %v repaired %v, want healthy after the drop", verdict, repaired)
	}
	if len(installer.calls) != 0 {
		t.Fatalf("installer ran for an agent without caveman mode: %v", installer.calls)
	}
}

func TestCavemanProbeVerdict(t *testing.T) {
	missingHook := []string{"/x/src/hooks/caveman-mode-tracker.js"}
	cases := []struct {
		name          string
		result        cavemanHookProbeResult
		wantInstalled bool
		want          cavemanVerdict
	}{
		{"healthy", cavemanHookProbeResult{Healthy: true}, true, cavemanVerdictHealthy},
		{"missing", cavemanHookProbeResult{Missing: missingHook}, true, cavemanVerdictMissing},
		{"ambiguous", cavemanHookProbeResult{Missing: missingHook, Healthy: true}, true, cavemanVerdictAmbiguous},
		{"unregistered after install", cavemanHookProbeResult{}, true, cavemanVerdictUnregistered},
		{"disabled in settings", cavemanHookProbeResult{Disabled: true}, true, cavemanVerdictHealthy},
		{"not wanted, none registered", cavemanHookProbeResult{}, false, cavemanVerdictHealthy},
		{"not wanted, broken registration", cavemanHookProbeResult{Missing: missingHook}, false, cavemanVerdictMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cavemanProbeVerdict(tc.result, tc.wantInstalled); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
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

// The repair reinstall forces only the Claude Code plugin install: --force
// with --minimal, so the installer's init does not overwrite rule files.
// The normal install never forces.
func TestCavemanRepairArgv(t *testing.T) {
	argv := cavemanRepairArgv("hive-scanner")
	if len(argv) < 2 || argv[0] != "su-exec" || argv[1] != "hive-scanner" {
		t.Fatalf("repair must run as the agent user: %v", argv)
	}
	for _, want := range []string{cavemanInstallerRef, "claude", "--minimal", "--force"} {
		if !slices.Contains(argv, want) {
			t.Errorf("repair argv lacks %q: %v", want, argv)
		}
	}
	for _, unwanted := range []string{"--all", "--with-init"} {
		if slices.Contains(argv, unwanted) {
			t.Errorf("repair argv must not carry %q: %v", unwanted, argv)
		}
	}
	if argv := cavemanRepairArgv(""); argv[0] != "npx" {
		t.Errorf("shared-UID repair must invoke npx directly: %v", argv)
	}
	for _, backend := range []string{"claude", "copilot", "gemini", "goose", "codex", "aider"} {
		if argv := cavemanInstallArgv(backend, "full", "hive-scanner"); slices.Contains(argv, "--force") {
			t.Errorf("%s: normal install must not force: %v", backend, argv)
		}
	}
}
