package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/redmain"
)

func TestRepoRedMainBaseReadKnobsResolvePerRepo(t *testing.T) {
	var cfg Config
	raw := []byte(`
project:
  org: acme
  repos: [a, b, c]
  red_main_cancelled_is_red: true
  red_main_settled_lookback: 40
  repo_policies:
    - repo: a
      red_main_cancelled_is_red: false
      red_main_settled_lookback: 5
    - repo: acme/b
      merge_strategy: hive-serialized
`)
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cancelled := map[string]bool{"a": false, "acme/a": false, "b": true, "c": true}
	lookback := map[string]int{"a": 5, "acme/a": 5, "b": 40, "c": 40}
	for repo, want := range cancelled {
		if got := cfg.RepoRedMainCancelledIsRed(repo); got != want {
			t.Errorf("RepoRedMainCancelledIsRed(%q) = %v, want %v", repo, got, want)
		}
		if got := cfg.RepoRedMainSettledLookback(repo); got != lookback[repo] {
			t.Errorf("RepoRedMainSettledLookback(%q) = %d, want %d", repo, got, lookback[repo])
		}
	}
	cfg.Project.RedMainCancelledIsRed = nil
	cfg.Project.RedMainSettledLookback = nil
	if cfg.RepoRedMainCancelledIsRed("c") {
		t.Error("RepoRedMainCancelledIsRed without config = true, want false (cancelled is unknown)")
	}
	if got := cfg.RepoRedMainSettledLookback("c"); got != redmain.DefaultSettledLookback || redmain.DefaultSettledLookback != 20 {
		t.Errorf("RepoRedMainSettledLookback without config = %d, want the default of 20", got)
	}
	var nilCfg *Config
	if nilCfg.RepoRedMainCancelledIsRed("a") || nilCfg.RepoRedMainSettledLookback("a") != redmain.DefaultSettledLookback {
		t.Error("nil config must resolve to the defaults")
	}
	tooDeep := 500
	if repoPolicyHasNoOverrides(RepoPolicy{Repo: "a", RedMainSettledLookback: &tooDeep}) {
		t.Error("a repo policy with only red_main_settled_lookback must count as an override")
	}
	off := false
	if repoPolicyHasNoOverrides(RepoPolicy{Repo: "a", RedMainCancelledIsRed: &off}) {
		t.Error("a repo policy with only red_main_cancelled_is_red must count as an override")
	}
	cfg.Project.RepoPolicies[0].RedMainSettledLookback = &tooDeep
	if got := cfg.RepoRedMainSettledLookback("a"); got != redmain.DefaultSettledLookback {
		t.Errorf("out-of-range lookback resolved to %d, want the default", got)
	}
}

func TestValidateRedMainSettledLookback(t *testing.T) {
	for _, ok := range []*int{nil, intPtr(1), intPtr(20), intPtr(redmain.MaxSettledLookback)} {
		if err := ValidateRedMainSettledLookback("project", ok); err != nil {
			t.Errorf("ValidateRedMainSettledLookback(%v) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []int{0, -1, redmain.MaxSettledLookback + 1} {
		err := ValidateRedMainSettledLookback(`project.repo_policies: repo "a"`, &bad)
		if err == nil || !strings.Contains(err.Error(), "invalid red_main_settled_lookback") || !strings.Contains(err.Error(), `repo "a"`) {
			t.Errorf("ValidateRedMainSettledLookback(%d) = %v, want an error naming the field and repo", bad, err)
		}
	}
}
