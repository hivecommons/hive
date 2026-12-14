package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPlainTextAgentFooterConfig(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  bool
	}{
		{"project: {}", false},
		{"project:\n  plain_text_agent_footer: false", false},
		{"project:\n  plain_text_agent_footer: true", true},
	} {
		var cfg Config
		if err := yaml.Unmarshal([]byte(tc.input), &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Project.PlainTextAgentFooter != tc.want {
			t.Errorf("%q: got %v, want %v", tc.input, cfg.Project.PlainTextAgentFooter, tc.want)
		}
	}
}
