package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestApplyJiraWorkSourcePatchRepos(t *testing.T) {
	j := config.JiraSourceConfig{Repo: "org/default"}
	rules := []config.JiraRepoRuleConfig{{Component: " Edge ", Repo: " org/edge "}}
	applyJiraWorkSourcePatch(&j, &workSourceJiraPatch{Repos: &rules})
	if len(j.Repos) != 1 || j.Repos[0].Component != "Edge" || j.Repos[0].Repo != "org/edge" {
		t.Fatalf("Repos = %+v", j.Repos)
	}
	applyJiraWorkSourcePatch(&j, &workSourceJiraPatch{})
	if len(j.Repos) != 1 {
		t.Fatalf("patch without repos changed them: %+v", j.Repos)
	}
	empty := []config.JiraRepoRuleConfig{}
	applyJiraWorkSourcePatch(&j, &workSourceJiraPatch{Repos: &empty})
	if len(j.Repos) != 0 {
		t.Fatalf("empty repos did not clear: %+v", j.Repos)
	}
}

func TestValidateJiraRepoRules(t *testing.T) {
	cases := []struct {
		rule config.JiraRepoRuleConfig
		ok   bool
	}{
		{config.JiraRepoRuleConfig{Component: "Edge", Repo: "org/edge"}, true},
		{config.JiraRepoRuleConfig{Label: "hive", Repo: "org/edge"}, true},
		{config.JiraRepoRuleConfig{Repo: "org/edge"}, false},
		{config.JiraRepoRuleConfig{Component: "Edge", Repo: "edge"}, false},
		{config.JiraRepoRuleConfig{Component: "Edge", Repo: "../.."}, false},
		{config.JiraRepoRuleConfig{Component: "Edge", Repo: "org/."}, false},
		{config.JiraRepoRuleConfig{Component: "Edge", Repo: "org/.github"}, true},
	}
	for _, c := range cases {
		if got := validateJiraRepoRules([]config.JiraRepoRuleConfig{c.rule}) == ""; got != c.ok {
			t.Errorf("%+v: ok = %v, want %v", c.rule, got, c.ok)
		}
	}
}
