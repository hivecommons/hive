package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// contributeModelPreferenceMaxGroups bounds hub.contribute_model_preference.
const contributeModelPreferenceMaxGroups = 20

// ModelPreferenceRank is model's place in hub.contribute_model_preference: the
// index of the first group with a pattern that matches it, or len(groups) when
// none does or the model is unknown. With no groups every model ranks 0.
func ModelPreferenceRank(model string, groups []string) int {
	if model = strings.TrimSpace(model); model != "" {
		for i, group := range groups {
			if MatchesModel(model, strings.Fields(group)) {
				return i
			}
		}
	}
	return len(groups)
}

// NormalizeContributeModelPreference trims the groups, drops empty ones and
// refuses a pattern that could never match: an invalid regular expression.
func NormalizeContributeModelPreference(groups []string) ([]string, error) {
	out := []string{}
	for _, group := range groups {
		patterns := strings.Fields(group)
		if len(patterns) == 0 {
			continue
		}
		for _, p := range patterns {
			if len(p) > 1 && strings.HasPrefix(p, "/") && strings.HasSuffix(p, "/") {
				if _, err := regexp.Compile(p[1 : len(p)-1]); err != nil {
					return nil, fmt.Errorf("hub.contribute_model_preference: %s is not a valid regular expression: %w", p, err)
				}
			}
		}
		out = append(out, strings.Join(patterns, " "))
	}
	if len(out) > contributeModelPreferenceMaxGroups {
		return nil, fmt.Errorf("hub.contribute_model_preference takes at most %d groups", contributeModelPreferenceMaxGroups)
	}
	return slices.Clip(out), nil
}
