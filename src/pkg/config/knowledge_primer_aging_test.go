package config

import "testing"

func TestKnowledgePrimerMaxAgeDaysDefaultAndValidation(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "o", Repos: []string{"r"}},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"a": {Backend: "claude"}},
		},
		Knowledge: KnowledgeConfig{Enabled: true},
	}
	cfg.applyDefaults()
	if got := cfg.Knowledge.Primer.MaxAgeDays; got != DefaultKnowledgePrimerMaxAgeDays {
		t.Fatalf("max_age_days default = %v, want %v", got, DefaultKnowledgePrimerMaxAgeDays)
	}
	if DefaultKnowledgePrimerMaxAgeDays != 180 {
		t.Fatalf("default max age days = %v, want 180 (the freshness bucket the confidence scoring uses)", DefaultKnowledgePrimerMaxAgeDays)
	}

	for _, tt := range []struct {
		name    string
		days    int
		invalid bool
	}{
		{"unset uses default", 0, false},
		{"one day", 1, false},
		{"a year", 365, false},
		{"negative", -1, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := KnowledgeConfig{Primer: KnowledgePrimer{MaxAgeDays: tt.days}}
			if err := ValidateKnowledgePipeline(k); (err != nil) != tt.invalid {
				t.Fatalf("ValidateKnowledgePipeline() = %v, invalid = %v", err, tt.invalid)
			}
		})
	}
}
