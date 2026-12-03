package config

import (
	"reflect"
	"testing"
)

func TestSkillsConfigEffectiveSkills(t *testing.T) {
	tests := []struct {
		name     string
		defaults []string
		agent    []string
		want     []string
	}{
		{name: "neither", want: nil},
		{name: "agent only", agent: []string{"go-testing"}, want: []string{"go-testing"}},
		{name: "defaults only", defaults: []string{"company-context"}, want: []string{"company-context"}},
		{
			name:     "both, defaults first",
			defaults: []string{"company-context"},
			agent:    []string{"go-testing", "review-checklist"},
			want:     []string{"company-context", "go-testing", "review-checklist"},
		},
		{
			name:     "overlap keeps the first occurrence",
			defaults: []string{"company-context", "go-testing"},
			agent:    []string{"go-testing", "company-context", "review-checklist"},
			want:     []string{"company-context", "go-testing", "review-checklist"},
		},
		{
			name:     "blank and padded names",
			defaults: []string{" company-context ", ""},
			agent:    []string{"company-context", "  "},
			want:     []string{"company-context"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SkillsConfig{Default: tt.defaults}.EffectiveSkills(tt.agent)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("EffectiveSkills(%v) with defaults %v = %v, want %v", tt.agent, tt.defaults, got, tt.want)
			}
		})
	}
}

// Without defaults the agent's list comes back as is, so a hive that does not
// set skills.default behaves exactly as before.
func TestSkillsConfigEffectiveSkillsNoDefaultsIsIdentity(t *testing.T) {
	agent := []string{"b", "a", "b"}
	got := SkillsConfig{}.EffectiveSkills(agent)
	if !reflect.DeepEqual(got, agent) {
		t.Errorf("EffectiveSkills without defaults = %v, want %v unchanged", got, agent)
	}
}
