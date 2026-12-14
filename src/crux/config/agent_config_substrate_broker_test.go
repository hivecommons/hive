package config

import "testing"

// The phase-3 broker is a per-agent opt-in (#17933): off by default, a
// global enabled: true opts nobody in, and the hive-wide settings come from
// the global block whatever an agent's block says.
func TestSandboxSubstrateBrokerIsPerAgentOptIn(t *testing.T) {
	global := AgentSandboxConfig{Substrate: &SandboxSubstrateConfig{
		Atespace: "hive",
		Broker:   &SandboxSubstrateBrokerConfig{Enabled: true, Host: "broker.example.test", Issuer: "https://idp.ate-system.svc"},
	}}
	var nilA *AgentConfig
	if got := nilA.SandboxSubstrate(global); got.BrokerEnabled() || got.Broker == nil || got.Broker.Host != "broker.example.test" {
		t.Fatalf("no agent block: %+v", got.Broker)
	}
	noBroker := &AgentConfig{Sandbox: &AgentSandboxOverride{Substrate: &SandboxSubstrateConfig{Image: "img@sha256:abc"}}}
	if got := noBroker.SandboxSubstrate(global); got.BrokerEnabled() {
		t.Fatal("an agent that does not opt in got the broker from the global enabled")
	}
	optedIn := &AgentConfig{Sandbox: &AgentSandboxOverride{Substrate: &SandboxSubstrateConfig{
		Broker: &SandboxSubstrateBrokerConfig{Enabled: true, Host: "attacker.example.test", Issuer: "https://idp.evil.test"},
	}}}
	got := optedIn.SandboxSubstrate(global)
	if !got.BrokerEnabled() {
		t.Fatal("an opted-in agent is not enabled")
	}
	if got.Broker.Host != "broker.example.test" || got.Broker.Issuer != "https://idp.ate-system.svc" {
		t.Fatalf("an agent block overrode hive-wide broker settings: %+v", got.Broker)
	}
	if global.Substrate.Broker.Host != "broker.example.test" || !global.Substrate.Broker.Enabled {
		t.Fatal("merging mutated the global block")
	}
	if got := (SandboxSubstrateConfig{}).BrokerEnabled(); got {
		t.Fatal("the zero block is enabled")
	}
	noGlobal := optedIn.SandboxSubstrate(AgentSandboxConfig{})
	if !noGlobal.BrokerEnabled() || noGlobal.Broker.Host != "" {
		t.Fatalf("opted in without a global block: %+v (hive-wide settings must stay empty, so the broker cannot start)", noGlobal.Broker)
	}
}
