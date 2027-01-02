package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

func TestStageEngineWorkflowFor(t *testing.T) {
	if stageEngineWorkflowFor(nil, nil, nil) != nil {
		t.Fatal("nil inputs")
	}
	st := wfstore.Open(t.TempDir())
	b, err := os.ReadFile("../../pkg/workflowmodel/testdata/models/techdocs.json")
	if err != nil {
		t.Fatal(err)
	}
	var m workflowmodel.Model
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(&m, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: config.ProjectConfig{Org: "cncf"}}
	if _, err := cfg.SetWorkflowBinding("techdocs", "cncf-techdocs", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.SetWorkflowBinding("ghost", "nope", "1"); err != nil {
		t.Fatal(err)
	}
	lookup := stageEngineWorkflowFor(cfg, st, discardLogger())

	// Binding turned the workflow on (hivecommons/hive#28680); the
	// explicit false is the emergency stop.
	cfg.Workflow.SetEnabled(false)
	if lookup("cncf", "techdocs") != nil {
		t.Fatal("emergency stop must resolve nothing")
	}
	cfg.Workflow.SetEnabled(true)
	if p := lookup("cncf", "techdocs"); p == nil || p.Name != "cncf-techdocs" {
		t.Fatalf("%+v", p)
	}
	if lookup("", "techdocs") == nil {
		t.Fatal("bare repo should qualify with the org")
	}
	if lookup("cncf", "other") != nil {
		t.Fatal("unbound repo resolved a model")
	}
	// Twice: the second call exercises the warn-once path.
	for i := 0; i < 2; i++ {
		if lookup("cncf", "ghost").Stopped() == "" {
			t.Fatal("missing model must stop its repository")
		}
	}
	if _, err := cfg.SetWorkflowBinding("techdocs", "", ""); err != nil {
		t.Fatal(err)
	}
	if lookup("cncf", "techdocs") != nil {
		t.Fatal("unbinding must take effect live")
	}
}

// A workflow that names a role policy the hive does not have must not run
// (hivecommons/hive#28663): the repository is stopped, like any other
// unusable binding, not silently run on the hive's own policies.
func TestStageEngineWorkflowForRefusesMissingRolePolicy(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	b, err := os.ReadFile("../../pkg/workflowmodel/testdata/models/techdocs.json")
	if err != nil {
		t.Fatal(err)
	}
	var m workflowmodel.Model
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	m.Spec.RolePolicies = workflowmodel.RolePolicySpec{Policies: map[string]string{
		"scanner": "scanner-advisory.md",
	}}
	m.Metadata.Name = "has-policies"
	if _, err := st.Save(&m, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	m.Spec.RolePolicies = workflowmodel.RolePolicySpec{Policies: map[string]string{
		"scanner": "no-such-policy-28663.md",
	}}
	m.Metadata.Name = "missing-policy"
	if _, err := st.Save(&m, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: config.ProjectConfig{Org: "cncf"}}
	if _, err := cfg.SetWorkflowBinding("techdocs", "has-policies", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.SetWorkflowBinding("ghost", "missing-policy", "1"); err != nil {
		t.Fatal(err)
	}
	lookup := stageEngineWorkflowFor(cfg, st, discardLogger())

	// A named policy the hive has runs.
	if p := lookup("cncf", "techdocs"); p == nil || p.Stopped() != "" {
		t.Fatalf("a workflow naming a policy the hive has must run: %+v", p)
	}
	// A named policy the hive does not have stops the repository, twice
	// for the warn-once path.
	for i := 0; i < 2; i++ {
		if p := lookup("cncf", "ghost"); p == nil || p.Stopped() == "" {
			t.Fatalf("a workflow naming a missing policy must stop its repository: %+v", p)
		}
	}
	// Taking the names out runs again.
	m.Spec.RolePolicies = workflowmodel.RolePolicySpec{}
	if _, err := st.Save(&m, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := lookup("cncf", "ghost"); p == nil || p.Stopped() != "" {
		t.Fatalf("a workflow that names no policy must run: %+v", p)
	}
}
