package agent

import (
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// The model override is persisted to hive-state and replayed at boot, so on
// the claude backend it must be stored in the Claude CLI's spelling.
func TestSetModelOverride_ClaudeStoresClaudeSpelling(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{
		"a": {Backend: "claude", Model: "sonnet"},
	}, discardLogger(), ProjectContext{})
	if err := m.SetModelOverride("a", "claude-sonnet-5.5"); err != nil {
		t.Fatal(err)
	}
	if got := m.agents["a"].ModelOverride; got != "claude-sonnet-5-5" {
		t.Errorf("ModelOverride = %q, want claude-sonnet-5-5", got)
	}
	// Aliases pass through unchanged.
	if err := m.SetModelOverride("a", "opus"); err != nil {
		t.Fatal(err)
	}
	if got := m.agents["a"].ModelOverride; got != "opus" {
		t.Errorf("ModelOverride = %q, want opus", got)
	}
}

// A copilot to claude switch must not keep the Copilot spelling: the stored
// override is re-spelled for the new backend and a pin follows it. Switching
// back to copilot restores the Copilot spelling.
func TestSetBackendOverride_RespellsModelOverrideForClaude(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{
		"a": {Backend: "copilot", Model: "claude-sonnet-4.6"},
	}, discardLogger(), ProjectContext{})

	// On copilot the dashed input is stored in the Copilot spelling.
	if err := m.PinModel("a", "claude-sonnet-5.5"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetModelOverride("a", "claude-sonnet-5-5"); err != nil {
		t.Fatal(err)
	}
	if got := m.agents["a"].ModelOverride; got != "claude-sonnet-5.5" {
		t.Fatalf("precondition: copilot ModelOverride = %q, want claude-sonnet-5.5", got)
	}
	if err := m.SetBackendOverride("a", "claude"); err != nil {
		t.Fatal(err)
	}
	a := m.agents["a"]
	if a.ModelOverride != "claude-sonnet-5-5" {
		t.Errorf("after switch to claude: ModelOverride = %q, want claude-sonnet-5-5", a.ModelOverride)
	}
	if a.PinnedModel != "claude-sonnet-5-5" {
		t.Errorf("after switch to claude: PinnedModel = %q, want the pin to follow the override", a.PinnedModel)
	}

	if err := m.SetBackendOverride("a", "copilot"); err != nil {
		t.Fatal(err)
	}
	if got := m.agents["a"].ModelOverride; got != "claude-sonnet-5.5" {
		t.Errorf("after switch back to copilot: ModelOverride = %q, want claude-sonnet-5.5", got)
	}
}
