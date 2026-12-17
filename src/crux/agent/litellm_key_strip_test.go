package agent

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// The hive process holds the LiteLLM gateway key in HIVE_LITELLM_API_KEY, and
// every tmux server it starts inherits it globally. Agents reach the gateway
// only through the in-process translator, so the key must reach no pane.
func TestLiteLLMAPIKey_StrippedFromInheritedPaneEnv(t *testing.T) {
	if !slices.Contains(credentialEnvVars(), config.DefaultLiteLLMAPIKeyEnv) {
		t.Fatalf("%s is not stripped; it would reach every agent pane via the tmux global environment", config.DefaultLiteLLMAPIKeyEnv)
	}
}
