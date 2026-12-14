package config

import (
	"encoding/json"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSandboxVenvExtraKeyFiles(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want []string
	}{
		{"no settings", "{}", nil},
		{"inherit without sandbox", "agent_sandbox:\n  venv_cache:\n    extra_key_files: [global.lock]\nagents:\n  worker: {}\n", []string{"global.lock"}},
		{"inherit without cache block", "agent_sandbox:\n  venv_cache:\n    extra_key_files: [global.lock]\nagents:\n  worker:\n    sandbox: {}\n", []string{"global.lock"}},
		{"inherit absent key", "agent_sandbox:\n  venv_cache:\n    extra_key_files: [global.lock]\nagents:\n  worker:\n    sandbox:\n      venv_cache: {}\n", []string{"global.lock"}},
		{"override", "agent_sandbox:\n  venv_cache:\n    extra_key_files: [global.lock]\nagents:\n  worker:\n    sandbox:\n      venv_cache:\n        extra_key_files: [agent.lock, other.lock]\n", []string{"agent.lock", "other.lock"}},
		{"explicit empty clears", "agent_sandbox:\n  venv_cache:\n    extra_key_files: [global.lock]\nagents:\n  worker:\n    sandbox:\n      venv_cache:\n        extra_key_files: []\n", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg struct {
				Global AgentSandboxConfig     `yaml:"agent_sandbox"`
				Agents map[string]AgentConfig `yaml:"agents"`
			}
			if err := yaml.Unmarshal([]byte(tt.yaml), &cfg); err != nil {
				t.Fatal(err)
			}
			agent := cfg.Agents["worker"]
			if got := agent.SandboxVenvExtraKeyFiles(cfg.Global); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("resolved files = %#v, want %#v", got, tt.want)
			}
			if agent.Sandbox != nil {
				copied := AgentConfig{Sandbox: agent.PrefilledSandboxBlock(cfg.Global)}
				if got := copied.SandboxVenvExtraKeyFiles(cfg.Global); !reflect.DeepEqual(got, tt.want) {
					t.Errorf("prefilled files = %#v, want %#v", got, tt.want)
				}
				data, err := json.Marshal(agent.Sandbox)
				if err != nil {
					t.Fatal(err)
				}
				var roundTrip AgentSandboxOverride
				if err := json.Unmarshal(data, &roundTrip); err != nil {
					t.Fatal(err)
				}
				if got := (AgentConfig{Sandbox: &roundTrip}).SandboxVenvExtraKeyFiles(cfg.Global); !reflect.DeepEqual(got, tt.want) {
					t.Errorf("JSON round-trip files = %#v, want %#v", got, tt.want)
				}
			}
		})
	}
}
