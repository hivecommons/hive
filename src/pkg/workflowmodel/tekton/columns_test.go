package tekton

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

func tektonTestModel() *workflowmodel.Model {
	pipe := func(path string, role workflowmodel.Role, runs *workflowmodel.TektonObserve) workflowmodel.Pipeline {
		return workflowmodel.Pipeline{
			ID: workflowmodel.PipelineID(workflowmodel.SystemTekton, path), Name: path,
			System: workflowmodel.SystemTekton, Path: path, Role: role, TektonRuns: runs,
		}
	}
	observed := &workflowmodel.TektonObserve{InCluster: true, Namespace: "ci", LabelSelector: "tekton.dev/pipeline=release"}
	// A PaC pipeline shared by push and tag runs binds both main-ci and
	// release (BindingRoles); a library pipeline with no trigger binds
	// nowhere; a Tekton pipeline without a tektonRuns block is not
	// observed.
	shared := pipe("tekton/pac-shared.yaml", workflowmodel.RolePushVerify, observed)
	shared.Triggers = []workflowmodel.Trigger{
		{Event: "push", Branches: []string{"main"}},
		{Event: "push", Tags: []string{"v*"}},
	}
	return workflowmodel.Bind(workflowmodel.Scope{Forge: "github", Repository: "o/r"}, []workflowmodel.Pipeline{
		shared,
		pipe("tekton/catalog/task.yaml", workflowmodel.RoleOther, observed),
		pipe("tekton/unobserved.yaml", workflowmodel.RoleRelease, nil),
		{ID: workflowmodel.PipelineID(workflowmodel.SystemGitHubActions, ".github/workflows/main.yml"),
			Name: "main", System: workflowmodel.SystemGitHubActions, Path: ".github/workflows/main.yml", Role: workflowmodel.RolePushVerify},
	}, nil, workflowmodel.Coverage{})
}

// The columns follow the model's chain, and only a Tekton pipeline with a
// tektonRuns block that a post-merge state binds reports into one.
func TestPostMergeColumnsChainAndFilter(t *testing.T) {
	m := tektonTestModel()
	got := PostMergeColumns(m)
	// pac-shared binds main-ci and release (its push and tag triggers);
	// the catalog library binds nowhere; unobserved has no tektonRuns.
	want := []PostMergeColumn{
		{ID: "main-ci", Pipelines: []workflowmodel.Pipeline{*m.Pipeline(workflowmodel.PipelineID(workflowmodel.SystemTekton, "tekton/pac-shared.yaml"))}},
		{ID: "release", Pipelines: []workflowmodel.Pipeline{*m.Pipeline(workflowmodel.PipelineID(workflowmodel.SystemTekton, "tekton/pac-shared.yaml"))}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].ID != want[i].ID || !reflect.DeepEqual(got[i].Pipelines, want[i].Pipelines) {
			t.Fatalf("column %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	if PostMergeColumns(nil) != nil {
		t.Fatal("nil model has no Tekton columns")
	}
}
