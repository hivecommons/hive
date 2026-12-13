package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

func writeAgySettings(t *testing.T, home, body string) {
	t.Helper()
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadAgyOrchestratorPair(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string // "" means no settings file
		want AgyOrchestratorPair
	}{
		{
			name: "known pair in role objects",
			body: `{"orchestrator":{"planner":{"model":"gemini-4-neon","effort":"high"},"executor":{"model":"gemini-4-hydrogen","effort":"low"}}}`,
			want: AgyOrchestratorPair{PlannerModel: "gemini-4-neon", PlannerEffort: "high", ExecutorModel: "gemini-4-hydrogen", ExecutorEffort: "low"},
		},
		{
			name: "mixed pair in flat keys with display names",
			body: `{"plannerModel":"Claude Opus 5.5","plannerEffort":"High","executorModel":"Gemini 4 Hydrogen"}`,
			want: AgyOrchestratorPair{PlannerModel: "claude-opus-5.5", PlannerEffort: "high", ExecutorModel: "gemini-4-hydrogen"},
		},
		{name: "no settings file", body: "", want: AgyOrchestratorPair{}},
		{name: "unparseable settings", body: `{not json`, want: AgyOrchestratorPair{}},
		{name: "settings without a pair", body: `{"theme":"dark","model":"gemini-pro-orchestrator"}`, want: AgyOrchestratorPair{}},
		{
			name: "values that would break the trailer are dropped",
			body: `{"planner":"gemini-4-neon effort=max\nmodel=x","executor":"a=b"}`,
			want: AgyOrchestratorPair{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.body != "" {
				writeAgySettings(t, home, tc.body)
			}
			if got := ReadAgyOrchestratorPair(home); got != tc.want {
				t.Fatalf("ReadAgyOrchestratorPair = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := ReadAgyOrchestratorPair(""); got != (AgyOrchestratorPair{}) {
		t.Fatalf("empty home must read nothing, got %+v", got)
	}
}

func TestManagerAgyOrchestratorPairReadsAgentHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeAgySettings(t, home, `{"planner":"claude-opus-5-5","executor":"gemini-4-hydrogen"}`)
	m := testManager(acmmLevelPushCapable)
	m.agents["a"] = &AgentProcess{Name: "a", Config: config.AgentConfig{Backend: "agy", Model: "gemini-pro-orchestrator-neon"}}

	got, ok := m.AgyOrchestratorPair("a")
	if !ok {
		t.Fatal("AgyOrchestratorPair: ok=false for a known agent")
	}
	if got.PlannerModel != "claude-opus-5-5" || got.ExecutorModel != "gemini-4-hydrogen" {
		t.Fatalf("AgyOrchestratorPair = %+v, want the saved pair", got)
	}
	if _, ok := m.AgyOrchestratorPair("nobody"); ok {
		t.Fatal("unknown agent must report ok=false")
	}
}
