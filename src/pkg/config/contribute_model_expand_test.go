package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestExpandContributeModelRegex(t *testing.T) {
	cases := []struct {
		name, pattern string
		want          []string
		complete      bool
	}{
		{"alternatives", `/^claude-(opus|sonnet)-5$/`, []string{"claude-opus-5", "claude-sonnet-5"}, true},
		{"escaped slash and dot", `/^rits\/zai-org\/glm-5\.3$/`, []string{"rits/zai-org/glm-5.3"}, true},
		{"small class", `/claude-opus-(4|5)/`, []string{"claude-opus-4", "claude-opus-5"}, true},
		{"optional literal", `/gpt-6(-mini)?/`, []string{"gpt-6", "gpt-6-mini"}, true},
		{"any suffix", ` /(claude-opus|claude-sonnet)-.*/ `, []string{"claude-opus-*", "claude-sonnet-*"}, true},
		{"optional version", `/^deepseek-v4\.1(-\d{4})?$/`, []string{"deepseek-v4.1"}, false},
		{"one branch cannot be listed", `/claude-opus-5|gpt-\d+/`, []string{"claude-opus-5"}, false},
		{"required digits", `/^claude-opus-\d+$/`, nil, false},
		{"unescaped dot", `/^gpt-6.1$/`, nil, false},
		{"invalid", `/claude-(opus/`, nil, false},
		{"empty", `//`, nil, false},
		{"single slash", `/`, nil, false},
		{"too many", `/[abcd][abcd][abcd]/`, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, complete := expandContributeModelRegex(c.pattern)
			if !reflect.DeepEqual(got, c.want) || complete != c.complete {
				t.Errorf("expand(%s) = %q, complete %t; want %q, complete %t", c.pattern, got, complete, c.want, c.complete)
			}
			for _, name := range got {
				if !MatchesAny(name, []string{c.pattern}) {
					t.Errorf("%s lists %q, which admission refuses", c.pattern, name)
				}
			}
		})
	}
}

// TestContributeModelNoticeListsRegexModels is the #24561 acceptance case: the
// allowlist that left the contributor page with nothing but "ask a maintainer".
func TestContributeModelNoticeListsRegexModels(t *testing.T) {
	h := HubConfig{
		ContributeRejectUnknownModels: true,
		ContributeAllowModels: []string{
			`/(claude-(opus|sonnet|fable)-5|gpt-6(\.\d+)?-(sol|astra)|gemini-4-hydrogen|muse-ember-1\.1)/`,
			`/^rits\/zai-org\/glm-5-3$/`,
			`/^deepseek-v4\.1(-\d{4})?$/`,
		},
	}
	n := h.ContributeModelNotice("owner/repo")
	want := []string{
		"claude-opus-5", "claude-sonnet-5", "claude-fable-5", "gpt-6-sol", "gpt-6-astra",
		"gemini-4-hydrogen", "muse-ember-1.1", "rits/zai-org/glm-5-3", "deepseek-v4.1",
	}
	if !reflect.DeepEqual(n.Models, want) || !n.ModelsArePatterns {
		t.Errorf("models = %q (patterns %t), want %q", n.Models, n.ModelsArePatterns, want)
	}
	// Dated and point versions are accepted but not listed, so say so.
	if n.ModelGuidance != contributeModelsPartlyListed {
		t.Errorf("guidance = %q, want %q", n.ModelGuidance, contributeModelsPartlyListed)
	}
	if h.ContributeModelNamesWarning() == "" {
		t.Error("owners should be told the list contributors see is not complete")
	}

	h.ContributeAllowModels = []string{`/^claude-(opus|sonnet)-5$/`}
	if n = h.ContributeModelNotice("owner/repo"); n.ModelGuidance != "" || len(n.Models) != 2 {
		t.Errorf("a regex that is fully listed needs no guidance, got %+v", n)
	}
	if w := h.ContributeModelNamesWarning(); w != "" {
		t.Errorf("a regex that is fully listed needs no owner warning, got %q", w)
	}

	h.ContributeAllowModels = []string{"claude-opus-5*", `/^gpt-\d+$/`}
	if n = h.ContributeModelNotice("owner/repo"); n.ModelGuidance != contributeModelsHidden || strings.Join(n.Models, ",") != "claude-opus-5*" {
		t.Errorf("an entry that cannot be listed should send contributors to a maintainer, got %+v", n)
	}
}
