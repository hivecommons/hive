package main

import (
	"slices"
	"testing"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/config"
)

func TestSyncGatewayCredentialEnvRegistersKeyEnvNames(t *testing.T) {
	cfg := &config.Config{}
	cfg.Governor.LiteLLM.APIKeyEnv = "GW_TEST_LEGACY_LITELLM_KEY"
	cfg.Governor.Gateways = []cruxconfig.GatewayConfig{
		{Name: "groq", APIKeyEnv: "GW_TEST_GROQ_KEY"},
		{Name: "no-env"},
	}
	syncGatewayCredentialEnv(cfg)

	got := cruxconfig.ExtraCredentialEnvVars()
	for _, name := range []string{"GW_TEST_LEGACY_LITELLM_KEY", "GW_TEST_GROQ_KEY"} {
		if !slices.Contains(got, name) {
			t.Errorf("registry = %v, want it to include %s", got, name)
		}
	}
	if slices.Contains(got, "") {
		t.Errorf("registry = %v, must not include an empty name", got)
	}
}
