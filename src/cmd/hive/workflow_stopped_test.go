package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// stoppedHive has one repository on a workflow that does not compile, one on a
// workflow that was never saved, one on a sound copy of hive-default and one
// with no binding. The catalogue file is damaged as well.
func stoppedHive(t *testing.T) *config.Config {
	t.Helper()
	root := t.TempDir()
	t.Setenv(wfstore.EnvRoot, root)
	st := wfstore.Open(root)
	for name, broken := range map[string]bool{"broken-fixture": true, "sound-fixture": false} {
		m := hivedefault.Generate()
		m.Metadata.Name = name
		if broken {
			m.Spec.Agents[0].States = []string{"no-such-state"}
		}
		if e, err := st.Save(m, "test", time.Unix(0, 0)); err != nil || e.Compiled == broken {
			t.Fatalf("%s: %+v %v", name, e, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, wfstore.Subdir, wfstore.IndexFile), []byte("{damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: config.ProjectConfig{Org: "acme"}}
	cfg.Workflow.SetEnabled(true)
	for repo, name := range map[string]string{"broken": "broken-fixture", "gone": "never-saved", "sound": "sound-fixture"} {
		if _, err := cfg.SetWorkflowBinding(repo, name, hivedefault.Version); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func stoppedLookup(cfg *config.Config) func(owner, repo string) *workflowmodel.Profile {
	return stageEngineWorkflowFor(cfg, wfstore.Open(wfstore.Root("")), discardLogger())
}

// A workflow that cannot be used stops its own repository: nothing there is
// staged or handed out under hive-default. Every other repository, on
// hive-default or on a workflow of its own, carries on.
func TestUnusableWorkflowStopsItsOwnRepositoryOnly(t *testing.T) {
	lookup := stoppedLookup(stoppedHive(t))
	derive := stageengine.DeriveForRepo(lookup, github.IssueDeriver())
	client := github.NewClient("", "acme", []string{"broken", "gone", "sound", "unbound"}, discardLogger(), "")
	client.SetStageWorkflowFor(lookup)

	for repo, stopped := range map[string]bool{"broken": true, "gone": true, "unbound": false, "sound": false} {
		d := derive.Derive(stageengine.Facts{
			Ref: stageengine.Ref{Owner: "acme", Repo: repo, Number: 1, Kind: stagelabels.IssueItem}, Open: true,
			Issue: &stageengine.IssueFacts{Bucket: stageengine.BucketActionable},
		})
		if d.Abstain != stopped || (stopped && !strings.Contains(d.Reason, "is stopped")) {
			t.Errorf("%s: stage %s abstain %v (%s), want stopped %v", repo, d.Stage, d.Abstain, d.Reason, stopped)
		}
		if got := client.WorkflowStopped(repo); got != stopped {
			t.Errorf("%s: WorkflowStopped = %v", repo, got)
		}
	}

	items := []github.Issue{{Repo: "broken", Number: 1}, {Repo: "acme/gone", Number: 1}, {Repo: "unbound", Number: 1}}
	out, withheld := scheduler.WithholdWorkflowOwned(&github.ActionableResult{
		Issues: github.IssueResultFromItems(items),
		PRs:    github.PRResult{Count: 1, Items: []github.PullRequest{{Repo: "broken", Number: 2}}},
	}, client)
	if withheld != 3 || len(out.Issues.Items) != 1 || out.Issues.Items[0].Repo != "unbound" {
		t.Errorf("withheld %d, offered %+v", withheld, out.Issues.Items)
	}
}

// hive-default moves with the hive, so a binding that names an older version of
// it is still hive-default and never stops.
func TestBindingToAnotherHiveDefaultVersionIsHiveDefault(t *testing.T) {
	cfg := stoppedHive(t)
	if _, err := cfg.SetWorkflowBinding("unbound", hivedefault.Name, "0"); err != nil {
		t.Fatal(err)
	}
	if p := stoppedLookup(cfg)("acme", "unbound"); p != nil {
		t.Fatalf("resolved %s@%s, stopped %q", p.Name, p.Version, p.Stopped())
	}
}
