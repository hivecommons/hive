package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// withSharedAgentHome points the interactive-home machinery at a temp dir for
// the duration of one test, mirroring the inferenceHomePrefixOverride seam.
func withSharedAgentHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := sharedAgentHome
	sharedAgentHome = dir
	t.Cleanup(func() { sharedAgentHome = old })
	return dir
}

func interactiveHomeTestManager(t *testing.T) *Manager {
	t.Helper()
	return NewManager(map[string]config.AgentConfig{
		"scanner": {Backend: "claude", Model: "sonnet"},
	}, discardLogger(), ProjectContext{})
}

const signedInClaudeSession = `{"oauthAccount":{"accountUuid":"u-1","emailAddress":"op@example.com"},"hasCompletedOnboarding":true}`
const skeletonClaudeSession = `{"hasCompletedOnboarding":true}`

func writeSession(t *testing.T, home, content string) string {
	t.Helper()
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	path := claudeSessionFile(home)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// --- AgentHome routing -------------------------------------------------------

func TestAgentHome_PerUIDInteractive_IsPerAgent(t *testing.T) {
	shared := withSharedAgentHome(t)
	got := AgentHome("scanner", 1001, "claude")
	want := filepath.Join(shared, "agents", "scanner")
	if got != want {
		t.Errorf("AgentHome = %q, want %q", got, want)
	}
}

func TestAgentHome_EscapeHatch_RestoresSharedHome(t *testing.T) {
	shared := withSharedAgentHome(t)
	t.Setenv("HIVE_SHARED_AGENT_HOME", "1")
	if got := AgentHome("scanner", 1001, "claude"); got != shared {
		t.Errorf("AgentHome with HIVE_SHARED_AGENT_HOME=1 = %q, want %q", got, shared)
	}
}

func TestAgentHome_Inference_KeepsInferenceHome(t *testing.T) {
	withSharedAgentHome(t)
	got := AgentHome("thinker", 1002, "litellm")
	if got != inferenceHomePath("thinker") {
		t.Errorf("inference AgentHome = %q, want %q", got, inferenceHomePath("thinker"))
	}
}

func TestAgentHome_NoUID_UsesProcessHome(t *testing.T) {
	withSharedAgentHome(t)
	t.Setenv("HOME", "/home/hive-test")
	if got := AgentHome("scanner", 0, "claude"); got != "/home/hive-test" {
		t.Errorf("uid 0 AgentHome = %q, want /home/hive-test", got)
	}
}

// --- provisioning ------------------------------------------------------------

func TestSetupInteractiveHome_CreatesHomeAndBridges(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}

	m.setupInteractiveHome(ap, "claude")

	home := interactiveHomePath("scanner")
	if info, err := os.Stat(home); err != nil || !info.IsDir() {
		t.Fatalf("home not created: %v", err)
	}
	for _, name := range append(append([]string{}, interactiveHomeBridgeDirs...), interactiveHomeBridgeFiles...) {
		link := filepath.Join(home, name)
		target, err := os.Readlink(link)
		if err != nil {
			t.Errorf("bridge %s: %v", name, err)
			continue
		}
		if want := filepath.Join(shared, name); target != want {
			t.Errorf("bridge %s -> %q, want %q", name, target, want)
		}
	}
	// .claude.json must NOT be bridged — it is the contended per-agent file.
	if _, err := os.Lstat(filepath.Join(home, ".claude.json")); !os.IsNotExist(err) {
		t.Errorf(".claude.json should not exist without a signed-in source (err=%v)", err)
	}
	// .bash_history must NOT be bridged.
	if _, err := os.Lstat(filepath.Join(home, ".bash_history")); !os.IsNotExist(err) {
		t.Errorf(".bash_history should not be bridged (err=%v)", err)
	}
	// .gitconfig must NOT be bridged; any file there is per-agent state.
	if _, err := os.Lstat(filepath.Join(home, ".gitconfig")); !os.IsNotExist(err) {
		t.Errorf(".gitconfig should not be bridged without a shared seed (err=%v)", err)
	}
	// .local must be a REAL per-agent directory (#6238), not a bridge.
	if info, err := os.Lstat(filepath.Join(home, ".local")); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Errorf(".local should be a real per-agent dir: info=%v err=%v", info, err)
	}
	// .copilot must be a REAL per-agent directory (hivecommons/hive#9444), not
	// a whole-directory bridge — sharing it wholesale shared session-state.
	copilotDir := filepath.Join(home, ".copilot")
	if info, err := os.Lstat(copilotDir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Errorf(".copilot should be a real per-agent dir: info=%v err=%v", info, err)
	}
	// Only config.json inside it stays bridged to the shared token map.
	configLink := filepath.Join(copilotDir, copilotConfigFileName)
	target, err := os.Readlink(configLink)
	if err != nil {
		t.Fatalf("copilot config.json bridge missing: %v", err)
	}
	if want := filepath.Join(shared, ".copilot", copilotConfigFileName); target != want {
		t.Errorf("copilot config.json bridge -> %q, want %q", target, want)
	}
}

// --- per-agent XDG data/state (#6238) ------------------------------------------

func xdgPairs(t *testing.T, m *Manager, ap *AgentProcess) (data, state string) {
	t.Helper()
	for _, p := range m.agentEnvPairs(ap) {
		switch p.Key {
		case "XDG_DATA_HOME":
			data = p.Value
		case "XDG_STATE_HOME":
			state = p.Value
		}
	}
	return data, state
}

func TestAgentEnvPairs_XDGStateHome_IsPerAgent(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := NewManager(map[string]config.AgentConfig{
		"scanner":  {Backend: "claude", Model: "sonnet"},
		"reviewer": {Backend: "goose", Model: "sonnet"},
	}, discardLogger(), ProjectContext{})

	a := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude", Model: "sonnet"}}
	b := &AgentProcess{Name: "reviewer", UID: 1002, Config: config.AgentConfig{Backend: "goose", Model: "sonnet"}}

	dataA, stateA := xdgPairs(t, m, a)
	dataB, stateB := xdgPairs(t, m, b)
	if stateA == "" || stateB == "" || dataA == "" || dataB == "" {
		t.Fatalf("XDG vars missing: a=(%q,%q) b=(%q,%q)", dataA, stateA, dataB, stateB)
	}
	if stateA == stateB {
		t.Fatalf("two launched agents share XDG_STATE_HOME %q", stateA)
	}
	if dataA == dataB {
		t.Fatalf("two launched agents share XDG_DATA_HOME %q", dataA)
	}
	// Each resolves under ITS OWN per-agent home, never under the shared tree.
	if want := filepath.Join(interactiveHomePath("scanner"), ".local", "state"); stateA != want {
		t.Errorf("scanner XDG_STATE_HOME = %q, want %q", stateA, want)
	}
	if want := filepath.Join(interactiveHomePath("reviewer"), ".local", "share"); dataB != want {
		t.Errorf("reviewer XDG_DATA_HOME = %q, want %q", dataB, want)
	}
	sharedLocal := filepath.Join(shared, ".local") + string(filepath.Separator)
	for _, v := range []string{dataA, stateA, dataB, stateB} {
		if strings.HasPrefix(v, sharedLocal) {
			t.Errorf("%q resolves under the shared .local tree", v)
		}
	}
}

func TestAgentEnvPairs_XDG_NotExportedUnderSharedHome(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)

	// No UID: the process HOME is shared, so nothing is exported.
	if data, state := xdgPairs(t, m, &AgentProcess{Name: "scanner", Config: config.AgentConfig{Backend: "claude"}}); data != "" || state != "" {
		t.Errorf("uid-less agent exported XDG vars: %q %q", data, state)
	}
	// Escape hatch: legacy shared layout must stay whole.
	t.Setenv("HIVE_SHARED_AGENT_HOME", "1")
	if data, state := xdgPairs(t, m, &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}); data != "" || state != "" {
		t.Errorf("escape hatch exported XDG vars: %q %q", data, state)
	}
}

func TestSetupAgentXDGDirs_RetiresLegacyBridgeAndSharesOnlyNamedEntries(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	home := interactiveHomePath("scanner")

	// A pre-#6238 home: .local is a symlink bridge into the shared tree, and
	// the shared tree already holds state that must NOT be touched.
	if err := os.MkdirAll(filepath.Join(shared, ".local", "share", "goose", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(shared, ".local"), filepath.Join(home, ".local")); err != nil {
		t.Fatal(err)
	}

	m.setupInteractiveHome(ap, "claude")

	local := filepath.Join(home, ".local")
	if info, err := os.Lstat(local); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Fatalf("legacy .local bridge not retired: info=%v err=%v", info, err)
	}
	for _, dir := range []string{
		agentXDGDataHome(home),
		agentXDGStateHome(home),
		filepath.Join(agentXDGStateHome(home), gooseLogsStateRel),
	} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			t.Errorf("per-agent XDG dir %s missing: info=%v err=%v", dir, info, err)
		}
	}
	// Per-agent data is per-agent: goose sessions under the shared tree are
	// NOT visible through the agent's XDG_DATA_HOME, and untouched in place.
	if _, err := os.Stat(filepath.Join(agentXDGDataHome(home), "goose", "sessions")); !os.IsNotExist(err) {
		t.Errorf("shared goose sessions leaked into per-agent data home (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(shared, ".local", "share", "goose", "sessions")); err != nil {
		t.Errorf("shared goose sessions were disturbed: %v", err)
	}
	// Only the login file is bridged; the opencode dir itself is per agent so
	// opencode.db and log/ are never shared across UIDs (#21372).
	ocDir := filepath.Join(agentXDGDataHome(home), "opencode")
	if info, err := os.Lstat(ocDir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Fatalf("opencode dir must be a real per-agent dir: info=%v err=%v", info, err)
	}
	link := filepath.Join(ocDir, "auth.json")
	wantTarget := filepath.Join(shared, ".local", "share", "opencode", "auth.json")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("opencode credential bridge missing: %v", err)
	}
	if target != wantTarget {
		t.Errorf("opencode bridge -> %q, want %q", target, wantTarget)
	}
	info, serr := os.Stat(filepath.Dir(wantTarget))
	if serr != nil || !info.IsDir() {
		t.Fatalf("shared opencode dir missing: info=%v err=%v", info, serr)
	}
	if perm := info.Mode(); perm&0o070 != 0o070 || perm&os.ModeSetgid == 0 {
		t.Errorf("shared opencode dir mode = %v, want group-rwx + setgid", perm)
	}
	if err := os.WriteFile(filepath.Join(ocDir, "opencode.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(shared, ".local", "share", "opencode", "opencode.db")); !os.IsNotExist(err) {
		t.Errorf("opencode state leaked into the shared dir (err=%v)", err)
	}

	// Idempotent: a second provisioning keeps the real dir and the bridge.
	m.setupInteractiveHome(ap, "claude")
	if info, err := os.Lstat(local); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Errorf(".local regressed to a bridge on re-provision: info=%v err=%v", info, err)
	}
	if target, err := os.Readlink(link); err != nil || target != wantTarget {
		t.Errorf("opencode bridge not stable: target=%q err=%v", target, err)
	}
}

// TestSetupCopilotHome_RetiresLegacyBridgeAndIsolatesSessionState is the
// regression test for hivecommons/hive#9444: a pre-fix hive left .copilot as
// a whole-directory symlink into the shared tree, so one agent's
// session-state directories were visible — and mtime-comparable — through
// every OTHER agent's own .copilot/session-state. Re-provisioning must retire
// that bridge, keep the shared config.json (token map) reachable, and never
// surface another agent's session dirs through this agent's home.
func TestSetupCopilotHome_RetiresLegacyBridgeAndIsolatesSessionState(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	home := interactiveHomePath("scanner")

	// A pre-#9444 home: .copilot is a whole-directory symlink bridge, and the
	// shared tree already holds another agent's session-state (sec-check).
	if err := os.MkdirAll(filepath.Join(shared, ".copilot", "session-state", "other-agent-session"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, ".copilot", copilotConfigFileName), []byte(`{"copilotTokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(shared, ".copilot"), filepath.Join(home, ".copilot")); err != nil {
		t.Fatal(err)
	}

	m.setupInteractiveHome(ap, "claude")

	copilotDir := filepath.Join(home, ".copilot")
	if info, err := os.Lstat(copilotDir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Fatalf("legacy .copilot bridge not retired: info=%v err=%v", info, err)
	}
	// Another agent's session-state is NOT visible through this agent's home.
	if _, err := os.Stat(filepath.Join(copilotDir, "session-state", "other-agent-session")); !os.IsNotExist(err) {
		t.Errorf("another agent's session-state leaked into per-agent .copilot (err=%v)", err)
	}
	// The shared session-state directory itself is untouched.
	if _, err := os.Stat(filepath.Join(shared, ".copilot", "session-state", "other-agent-session")); err != nil {
		t.Errorf("shared session-state was disturbed: %v", err)
	}
	// config.json still bridges to the shared token map.
	link := filepath.Join(copilotDir, copilotConfigFileName)
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("copilot config.json bridge missing: %v", err)
	}
	if want := filepath.Join(shared, ".copilot", copilotConfigFileName); target != want {
		t.Errorf("copilot config.json bridge -> %q, want %q", target, want)
	}

	// Idempotent: a second provisioning keeps the real dir and the bridge.
	m.setupInteractiveHome(ap, "claude")
	if info, err := os.Lstat(copilotDir); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Errorf(".copilot regressed to a bridge on re-provision: info=%v err=%v", info, err)
	}
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(shared, ".copilot", copilotConfigFileName) {
		t.Errorf("copilot config.json bridge not stable: target=%q err=%v", target, err)
	}
}

// --- per-agent CLI homes: .claude / .gemini / .bob (hivecommons/hive#17031) --

// Regression for hivecommons/hive#17031: ~/.claude, ~/.gemini and ~/.bob were
// whole-directory bridges to the shared home, so Claude Code's auto-memory
// (projects/<cwd>/memory/MEMORY.md), its transcripts and todos — and Gemini's
// GEMINI.md and bob's chat recordings — were ONE physical tree for every
// agent. Each must now be a real per-agent directory with only the login /
// settings entries bridged.
func TestSetupInteractiveHome_CLIHomesArePerAgentWithCredentialBridges(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	// Directory-shaped bridges only link when the shared target exists.
	for _, d := range []string{
		filepath.Join(shared, ".gemini", "antigravity-cli"),
		filepath.Join(shared, ".bob", "settings"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	m.setupInteractiveHome(ap, "claude")

	home := interactiveHomePath("scanner")
	for _, spec := range perAgentCLIHomes {
		dir := filepath.Join(home, spec.dir)
		if info, err := os.Lstat(dir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			t.Errorf("%s should be a real per-agent dir: info=%v err=%v", spec.dir, info, err)
			continue
		}
		for _, name := range spec.bridges {
			link := filepath.Join(dir, name)
			target, err := os.Readlink(link)
			if err != nil {
				t.Errorf("%s/%s bridge missing: %v", spec.dir, name, err)
				continue
			}
			if want := filepath.Join(shared, spec.dir, name); target != want {
				t.Errorf("%s/%s -> %q, want %q", spec.dir, name, target, want)
			}
		}
	}
	// A memory write through the per-agent home lands in the per-agent tree,
	// not the shared one.
	mem := filepath.Join(home, ".claude", "projects", "-data-agents-scanner", "memory")
	if err := os.MkdirAll(mem, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mem, "MEMORY.md"), []byte("# notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(shared, ".claude", "projects")); !os.IsNotExist(err) {
		t.Errorf("per-agent claude projects leaked into shared home (err=%v)", err)
	}
	// Nothing else inside .claude is bridged — todos/history stay per agent.
	for _, name := range []string{"projects", "todos", "history.jsonl"} {
		if info, err := os.Lstat(filepath.Join(home, ".claude", name)); err == nil && info.Mode()&os.ModeSymlink != 0 {
			t.Errorf(".claude/%s must not be a bridge", name)
		}
	}
}

func TestSetupPerAgentCLIHomes_RetiresLegacyBridgeAndKeepsSharedMemory(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	home := interactiveHomePath("scanner")

	// Pre-#17031 layout: ~/.claude is a whole-directory bridge and the shared
	// tree already holds another agent's MEMORY.md plus the login.
	sharedMem := filepath.Join(shared, ".claude", "projects", "-data-agents-coder", "memory")
	if err := os.MkdirAll(sharedMem, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedMem, "MEMORY.md"), []byte("# stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, ".claude", ".credentials.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{".claude", ".gemini", ".bob"} {
		if err := os.Symlink(filepath.Join(shared, d), filepath.Join(home, d)); err != nil {
			t.Fatal(err)
		}
	}

	m.setupInteractiveHome(ap, "claude")

	for _, d := range []string{".claude", ".gemini", ".bob"} {
		if info, err := os.Lstat(filepath.Join(home, d)); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			t.Errorf("legacy %s bridge not retired: info=%v err=%v", d, info, err)
		}
	}
	// The other agent's memory is NOT visible through this agent's home...
	if _, err := os.Stat(filepath.Join(home, ".claude", "projects", "-data-agents-coder")); !os.IsNotExist(err) {
		t.Errorf("shared memory leaked into per-agent .claude (err=%v)", err)
	}
	// ...but the shared store is left in place (operator data, see #17033).
	if _, err := os.Stat(filepath.Join(sharedMem, "MEMORY.md")); err != nil {
		t.Errorf("shared MEMORY.md was disturbed: %v", err)
	}
	// Login still reaches the shared credential.
	if target, err := os.Readlink(filepath.Join(home, ".claude", ".credentials.json")); err != nil || target != filepath.Join(shared, ".claude", ".credentials.json") {
		t.Errorf(".credentials.json bridge: target=%q err=%v", target, err)
	}
	// Directory-shaped bridges whose shared target is absent are deferred, not
	// left dangling (a dangling dir symlink breaks the CLI's mkdir -p).
	if _, err := os.Lstat(filepath.Join(home, ".bob", "settings")); !os.IsNotExist(err) {
		t.Errorf(".bob/settings should not be a dangling bridge (err=%v)", err)
	}
	// Idempotent.
	m.setupInteractiveHome(ap, "claude")
	if info, err := os.Lstat(filepath.Join(home, ".claude")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Errorf(".claude regressed to a bridge on re-provision: info=%v err=%v", info, err)
	}
}

func TestSetupPerAgentCLIHomes_KeepsExistingRealDir(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	home := interactiveHomePath("scanner")
	live := filepath.Join(home, ".claude", "projects", "-data-agents-scanner", "memory", "MEMORY.md")
	if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte("# mine"), 0o644); err != nil {
		t.Fatal(err)
	}

	m.setupInteractiveHome(ap, "claude")

	if got, err := os.ReadFile(live); err != nil || string(got) != "# mine" {
		t.Errorf("live per-agent memory disturbed: %q err=%v", got, err)
	}
}

func TestSetupAgentXDGDirs_KeepsExistingRealLocal(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	home := interactiveHomePath("scanner")

	marker := filepath.Join(agentXDGStateHome(home), "muse", "keep-me")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	m.setupInteractiveHome(ap, "claude")

	if _, err := os.Stat(marker); err != nil {
		t.Errorf("live per-agent state lost: %v", err)
	}
}

func TestSetupInteractiveHome_IdempotentAndRepairsStaleLink(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}

	m.setupInteractiveHome(ap, "claude")
	home := interactiveHomePath("scanner")

	// Sabotage one bridge with a wrong target, then re-provision.
	stale := filepath.Join(home, ".config")
	if err := os.Remove(stale); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/somewhere/else", stale); err != nil {
		t.Fatal(err)
	}
	m.setupInteractiveHome(ap, "claude")
	target, err := os.Readlink(stale)
	if err != nil || target != filepath.Join(shared, ".config") {
		t.Errorf("stale bridge not repaired: target=%q err=%v", target, err)
	}
}

func TestSetupInteractiveHome_NeverClobbersRealDir(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}

	home := interactiveHomePath("scanner")
	realDir := filepath.Join(home, ".config")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(realDir, "keep-me")
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	m.setupInteractiveHome(ap, "claude")

	info, err := os.Lstat(realDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Fatalf("real .config dir was clobbered: %v %v", info, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("marker lost: %v", err)
	}
}

func TestSetupInteractiveHome_SkipsInferenceUIDZeroAndEscapeHatch(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)

	m.setupInteractiveHome(&AgentProcess{Name: "a", UID: 0}, "claude")
	m.setupInteractiveHome(&AgentProcess{Name: "b", UID: 1001}, "litellm")
	if _, err := os.Stat(interactiveHomeRoot()); !os.IsNotExist(err) {
		t.Fatalf("root should not exist after skipped provisioning (err=%v)", err)
	}

	t.Setenv("HIVE_SHARED_AGENT_HOME", "1")
	m.setupInteractiveHome(&AgentProcess{Name: "c", UID: 1001}, "claude")
	if _, err := os.Stat(interactiveHomeRoot()); !os.IsNotExist(err) {
		t.Fatalf("escape hatch should skip provisioning (err=%v)", err)
	}
}

// --- claude session seeding ---------------------------------------------------

func TestSeedClaudeSession_AdoptsSignedInLegacyShared(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	writeSession(t, shared, signedInClaudeSession)

	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	m.setupInteractiveHome(ap, "claude")

	target := claudeSessionFile(interactiveHomePath("scanner"))
	if got := inspectClaudeSession(target).State; got != claudeSessionSignedIn {
		t.Errorf("seeded session state = %v, want signed-in", got)
	}
}

func TestSeedClaudeSession_AdoptsSignedInSibling(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	// Legacy shared file is a skeleton (post-#4596 damage); a sibling holds
	// the good session.
	writeSession(t, sharedAgentHome, skeletonClaudeSession)
	writeSession(t, interactiveHomePath("guide"), signedInClaudeSession)

	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	m.setupInteractiveHome(ap, "claude")

	target := claudeSessionFile(interactiveHomePath("scanner"))
	if got := inspectClaudeSession(target).State; got != claudeSessionSignedIn {
		t.Errorf("seeded-from-sibling state = %v, want signed-in", got)
	}
}

func TestSeedClaudeSession_NeverOverwritesSignedInTarget(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	own := `{"oauthAccount":{"accountUuid":"mine","emailAddress":"me@example.com"}}`
	writeSession(t, interactiveHomePath("scanner"), own)
	writeSession(t, shared, signedInClaudeSession)

	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	m.setupInteractiveHome(ap, "claude")

	// The onboarding seed may ADD keys (seedClaudeOnboardingForAgent), so the
	// guarantee asserted is the identity, not the bytes: the agent's own
	// oauthAccount must survive, never replaced by the shared source's.
	data, err := os.ReadFile(claudeSessionFile(interactiveHomePath("scanner")))
	if err != nil {
		t.Fatal(err)
	}
	assertOwnClaudeIdentityKept(t, data, own)
}

// assertOwnClaudeIdentityKept fails unless data carries exactly own's
// oauthAccount value.
func assertOwnClaudeIdentityKept(t *testing.T, data []byte, own string) {
	t.Helper()
	var got, want map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("per-agent session unparseable after setup: %v (%q)", err, data)
	}
	if err := json.Unmarshal([]byte(own), &want); err != nil {
		t.Fatal(err)
	}
	if string(got[claudeOAuthAccountKey]) != string(want[claudeOAuthAccountKey]) {
		t.Errorf("signed-in per-agent session identity was overwritten: got %s, want %s",
			got[claudeOAuthAccountKey], want[claudeOAuthAccountKey])
	}
}

func TestSeedClaudeSession_OverwritesSkeletonTarget(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	writeSession(t, interactiveHomePath("scanner"), skeletonClaudeSession)
	writeSession(t, shared, signedInClaudeSession)

	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	m.setupInteractiveHome(ap, "claude")

	target := claudeSessionFile(interactiveHomePath("scanner"))
	if got := inspectClaudeSession(target).State; got != claudeSessionSignedIn {
		t.Errorf("skeleton target not re-seeded: state = %v", got)
	}
}

func TestSeedClaudeSession_NoSource_NoSeed(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)

	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	m.setupInteractiveHome(ap, "claude")

	target := claudeSessionFile(interactiveHomePath("scanner"))
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Errorf("no signed-in source anywhere: no session must be fabricated (err=%v)", err)
	}
}

func TestSeedClaudeSession_SkipsUnparseableLegacyUsesSibling(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	writeSession(t, shared, "{not json")
	writeSession(t, interactiveHomePath("guide"), signedInClaudeSession)

	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	m.setupInteractiveHome(ap, "claude")

	target := claudeSessionFile(interactiveHomePath("scanner"))
	if got := inspectClaudeSession(target).State; got != claudeSessionSignedIn {
		t.Errorf("unparseable legacy should fall through to sibling: state = %v", got)
	}
}

// --- orphaned tmp sweep --------------------------------------------------------

func TestSweepOrphanedClaudeTmp(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)

	for i := 0; i < 5; i++ {
		name := fmt.Sprintf(".claude.json.tmp.%d.abc", 1000+i)
		if err := os.WriteFile(filepath.Join(shared, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(shared, ".claude.json")
	if err := os.WriteFile(keep, []byte(signedInClaudeSession), 0o600); err != nil {
		t.Fatal(err)
	}

	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "claude"}}
	m.setupInteractiveHome(ap, "claude")

	entries, err := os.ReadDir(shared)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if len(e.Name()) > len(".claude.json.tmp.") && e.Name()[:len(".claude.json.tmp.")] == ".claude.json.tmp." {
			t.Errorf("orphaned tmp file survived sweep: %s", e.Name())
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("real .claude.json must survive the sweep: %v", err)
	}
}

func TestSetupInteractiveHome_PrecreatesOpencodeLogDir(t *testing.T) {
	withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "opencode"}}

	m.setupInteractiveHome(ap, "opencode")

	logDir := filepath.Join(agentXDGDataHome(interactiveHomePath("scanner")), opencodeLogDataRel)
	if info, err := os.Stat(logDir); err != nil || !info.IsDir() {
		t.Fatalf("opencode log dir not pre-created at %s: %v", logDir, err)
	}
}

// An agent home created before the auth.json-only layout has a real .local
// but a whole-directory opencode symlink into the shared tree. Provisioning
// must replace it with a per-agent dir bridging only auth.json, without
// touching the shared data (#22032).
func TestSetupAgentXDGDirs_MigratesLegacyOpencodeDirBridge(t *testing.T) {
	shared := withSharedAgentHome(t)
	m := interactiveHomeTestManager(t)
	ap := &AgentProcess{Name: "scanner", UID: 1001, Config: config.AgentConfig{Backend: "opencode"}}
	home := interactiveHomePath("scanner")

	sharedOC := filepath.Join(shared, ".local", "share", "opencode")
	if err := os.MkdirAll(sharedOC, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"auth.json", "opencode.db"} {
		if err := os.WriteFile(filepath.Join(sharedOC, f), []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dataHome := agentXDGDataHome(home)
	if err := os.MkdirAll(dataHome, 0o755); err != nil {
		t.Fatal(err)
	}
	ocDir := filepath.Join(dataHome, "opencode")
	if err := os.Symlink(sharedOC, ocDir); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		m.setupInteractiveHome(ap, "opencode")

		if info, err := os.Lstat(ocDir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			t.Fatalf("pass %d: legacy opencode bridge not migrated: info=%v err=%v", i, info, err)
		}
		if target, err := os.Readlink(filepath.Join(ocDir, "auth.json")); err != nil || target != filepath.Join(sharedOC, "auth.json") {
			t.Errorf("pass %d: auth.json bridge = %q (err=%v), want %q", i, target, err, filepath.Join(sharedOC, "auth.json"))
		}
		if _, err := os.Lstat(filepath.Join(ocDir, "opencode.db")); !os.IsNotExist(err) {
			t.Errorf("pass %d: shared opencode.db still visible in per-agent dir (err=%v)", i, err)
		}
		if info, err := os.Stat(filepath.Join(ocDir, "log")); err != nil || !info.IsDir() {
			t.Errorf("pass %d: per-agent opencode log dir missing: %v", i, err)
		}
		for _, f := range []string{"auth.json", "opencode.db"} {
			if _, err := os.Stat(filepath.Join(sharedOC, f)); err != nil {
				t.Errorf("pass %d: shared %s was disturbed: %v", i, f, err)
			}
		}
	}
}
