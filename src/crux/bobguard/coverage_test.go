package bobguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSettingsHelpersTolerateOddShapes(t *testing.T) {
	merged := MergeDeniedCommands(nil, []string{"sudo"})
	if merged == nil {
		t.Fatal("nil settings must yield a map")
	}
	odd := map[string]any{"approval": map[string]any{"allowedExecutors": []any{
		"junk",
		map[string]any{"toolId": "other", "deniedCommands": []any{"keep"}},
		map[string]any{"toolId": executeCommandTool, "deniedCommands": []any{"old", 7}},
	}}}
	out := MergeDeniedCommands(odd, []string{"sudo"})
	raw := strings.Join(deniedOf(out), ",")
	if !strings.Contains(raw, "old") || !strings.Contains(raw, "sudo") {
		t.Errorf("denied commands = %q, want old and sudo", raw)
	}

	hooked := map[string]any{"hooks": map[string]any{preToolUseEvent: []any{
		"junk",
		map[string]any{"hooks": []any{map[string]any{"command": "echo user"}}},
		map[string]any{"hooks": "bad"},
	}}}
	got := WithGuardHook(hooked, HookCommand("/bin/"+GuardBinaryName, []string{"sudo"}))
	if !hasGuardHook(got) {
		t.Error("guard hook missing after WithGuardHook")
	}
	if WithGuardHook(nil, "x") == nil {
		t.Error("nil settings must yield a map")
	}
	if isGuardHook("not a map") {
		t.Error("a non-map hook is not the guard")
	}
}

func deniedOf(settings map[string]any) []string {
	var out []string
	approval, _ := settings["approval"].(map[string]any)
	execs, _ := approval["allowedExecutors"].([]any)
	for _, e := range execs {
		m, ok := e.(map[string]any)
		if !ok || m["toolId"] != executeCommandTool {
			continue
		}
		list, _ := m["deniedCommands"].([]string)
		out = append(out, list...)
	}
	return out
}

func TestInstallWorkspaceRefusesUnreadableAndUnwritableTargets(t *testing.T) {
	bin := fakeGuardBinary(t)
	dirTarget := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dirTarget, ".bob", "settings.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallWorkspace(dirTarget, bin, []string{"sudo"}); err == nil {
		t.Error("a settings path that is a directory must fail")
	}
	file := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InstallWorkspace(file, bin, []string{"sudo"}); err == nil {
		t.Error("a workspace that is a file must fail")
	}
}
