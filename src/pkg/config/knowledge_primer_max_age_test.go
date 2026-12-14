package config

import "testing"

func TestKnowledgePrimerEffectiveMaxAgeDays(t *testing.T) {
	env := func(v string, set bool) func(string) (string, bool) {
		return func(name string) (string, bool) {
			if name != KnowledgePrimerMaxAgeDaysEnvVar {
				return "", false
			}
			return v, set
		}
	}
	cases := []struct {
		name   string
		cfg    int
		envVal string
		envSet bool
		want   int
	}{
		{"unset keeps config", 90, "", false, 90},
		{"zero config passes through for the package default", 0, "", false, 0},
		{"env overrides config", 90, "30", true, 30},
		{"env can turn the gate off", 90, "-1", true, -1},
		{"non-numeric env is ignored", 90, "soon", true, 90},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := KnowledgePrimer{MaxAgeDays: tc.cfg}
			if got := k.effectiveMaxAgeDaysWith(env(tc.envVal, tc.envSet)); got != tc.want {
				t.Fatalf("EffectiveMaxAgeDays = %d, want %d", got, tc.want)
			}
		})
	}
}
