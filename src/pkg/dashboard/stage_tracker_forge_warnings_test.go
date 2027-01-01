package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

func TestStageTrackerForgeWarnings(t *testing.T) {
	cfg := &config.Config{Project: config.ProjectConfig{
		Org: "acme",
		RepoPolicies: []config.RepoPolicy{
			{Repo: "gitlab", Forge: config.ForgeGitLab},
		},
		WorkflowBindings: []config.WorkflowBinding{
			{Repo: "gitlab", Name: "local", Version: "1"},
		},
	}}
	items := []StageTrackerItem{
		{Repo: "acme/gitlab", Kind: "issue"},
		{Repo: "acme/github", Kind: "pr"},
		{Repo: "acme/gitlab", Kind: "pr"},
	}
	lookups := 0
	stageTrackerApplyForgeWarnings(items, cfg, func(name, version string) (*workflowmodel.Profile, error) {
		lookups++
		if name != "local" || version != "1" {
			t.Fatalf("unexpected workflow %s@%s", name, version)
		}
		return &workflowmodel.Profile{Lineage: &workflowmodel.Lineage{
			Assumptions: []workflowmodel.LineageAssumption{{
				Fact: "approvals by role", Elsewhere: "List the approvers explicitly.",
			}},
		}}, nil
	})
	if lookups != 1 {
		t.Errorf("lookups = %d, want one per bound repository", lookups)
	}
	for _, i := range []int{0, 2} {
		got := items[i].ForgeWarnings
		if len(got) != 1 || !strings.Contains(got[0], "approvals by role") ||
			!strings.Contains(got[0], "gitlab") || !strings.Contains(got[0], "List the approvers explicitly.") {
			t.Errorf("%s warnings = %q", items[i].Kind, got)
		}
	}
	if got := items[1].ForgeWarnings; len(got) != 0 {
		t.Errorf("GitHub warnings = %q, want none", got)
	}
}
