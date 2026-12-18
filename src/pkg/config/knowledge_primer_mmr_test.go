package config

import "testing"

func TestKnowledgePrimerMMRLambdaDefaultAndValidation(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
		Knowledge: KnowledgeConfig{Enabled: true},
	}
	cfg.applyDefaults()
	if got := cfg.Knowledge.Primer.MMRLambda; got != DefaultKnowledgePrimerMMRLambda {
		t.Fatalf("mmr_lambda default = %v, want %v", got, DefaultKnowledgePrimerMMRLambda)
	}
	if DefaultKnowledgePrimerMMRLambda != 0.7 {
		t.Fatalf("default mmr lambda = %v, want 0.7", DefaultKnowledgePrimerMMRLambda)
	}

	for _, tt := range []struct {
		name    string
		lambda  float64
		invalid bool
	}{
		{"unset uses default", 0, false},
		{"pure relevance", 1, false},
		{"diversity leaning", 0.3, false},
		{"negative", -0.1, true},
		{"above one", 1.5, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := KnowledgeConfig{Primer: KnowledgePrimer{MMRLambda: tt.lambda}}
			if err := ValidateKnowledgePipeline(k); (err != nil) != tt.invalid {
				t.Fatalf("ValidateKnowledgePipeline() = %v, invalid = %v", err, tt.invalid)
			}
		})
	}
}
