package dashboard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// /api/status agent entries carry the effective queue effect in "effect"
// (hivecommons/hive#22459): a configured queue_effect (hivecommons/hive#22460)
// wins over the built-in classification, so the badges, Drain mode and the
// auto-balancer all see the same category.
func TestBuildMissingRuntimeAgent_QueueEffect(t *testing.T) {
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"scanner":    {Role: "scanner", Enabled: true},
		"dedupe":     {Role: "dedupe", Enabled: true},
		"reviewer":   {Role: "reviewer", Enabled: true},
		"pinned":     {Role: "scanner", QueueEffect: "gates", Enabled: true},
		"custom-bot": {Role: "custom", Enabled: true},
	}}}
	cases := map[string]string{
		"scanner":    config.QueueEffectResolves,
		"dedupe":     config.QueueEffectResolves,
		"reviewer":   config.QueueEffectGates,
		"pinned":     config.QueueEffectGates,
		"custom-bot": "unknown",
	}
	for name, want := range cases {
		a := buildMissingRuntimeAgent(name, cfg.Agents[name], cfg, "busy", map[string]bool{})
		if a.Effect != want {
			t.Errorf("%s: Effect = %q, want %q", name, a.Effect, want)
		}
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"effect":"`+want+`"`) {
			t.Errorf("%s: JSON lacks effect %q: %s", name, want, b)
		}
		if strings.Contains(string(b), `"queueEffect"`) {
			t.Errorf("%s: JSON must not carry a second queueEffect field: %s", name, b)
		}
	}
}
