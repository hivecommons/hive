package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestMergeTrainStackConfig(t *testing.T) {
	var off MergeTrainAutoMergeConfig
	if _, ok := off.Stack.Find("acme/widget"); ok || off.Validate() != nil {
		t.Fatal("unset must be off and valid")
	}
	var cfg MergeTrainAutoMergeConfig
	raw := `
stack:
  repos:
    - repo: Acme/Widget
      required_checks: [build, "test (1/2)"]
      depth: 5
    - repo: acme/other
      required_checks: [build]
`
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil || cfg.Validate() != nil {
		t.Fatalf("%v %v", err, cfg.Validate())
	}
	s := cfg.Stack
	widget, ok := s.Find("acme/widget")
	other, _ := s.Find("acme/other")
	if !ok || len(widget.RequiredChecks) != 2 || s.EffectiveDepth(widget) != 5 || s.EffectiveDepth(other) != DefaultMergeTrainStackDepth {
		t.Fatalf("widget %+v other %+v", widget, other)
	}
	if s.EffectiveMaxPerRepo() != 1 || s.EffectiveProofTimeout() != 90*time.Minute || s.EffectiveCheckEvery() != 3*time.Minute || s.RerunFailed {
		t.Fatalf("defaults of %+v", s)
	}
	if _, ok := s.Find("acme/unlisted"); ok {
		t.Fatal("an unlisted repository is in")
	}

	entry := func(repo string, checks ...string) MergeTrainStackConfig {
		return MergeTrainStackConfig{Repos: []MergeTrainStackRepo{{Repo: repo, RequiredChecks: checks}}}
	}
	twice := entry("a/b", "c")
	twice.Repos = append(twice.Repos, MergeTrainStackRepo{Repo: "A/B", RequiredChecks: []string{"c"}})
	for want, bad := range map[string]MergeTrainStackConfig{
		"owner/repo":     entry("widget", "build"),
		"at least one":   entry("a/b"),
		"empty name":     entry("a/b", " "),
		"twice":          twice,
		"stack.depth":    {Depth: -1},
		"max_per_repo":   {MaxPerRepo: -1},
		"proof_timeout":  {ProofTimeout: "soon"},
		"check_every":    {CheckEvery: "0s"},
		"repos[0].depth": {Repos: []MergeTrainStackRepo{{Repo: "a/b", RequiredChecks: []string{"c"}, Depth: -1}}},
	} {
		if err := (MergeTrainAutoMergeConfig{Stack: bad}).Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error naming %q, got %v", want, err)
		}
	}
}
