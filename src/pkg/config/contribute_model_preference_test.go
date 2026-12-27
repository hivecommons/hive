package config

import (
	"slices"
	"strings"
	"testing"
)

func TestModelPreferenceRank(t *testing.T) {
	groups := []string{"claude-opus-5* claude-fable-5*", `/^rits\/zai-org\/glm-5-3$/`}
	for model, want := range map[string]int{
		"claude-opus-5-5":           0,
		"anthropic/claude-fable-5":  0,
		"rits/zai-org/glm-5-3":      1,
		"deepseek-v4.1":             2,
		"":                          2,
		" Claude-Opus-5-5 ":         0,
		"vendor/claude-sonnet-5-20": 2,
	} {
		if got := ModelPreferenceRank(model, groups); got != want {
			t.Errorf("ModelPreferenceRank(%q) = %d, want %d", model, got, want)
		}
	}
	if got := ModelPreferenceRank("anything", nil); got != 0 {
		t.Errorf("with no preference the rank = %d, want 0", got)
	}
}

func TestNormalizeModelPreference(t *testing.T) {
	got, err := NormalizeContributeModelPreference([]string{"  claude-opus-5*   gpt-6* ", "", " glm-5.3 "})
	if err != nil || !slices.Equal(got, []string{"claude-opus-5* gpt-6*", "glm-5.3"}) {
		t.Fatalf("normalized = %q, %v, want two trimmed groups", got, err)
	}
	if _, err := NormalizeContributeModelPreference([]string{"claude-* /gpt-(/"}); err == nil {
		t.Error("an invalid regular expression was accepted, want an error")
	}
	if _, err := NormalizeContributeModelPreference(strings.Fields(strings.Repeat("m* ", 21))); err == nil {
		t.Error("21 groups were accepted, want an error")
	}
}
