package dashboard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// /api/status agent entries carry the effective queue_effect
// (hivecommons/hive#22460) so the dashboard can badge and group agents.
func TestBuildMissingRuntimeAgent_QueueEffect(t *testing.T) {
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"scanner":  {Role: "scanner", Enabled: true},
		"dedupe":   {Role: "dedupe", Enabled: true},
		"reviewer": {Role: "reviewer", Enabled: true},
		"pinned":   {Role: "scanner", QueueEffect: "gates", Enabled: true},
		"guide":    {Role: "guide", Enabled: true},
	}}}
	cases := map[string]string{
		"scanner":  config.QueueEffectProduces,
		"dedupe":   config.QueueEffectResolves,
		"reviewer": config.QueueEffectGates,
		"pinned":   config.QueueEffectGates,
		"guide":    "",
	}
	for name, want := range cases {
		a := buildMissingRuntimeAgent(name, cfg.Agents[name], cfg, "busy", map[string]bool{})
		if a.QueueEffect != want {
			t.Errorf("%s: QueueEffect = %q, want %q", name, a.QueueEffect, want)
		}
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		has := strings.Contains(string(b), `"queueEffect":"`+want+`"`)
		if want != "" && !has {
			t.Errorf("%s: JSON lacks queueEffect: %s", name, b)
		}
		if want == "" && strings.Contains(string(b), `"queueEffect"`) {
			t.Errorf("%s: uncategorised agent must omit queueEffect", name)
		}
	}
}
