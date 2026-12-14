package config

import "testing"

// #23961: HIVE_KNOWLEDGE_PRIMER_MAX_AGE_DAYS overrides
// knowledge.primer.max_age_days when it is an integer.
func TestKnowledgePrimerEffectiveMaxAgeDays(t *testing.T) {
	p := KnowledgePrimer{MaxAgeDays: 90}
	for _, tc := range []struct {
		env  string
		want int
	}{
		{"", 90},
		{"30", 30},
		{" -1 ", -1},
		{"soon", 90},
	} {
		t.Setenv(EnvKnowledgePrimerMaxAgeDays, tc.env)
		if got := p.EffectiveMaxAgeDays(); got != tc.want {
			t.Errorf("env %q: EffectiveMaxAgeDays() = %d, want %d", tc.env, got, tc.want)
		}
	}
}
