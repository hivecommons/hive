package bobguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeGuardBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), GuardBinaryName)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func readSettings(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".bob", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestInstallWorkspaceWritesDenyListAndHook(t *testing.T) {
	dir, bin := t.TempDir(), fakeGuardBinary(t)
	if err := InstallWorkspace(dir, bin, []string{"sudo", "rm -rf"}); err != nil {
		t.Fatal(err)
	}
	s := readSettings(t, dir)

	executors := s["approval"].(map[string]any)["allowedExecutors"].([]any)
	entry := executors[0].(map[string]any)
	if entry["toolId"] != "execute_command" {
		t.Fatalf("toolId = %v", entry["toolId"])
	}
	if got := entry["deniedCommands"].([]any); len(got) != 2 || got[0] != "sudo" || got[1] != "rm -rf" {
		t.Fatalf("deniedCommands = %v", got)
	}

	groups := s["hooks"].(map[string]any)["PreToolUse"].([]any)
	if len(groups) != 1 {
		t.Fatalf("PreToolUse groups = %d", len(groups))
	}
	hook := groups[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
	cmd := hook["command"].(string)
	if hook["type"] != "command" || !strings.HasSuffix(cmd, "|| exit 2") {
		t.Fatalf("hook = %v; must fail closed with || exit 2", hook)
	}
	if !strings.Contains(cmd, "'"+bin+"' check --deny 'sudo' --deny 'rm -rf'") {
		t.Fatalf("hook command = %q", cmd)
	}
}

func TestInstallWorkspaceIsIdempotentAndKeepsOtherSettings(t *testing.T) {
	dir, bin := t.TempDir(), fakeGuardBinary(t)
	target := filepath.Join(dir, ".bob", "settings.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{"telemetry":{"enabled":false},"hooks":{"PreToolUse":[{"matcher":"^write_file$","hooks":[{"type":"command","command":"sh mine.sh"}]}]}}`
	if err := os.WriteFile(target, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rules := range [][]string{{"sudo", "rm"}, {"sudo"}} {
		if err := InstallWorkspace(dir, bin, rules); err != nil {
			t.Fatal(err)
		}
	}
	s := readSettings(t, dir)
	if s["telemetry"].(map[string]any)["enabled"] != false {
		t.Error("unrelated setting was lost")
	}
	groups := s["hooks"].(map[string]any)["PreToolUse"].([]any)
	if len(groups) != 2 {
		t.Fatalf("PreToolUse groups = %d, want the user's plus one Hive hook", len(groups))
	}
	entry := s["approval"].(map[string]any)["allowedExecutors"].([]any)[0].(map[string]any)
	if got := entry["deniedCommands"].([]any); len(got) != 1 || got[0] != "sudo" {
		t.Fatalf("deniedCommands = %v; a rule removed from the config must not linger", got)
	}
}

func TestInstallWorkspaceFailsClosed(t *testing.T) {
	bin := fakeGuardBinary(t)
	bad := t.TempDir()
	if err := os.MkdirAll(filepath.Join(bad, ".bob"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, ".bob", "settings.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func() error{
		"relative binary": func() error { return InstallWorkspace(t.TempDir(), GuardBinaryName, []string{"sudo"}) },
		"missing binary": func() error {
			return InstallWorkspace(t.TempDir(), filepath.Join(t.TempDir(), GuardBinaryName), []string{"sudo"})
		},
		"wrong binary name": func() error { return InstallWorkspace(t.TempDir(), os.Args[0], []string{"sudo"}) },
		"no rules":          func() error { return InstallWorkspace(t.TempDir(), bin, nil) },
		"corrupt settings":  func() error { return InstallWorkspace(bad, bin, []string{"sudo"}) },
	}
	for name, fn := range cases {
		if err := fn(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	data, _ := os.ReadFile(filepath.Join(bad, ".bob", "settings.json"))
	if string(data) != "{not json" {
		t.Error("a corrupt settings file was overwritten")
	}
}

func TestDeniedForHonorsHostStateOptOut(t *testing.T) {
	t.Setenv(HostStateBypassEnv, "")
	got := DeniedFor([]string{"rm -rf", "sudo"})
	if len(got) != len(HostStateCommands)+1 || got[0] != "sudo" || got[len(got)-1] != "rm -rf" {
		t.Fatalf("DeniedFor = %v", got)
	}
	t.Setenv(HostStateBypassEnv, "1")
	if got := DeniedFor([]string{"rm -rf"}); len(got) != 1 || got[0] != "rm -rf" {
		t.Fatalf("with opt-out DeniedFor = %v", got)
	}
}

func TestHookCommandQuotesRules(t *testing.T) {
	cmd := HookCommand("/opt/hive-bob-guard", []string{"echo 'x'"})
	if !strings.Contains(cmd, `--deny 'echo '\''x'\'''`) {
		t.Fatalf("command = %q", cmd)
	}
}
