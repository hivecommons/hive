package config

import (
	"reflect"
	"testing"
)

func unmetPackRequirementIDs(cfg *Config, pack ACMMPack) []string {
	ids := []string{}
	for _, r := range UnmetPackRequirements(cfg, pack) {
		ids = append(ids, r.ID)
	}
	return ids
}

// A pack may only declare requirements the preflight can check; an unknown id
// would be skipped and the level would look ready when it is not.
func TestACMMPackRequiresAreKnown(t *testing.T) {
	for _, p := range ACMMPacks() {
		for _, id := range p.Requires {
			if !KnownPackRequirement(id) {
				t.Errorf("L%d pack requires %q, which has no check in packRequirementChecks", p.Level, id)
			}
		}
	}
}

// L5 and L6 make the classifier fail closed, so both must declare it, and
// both declare the Trajectory Review reviewer (hivecommons/hive#20520).
func TestACMMPackRequiresAtL5AndL6(t *testing.T) {
	want := []string{PackRequirementIoscanClassifier, PackRequirementTrajectoryReviewer, PackRequirementGitHubAppPermissions}
	for _, level := range []int{5, 6} {
		p, err := ACMMPackByLevel(level)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(p.Requires, want) {
			t.Errorf("L%d requires = %v, want %v", level, p.Requires, want)
		}
	}
}

func TestUnmetPackRequirementsIoscanClassifier(t *testing.T) {
	t.Setenv(LiteLLMEndpointEnv, "")
	pack := ACMMPack{Level: 5, Requires: []string{PackRequirementIoscanClassifier}}
	cases := []struct {
		name  string
		level int
		mod   func(*Config)
		unmet bool
	}{
		{"no endpoint and no backend", 5, func(*Config) {}, true},
		{"agent CLI alone is not preflight readiness", 5, func(c *Config) {
			c.Agents = map[string]AgentConfig{"scanner": {Backend: "copilot"}}
		}, true},
		{"litellm endpoint", 5, func(c *Config) { c.Governor.LiteLLM.Endpoint = "http://litellm:4000" }, false},
		{"trajectory endpoint", 5, func(c *Config) { c.Governor.Trajectory.Endpoint = "http://vllm:8000" }, false},
		{"model gateway", 5, func(c *Config) {
			c.Governor.Gateways = []GatewayConfig{{Name: "corp", Kind: GatewayKindLiteLLM, Endpoint: "http://corp:4000"}}
		}, false},
		{"only a watsonx gateway", 5, func(c *Config) {
			c.Governor.Gateways = []GatewayConfig{{Name: "ibm", Kind: GatewayKindWatsonx, Endpoint: "https://ibm.example"}}
		}, true},
		{"tool-less backend", 5, func(c *Config) { c.Ioscan.Classifier.Backend = "claude" }, false},
		{"backend that cannot run tool-less", 5, func(c *Config) { c.Ioscan.Classifier.Backend = "not-a-cli" }, true},
		{"model-less backend with no model", 5, func(c *Config) { c.Ioscan.Classifier.Backend = "omp" }, true},
		{"model-less backend with classifier model", 5, func(c *Config) {
			c.Ioscan.Classifier.Backend = "omp"
			c.Ioscan.Classifier.Model = "m"
		}, false},
		{"model-less backend with agent model", 5, func(c *Config) {
			c.Ioscan.Classifier.Backend = "omp"
			c.Agents = map[string]AgentConfig{"scanner": {Backend: "omp", Model: "m"}}
		}, false},
		{"classifier fail-open", 5, func(c *Config) { c.Ioscan.Classifier.FailMode = "open" }, false},
		{"ioscan fail-open", 5, func(c *Config) { c.Ioscan.FailMode = "open" }, false},
		{"classifier off", 5, func(c *Config) { c.Ioscan.Classifier.Enabled = boolPtr(false) }, false},
		{"fail-open level", 4, func(*Config) {}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{}
			tc.mod(cfg)
			p := pack
			p.Level = tc.level
			got := UnmetPackRequirements(cfg, p)
			if (len(got) == 1) != tc.unmet {
				t.Fatalf("unmet = %+v, want unmet=%v", got, tc.unmet)
			}
			if tc.unmet && (got[0].ID != PackRequirementIoscanClassifier || got[0].Reason == "" || got[0].Settings == "" || got[0].Anchor != "#settings/ioscan.classifier.backend") {
				t.Errorf("requirement = %+v, want id, reason, settings and the classifier backend field anchor", got[0])
			}
		})
	}
}

func TestUnmetPackRequirementsTrajectoryReviewer(t *testing.T) {
	t.Setenv(LiteLLMEndpointEnv, "")
	pack := ACMMPack{Level: 5, Requires: []string{PackRequirementTrajectoryReviewer}}
	cases := []struct {
		name  string
		mod   func(*Config)
		unmet bool
	}{
		{"on with nothing resolved", func(*Config) {}, true},
		{"endpoint without model", func(c *Config) { c.Governor.Trajectory.Endpoint = "http://vllm:8000" }, true},
		{"endpoint and model", func(c *Config) {
			c.Governor.Trajectory.Endpoint = "http://vllm:8000"
			c.Governor.Trajectory.Model = "m"
		}, false},
		{"litellm endpoint and default model", func(c *Config) {
			c.Governor.LiteLLM.Endpoint = "http://litellm:4000"
			c.Governor.LiteLLM.DefaultModel = "m"
		}, false},
		{"lane off", func(c *Config) { c.Governor.Trajectory.Enabled = boolPtr(false) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{}
			tc.mod(cfg)
			got := unmetPackRequirementIDs(cfg, pack)
			if (len(got) == 1) != tc.unmet {
				t.Fatalf("unmet = %v, want unmet=%v", got, tc.unmet)
			}
		})
	}
}

// Only what the pack declares is checked: a level that lists nothing is
// ready even on a config that would fail both checks.
func TestUnmetPackRequirementsOnlyDeclared(t *testing.T) {
	t.Setenv(LiteLLMEndpointEnv, "")
	if got := unmetPackRequirementIDs(&Config{}, ACMMPack{Level: 5}); len(got) != 0 {
		t.Errorf("unmet = %v for a pack with no requires, want none", got)
	}
	if got := unmetPackRequirementIDs(nil, ACMMPack{Level: 5, Requires: []string{PackRequirementIoscanClassifier}}); len(got) != 0 {
		t.Errorf("unmet = %v for a nil config, want none", got)
	}
}
