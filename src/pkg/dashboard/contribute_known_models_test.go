package dashboard

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// A /regex/ allowlist entry that also admits future versions was spelled out in
// full, so contributors were shown models that do not exist
// (hivecommons/hive#26957). Version 97 stands for a version that is not
// released. Every case checks admission too: this changes the list only.
func TestContributeModelNoticeListsOnlyExistingModels(t *testing.T) {
	const partly = "This hive accepts only certain models. Ask a maintainer if yours is not listed."
	const hidden = "This hive accepts only certain models. Ask a maintainer which ones."
	for _, tc := range []struct {
		name     string
		allow    []string
		want     []string
		guidance string
		accepted string
	}{
		{"future versions are left out and each model is listed once",
			[]string{`/^claude-sonnet-(5-5|5\.5|5-97|97)$/`}, []string{"claude-sonnet-5-5"}, partly, "claude-sonnet-97"},
		{"nothing listed exists yet",
			[]string{`/^claude-sonnet-97$/`}, nil, hidden, "claude-sonnet-97"},
		{"a second spelling in another entry is not a hidden entry",
			[]string{`/^claude-sonnet-5-5$/`, `/^claude-sonnet-5\.5$/`}, []string{"claude-sonnet-5-5"}, "", "claude-sonnet-5.5"},
		{"a name that starts known models is listed",
			[]string{`/^gemini-4-hydrogen/`, `/^claude-(opus|sonnet)-.*$/`}, []string{"gemini-4-hydrogen", "claude-opus-*", "claude-sonnet-*"}, "", "gemini-4-hydrogen-high"},
		{"a model line hive has no list for is listed",
			[]string{`/^(muse-ember-97\.1|gpt-oss-97b|rits\/zai-org\/glm-97)$/`}, []string{"muse-ember-97.1", "gpt-oss-97b", "rits/zai-org/glm-97"}, "", "gpt-oss-97b"},
		{"an entry that is not a regex is listed as written",
			[]string{"claude-sonnet-97*"}, []string{"claude-sonnet-97*"}, "", "claude-sonnet-97"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFullServer(t)
			hub := &srv.deps.Config.Hub
			hub.ContributeRejectUnknownModels = true
			hub.ContributeAllowModels = tc.allow
			n := srv.contributeModelNotice()
			if !slices.Equal(n.Models, tc.want) {
				t.Errorf("listed models = %q, want %q", n.Models, tc.want)
			}
			if n.ModelGuidance != tc.guidance {
				t.Errorf("guidance = %q, want %q", n.ModelGuidance, tc.guidance)
			}
			if !config.MatchesModel(tc.accepted, hub.ContributeAllowModels) {
				t.Errorf("%s is no longer admitted", tc.accepted)
			}
		})
	}
}
