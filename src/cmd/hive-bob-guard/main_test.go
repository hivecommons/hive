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
