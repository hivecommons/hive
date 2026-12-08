package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// withKiroKeyFile confines the secret roots to a temp dir, points
// HIVE_KIRO_API_KEY_FILE at a file inside it, and writes key there when
// non-empty. It returns the key file path.
func withKiroKeyFile(t *testing.T, key string) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(config.SetSecretFileRootsForTest(dir))
	path := filepath.Join(dir, "kiro_api_key")
	if key != "" {
		if err := os.WriteFile(path, []byte(key+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(config.KiroAPIKeyFileEnv, path)
	return path
}

func kiroPairs(pairs []agentEnvPair) []agentEnvPair {
	var out []agentEnvPair
	for _, p := range pairs {
		if p.Key == config.KiroAPIKeyEnvVar {
			out = append(out, p)
		}
	}
	return out
}

// TestKiroAPIKeyEnvPairScopedToPiKiroModels pins both halves of the contract:
// a pi agent on a kiro-api-key/* model gets KIRO_API_KEY as a Secret pair
// (trimmed, from the key file), and no other backend or model gets it.
func TestKiroAPIKeyEnvPairScopedToPiKiroModels(t *testing.T) {
	const key = "kiro-secret-value"
	withKiroKeyFile(t, key)

	tests := []struct {
		name     string
		backend  string
		model    string
		override string
		want     bool
	}{
		{name: "pi on kiro model", backend: "pi", model: "kiro-api-key/claude-sonnet-5:high", want: true},
		{name: "pi with kiro model override", backend: "pi", model: "anthropic/claude", override: "kiro-api-key/auto:high", want: true},
		{name: "pi on non-kiro model", backend: "pi", model: "anthropic/claude-sonnet-5", want: false},
		{name: "pi with non-kiro override", backend: "pi", model: "kiro-api-key/auto", override: "openai/gpt-5", want: false},
		{name: "claude never gets kiro key", backend: "claude", model: "kiro-api-key/auto", want: false},
		{name: "bob never gets kiro key", backend: bobBackend, model: "kiro-api-key/auto", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{logger: discardLogger()}
			agent := &AgentProcess{
				Name:          "tester",
				ModelOverride: tc.override,
				Config:        config.AgentConfig{Backend: tc.backend, Model: tc.model},
			}
			got := kiroPairs(m.agentEnvPairs(agent))
			if !tc.want {
				if len(got) != 0 {
					t.Fatalf("%s must not be exported for backend %q model %q", config.KiroAPIKeyEnvVar, tc.backend, tc.model)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("want exactly one %s pair, got %d", config.KiroAPIKeyEnvVar, len(got))
			}
			if got[0].Value != key {
				t.Errorf("%s value = %q, want trimmed key %q", config.KiroAPIKeyEnvVar, got[0].Value, key)
			}
			if !got[0].Secret {
				t.Error("KIRO_API_KEY pair must be Secret so it never reaches the command line")
			}
			if prefix := m.buildEnvPrefix(agent); strings.Contains(prefix, key) || strings.Contains(prefix, config.KiroAPIKeyEnvVar) {
				t.Errorf("env prefix leaks the Kiro key: %q", prefix)
			}
		})
	}
}

// TestKiroKeyFileOutsideSecretRootsRefused: an override pointing outside the
// managed secret roots is never read, even when the file exists.
func TestKiroKeyFileOutsideSecretRootsRefused(t *testing.T) {
	withKiroKeyFile(t, "")
	outside := filepath.Join(t.TempDir(), "kiro_api_key")
	if err := os.WriteFile(outside, []byte("leaked"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.KiroAPIKeyFileEnv, outside)
	agent := &AgentProcess{Name: "tester", Config: config.AgentConfig{Backend: "pi", Model: "kiro-api-key/auto"}}
	if got := kiroPairs((&Manager{logger: discardLogger()}).agentEnvPairs(agent)); len(got) != 0 {
		t.Fatalf("key file outside the secret roots must not be read, got %d pair(s)", len(got))
	}
}

func stubPiOnPath(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

// TestKiroLaunchRefusedWithoutKeyFile is the fail-closed half: a pi agent on a
// Kiro model with no readable key file must not launch, and the pane banner
// and LastError must name the variable and path but never a value.
func TestKiroLaunchRefusedWithoutKeyFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  string
	}{
		{name: "missing file"},
		{name: "empty file", key: " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubPiOnPath(t)
			path := withKiroKeyFile(t, "")
			if tc.key != "" {
				if err := os.WriteFile(path, []byte(tc.key), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			m := &Manager{logger: discardLogger()}
			agent := &AgentProcess{Name: "scanner", Config: config.AgentConfig{Backend: "pi", Model: "kiro-api-key/auto:high"}}
			if err := m.launchInTmux(t.Context(), agent); err != nil {
				t.Fatalf("launchInTmux must return nil so one agent never aborts the fleet: %v", err)
			}
			if agent.State != StateFailed {
				t.Errorf("State = %q, want %q", agent.State, StateFailed)
			}
			if agent.HasLaunched {
				t.Error("agent must not be marked launched without its Kiro key")
			}
			for _, want := range []string{launchFailurePrefix, config.KiroAPIKeyEnvVar, path, config.KiroAPIKeyFileEnv} {
				if !strings.Contains(agent.lastLaunchFailureBanner, want) {
					t.Errorf("banner %q does not contain %q", agent.lastLaunchFailureBanner, want)
				}
			}
			if !strings.Contains(agent.LastError, config.KiroAPIKeyEnvVar) {
				t.Errorf("LastError = %q, want the missing-key reason", agent.LastError)
			}
		})
	}
}

// TestKiroGateIgnoresOtherPiModels: the key file is opt-in — a pi agent on a
// non-Kiro model is never refused for a missing Kiro key.
func TestKiroGateIgnoresOtherPiModels(t *testing.T) {
	withKiroKeyFile(t, "")
	m := &Manager{logger: discardLogger()}
	agent := &AgentProcess{Name: "scanner", Config: config.AgentConfig{Backend: "pi", Model: "anthropic/claude-sonnet-5"}}
	if m.refuseKiroLaunchWithoutKeyLocked(agent, "pi") {
		t.Fatal("pi agent on a non-Kiro model must not be refused for a missing Kiro key")
	}
	if agent.State == StateFailed {
		t.Error("non-Kiro pi agent marked failed")
	}
}

// TestKiroGateAllowsLaunchWithKeyFile: with a readable key the gate passes.
func TestKiroGateAllowsLaunchWithKeyFile(t *testing.T) {
	withKiroKeyFile(t, "kiro-secret-value")
	m := &Manager{logger: discardLogger()}
	agent := &AgentProcess{Name: "scanner", Config: config.AgentConfig{Backend: "pi", Model: "kiro-api-key/auto"}}
	if m.refuseKiroLaunchWithoutKeyLocked(agent, "pi") {
		t.Fatal("pi agent with a readable Kiro key must not be refused")
	}
}

// TestKiroKeyRemovedFromSessionWhenAgentStopsQualifying: tmux session env
// survives relaunches, so an agent moved off a kiro-api-key/* model must get
// KIRO_API_KEY removed (-r) on its next launch, not merely left un-pushed.
func TestKiroKeyRemovedFromSessionWhenAgentStopsQualifying(t *testing.T) {
	const key = "kiro-secret-value"
	withKiroKeyFile(t, key)
	m := &Manager{logger: discardLogger()}
	agent := &AgentProcess{
		Name:        "tester",
		tmuxSession: "hive-tester",
		Config:      config.AgentConfig{Backend: "pi", Model: "kiro-api-key/auto"},
	}

	kiroCmds := func() [][]string {
		var out [][]string
		for _, args := range m.secretEnvTmuxArgs(agent) {
			for _, tok := range args {
				if tok == config.KiroAPIKeyEnvVar {
					out = append(out, args)
					break
				}
			}
		}
		return out
	}

	got := kiroCmds()
	if len(got) != 1 || strings.Join(got[0], " ") != "set-environment -t hive-tester "+config.KiroAPIKeyEnvVar+" "+key {
		t.Fatalf("kiro agent: want one push of %s, got %v", config.KiroAPIKeyEnvVar, got)
	}

	for _, tc := range []struct {
		name  string
		apply func()
	}{
		{"model override off kiro", func() { agent.ModelOverride = "openai/gpt-5" }},
		{"backend override off pi", func() { agent.ModelOverride = ""; agent.BackendOverride = "claude" }},
	} {
		tc.apply()
		got := kiroCmds()
		if len(got) != 1 || strings.Join(got[0], " ") != "set-environment -t hive-tester -r "+config.KiroAPIKeyEnvVar {
			t.Fatalf("%s: want one removal of %s, got %v", tc.name, config.KiroAPIKeyEnvVar, got)
		}
	}
}
