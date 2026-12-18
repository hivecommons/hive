package agent

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

func TestPlainFooterAgentEnvironment(t *testing.T) {
	t.Setenv("HIVE_PLAIN_TEXT_AGENT_FOOTER", "true")
	enabled := false
	m := NewManager(nil, discardLogger(), ProjectContext{PlainTextAgentFooter: func() bool { return enabled }})
	agent := &AgentProcess{Name: "scanner", Config: config.AgentConfig{Backend: "claude"}}
	for _, tc := range []struct {
		enabled bool
		want    string
	}{{false, "false"}, {true, "true"}, {false, "false"}} {
		enabled = tc.enabled
		got, ok := envValue(m.agentEnvPairs(agent), "HIVE_PLAIN_TEXT_AGENT_FOOTER")
		if !ok || got != tc.want {
			t.Fatalf("enabled=%v: environment = %q, present=%v; want %q", enabled, got, ok, tc.want)
		}
		if !strings.Contains(m.buildEnvPrefix(agent), "HIVE_PLAIN_TEXT_AGENT_FOOTER='"+tc.want+"'") {
			t.Fatalf("enabled=%v: launch prefix lacks footer setting", enabled)
		}
	}
}
