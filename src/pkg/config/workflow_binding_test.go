package config

import (
	"strings"
	"testing"
)

func TestWorkflowBindings(t *testing.T) {
	var nilCfg *Config
	if _, ok := nilCfg.WorkflowBindingFor("x"); ok {
		t.Fatal("nil config bound")
	}
	if _, err := nilCfg.SetWorkflowBinding("x", "a", "1"); err == nil {
		t.Fatal("nil config set")
	}
	c := &Config{Project: ProjectConfig{Org: "hivecommons"}}
	if _, ok := c.WorkflowBindingFor(""); ok {
		t.Fatal("empty repo bound")
	}
	if _, err := c.SetWorkflowBinding(" ", "a", "1"); err == nil {
		t.Fatal("empty repo accepted")
	}
	if _, err := c.SetWorkflowBinding("docs", "a", ""); err == nil {
		t.Fatal("missing version accepted")
	}
	changed, err := c.SetWorkflowBinding("docs", "cncf-techdocs", "1")
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	b, ok := c.WorkflowBindingFor("HiveCommons/Docs")
	if !ok || b.Key() != "cncf-techdocs@1" {
		t.Fatalf("%+v %v", b, ok)
	}
	if changed, _ := c.SetWorkflowBinding("hivecommons/docs", "cncf-techdocs", "1"); changed {
		t.Fatal("same binding reported changed")
	}
	if changed, _ := c.SetWorkflowBinding("docs", "cncf-techdocs", "2"); !changed || len(c.Project.WorkflowBindings) != 1 {
		t.Fatalf("%+v", c.Project.WorkflowBindings)
	}
	if changed, _ := c.SetWorkflowBinding("other", "", ""); changed {
		t.Fatal("unbinding an unbound repo changed")
	}
	if changed, _ := c.SetWorkflowBinding("docs", "", ""); !changed || len(c.Project.WorkflowBindings) != 0 {
		t.Fatalf("%+v", c.Project.WorkflowBindings)
	}
}

func TestValidateWorkflowBindings(t *testing.T) {
	cases := []struct {
		bs   []WorkflowBinding
		want string
	}{
		{nil, ""},
		{[]WorkflowBinding{{Repo: "a", Name: "m", Version: "1"}}, ""},
		{[]WorkflowBinding{{Name: "m", Version: "1"}}, "repo is required"},
		// A binding without a name or version is unusable, not invalid: it
		// stops its own repository (the stage engine treats it like a
		// workflow that does not compile, hivecommons/hive#28652) instead of
		// failing the whole config (hivecommons/hive#28666).
		{[]WorkflowBinding{{Repo: "a"}}, ""},
		{[]WorkflowBinding{{Repo: "a", Name: "m"}}, ""},
		{[]WorkflowBinding{{Repo: "a", Version: "1"}}, ""},
		{[]WorkflowBinding{{Repo: "a", Name: "m", Version: "1"}, {Repo: "A", Name: "n", Version: "1"}}, "bound twice"},
	}
	for _, tc := range cases {
		err := validateWorkflowBindings(tc.bs)
		if tc.want == "" && err != nil {
			t.Fatalf("%+v: %v", tc.bs, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%+v: %v", tc.bs, err)
		}
	}
}

// A binding without a name or version must not fail the whole config: a
// reload is accepted and a restart starts, for every repository
// (hivecommons/hive#28666).
func TestValidateAcceptsUnusableWorkflowBinding(t *testing.T) {
	c := &Config{
		Project: ProjectConfig{Org: "hivecommons"},
		GitHub:  GitHubConfig{Token: "t"},
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
			"scanner": {Enabled: true, Backend: "claude"},
		}},
	}
	c.Project.WorkflowBindings = []WorkflowBinding{
		{Repo: "docs", Name: "cncf-techdocs", Version: "1"},
		{Repo: "broken"},             // no name or version
		{Repo: "draft", Name: "wip"}, // a name with no version
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("an unusable binding failed the whole config: %v", err)
	}
	// What cannot be attributed to one repository still fails.
	c.Project.WorkflowBindings = append(c.Project.WorkflowBindings, WorkflowBinding{Name: "m", Version: "1"})
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "repo is required") {
		t.Fatalf("a binding with no repo = %v", err)
	}
}
