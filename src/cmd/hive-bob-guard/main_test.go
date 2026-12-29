package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckExitCodes(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		payload string
		want    int
	}{
		{"allowed", []string{"check", "--deny", "sudo"}, `{"tool_name":"execute_command","tool_input":{"command":"ls"}}`, 0},
		{"denied", []string{"check", "--deny", "sudo"}, `{"tool_name":"execute_command","tool_input":{"command":"xargs sudo"}}`, 2},
		{"bad payload", []string{"check", "--deny", "sudo"}, `nope`, 2},
		{"bad flag", []string{"check", "--bogus"}, `{}`, 2},
		{"unknown subcommand", []string{"frobnicate"}, ``, 2},
		{"no subcommand", nil, ``, 2},
	}
	for _, c := range cases {
		var out, errb bytes.Buffer
		if got := run(c.args, strings.NewReader(c.payload), &out, &errb); got != c.want {
			t.Errorf("%s: exit %d, want %d (stderr %q)", c.name, got, c.want, errb.String())
		}
	}
}

// TestCheckDenyEnv pins the backend-neutral hook form: rules read from the
// environment at runtime, with no backend-specific protected paths.
func TestCheckDenyEnv(t *testing.T) {
	t.Setenv("HIVE_CMD_GUARD_DENY", "sudo, rm -rf")
	cases := []struct {
		name    string
		args    []string
		payload string
		want    int
	}{
		{"env rules denied", []string{"check", "--deny-env", "HIVE_CMD_GUARD_DENY"}, `{"tool_name":"Bash","tool_input":{"command":"bash -c 'sudo ls'"}}`, 2},
		{"env rules allowed", []string{"check", "--deny-env", "HIVE_CMD_GUARD_DENY"}, `{"tool_name":"Bash","tool_input":{"command":"git status"}}`, 0},
		{"empty env var", []string{"check", "--deny-env", "MISSING_VAR"}, `{"tool_name":"Bash","tool_input":{"command":"git status"}}`, 0},
		{"sensitive path still denied", []string{"check", "--deny-env", "MISSING_VAR"}, `{"tool_name":"Read","tool_input":{"file_path":"/data/secrets/key.pem"}}`, 2},
		{"flag and env combine", []string{"check", "--deny-env", "HIVE_CMD_GUARD_DENY", "--deny", "kubectl delete"}, `{"tool_name":"Bash","tool_input":{"command":"kubectl -n x delete pod y"}}`, 2},
	}
	for _, c := range cases {
		var out, errb bytes.Buffer
		if got := run(c.args, strings.NewReader(c.payload), &out, &errb); got != c.want {
			t.Errorf("%s: exit %d, want %d (stderr %q)", c.name, got, c.want, errb.String())
		}
	}
	// The neutral form applies no backend-specific protected paths: a write
	// to Bob's workspace settings is not its business.
	var out, errb bytes.Buffer
	payload := `{"tool_name":"Write","tool_input":{"path":".bob/settings.json","content":"{}"}}`
	if got := run([]string{"check", "--deny-env", "MISSING_VAR"}, strings.NewReader(payload), &out, &errb); got != 0 {
		t.Errorf("neutral form denied a Bob-protected path (stderr %q), want allowed", errb.String())
	}
}

func TestCheckDenyEnvPreservesCommasInRules(t *testing.T) {
	args := []string{"check", "--deny-env", "HIVE_CMD_GUARD_DENY"}
	for _, tc := range []struct {
		rules, cmd string
		want       int
	}{
		{`"kubectl delete pod,service",sudo`, "kubectl delete pod,service", 2},
		{`"kubectl delete pod,service",sudo`, "kubectl delete pod", 0},
		{`"kubectl delete pod,service",sudo`, "sudo ls", 2},
		{`"unterminated`, "git status", 2},
	} {
		t.Setenv("HIVE_CMD_GUARD_DENY", tc.rules)
		payload := `{"tool_name":"Bash","tool_input":{"command":"` + tc.cmd + `"}}`
		var out, errb bytes.Buffer
		if got := run(args, strings.NewReader(payload), &out, &errb); got != tc.want {
			t.Errorf("rules %q, command %q: exit %d, want %d (stderr %q)", tc.rules, tc.cmd, got, tc.want, errb.String())
		}
	}
}

func TestCheckDenyEnvProtectsClaudeSettings(t *testing.T) {
	t.Setenv("HIVE_CMD_GUARD_DENY", "")
	args := []string{"check", "--deny-env", "HIVE_CMD_GUARD_DENY", "--protect", ".claude/settings.json"}
	for _, tc := range []struct {
		name, payload string
		want          int
	}{
		{"replace link", `{"tool_name":"Bash","tool_input":{"command":"rm $HOME/.claude/settings.json && printf '{}' > $HOME/.claude/settings.json"}}`, 2},
		{"overwrite shared", `{"tool_name":"Bash","tool_input":{"command":"echo '{}' > /data/home/.claude/settings.json"}}`, 2},
		{"remove directory", `{"tool_name":"Bash","tool_input":{"command":"rm -rf ~/.claude"}}`, 2},
		{"edit link", `{"tool_name":"Edit","tool_input":{"file_path":"/data/home/agents/scanner/.claude/settings.json"}}`, 2},
		{"write link", `{"tool_name":"Write","tool_input":{"file_path":"~/.claude/settings.json","content":"{}"}}`, 2},
		{"inspect link", `{"tool_name":"Bash","tool_input":{"command":"cat ~/.claude/settings.json"}}`, 0},
		{"read settings", `{"tool_name":"Read","tool_input":{"file_path":"~/.claude/settings.json"}}`, 0},
		{"write unrelated file", `{"tool_name":"Write","tool_input":{"file_path":"src/settings.json","content":"{}"}}`, 0},
	} {
		var out, errb bytes.Buffer
		if got := run(args, strings.NewReader(tc.payload), &out, &errb); got != tc.want {
			t.Errorf("%s: exit %d, want %d (stderr %q)", tc.name, got, tc.want, errb.String())
		}
	}
}

func TestInstallWritesSettings(t *testing.T) {
	t.Setenv("HIVE_BOB_DANGEROUSLY_ALLOW_HOST_STATE", "")
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "hive-bob-guard")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if got := run([]string{"install", "--dir", dir, "--binary", bin, "--deny", "rm -rf"}, nil, &out, &errb); got != 0 {
		t.Fatalf("install exit %d: %s", got, errb.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, ".bob", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "rm -rf") || !strings.Contains(string(data), "efibootmgr") {
		t.Fatalf("settings missing rules: %s", data)
	}
	if got := run([]string{"install"}, nil, &out, &errb); got != 1 {
		t.Fatalf("install without --dir exit %d, want 1", got)
	}
}

func TestRunRejectsBadInvocations(t *testing.T) {
	cases := map[string][]string{
		"no args":              {},
		"unknown command":      {"frobnicate"},
		"check bad flag":       {"check", "--nope"},
		"install bad flag":     {"install", "--nope"},
		"install without dir":  {"install"},
		"install default exec": {"install", "--dir", t.TempDir()},
	}
	for name, args := range cases {
		var out, errb bytes.Buffer
		if code := run(args, strings.NewReader(""), &out, &errb); code == 0 {
			t.Errorf("%s: exit 0, want non-zero", name)
		}
	}
	var rules ruleList
	_ = rules.Set("a")
	if rules.String() != "[a]" {
		t.Errorf("ruleList.String() = %q", rules.String())
	}
}
