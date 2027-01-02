package tekton

import (
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Post-merge Tekton columns (hivecommons/hive#28725).
//
// The GitHub Actions observer resolves the columns its workflows report
// into (githubactions.PostMergeColumns); this is the Tekton counterpart.
// A Tekton pipeline reports into a post-merge state's column when the
// state binds it and the pipeline carries a tektonRuns block naming where
// its PipelineRuns live. A pipeline without the block is simply not
// observed — hive never guesses a cluster, namespace or selector.

// PostMergeColumn is one post-merge column of a model and the Tekton
// pipelines whose PipelineRuns report into it, in chain order.
type PostMergeColumn struct {
	// ID is the state id the column resolves (main-ci, release, deploy…).
	ID string
	// Pipelines are the Tekton pipelines bound into the state that carry
	// a tektonRuns block.
	Pipelines []workflowmodel.Pipeline
}

// PostMergeColumns returns the model's post-merge columns that Tekton
// pipelines report into, in chain order. A state counts when it is
// ingested, follows the merge (it is not the pre-merge CI state) and
// binds at least one Tekton pipeline with a tektonRuns block.
func PostMergeColumns(m *workflowmodel.Model) []PostMergeColumn {
	if m == nil {
		return nil
	}
	var out []PostMergeColumn
	for _, s := range m.Spec.States {
		if s.Origin != workflowmodel.OriginIngested || s.ID == workflowmodel.StateCI || len(s.Pipelines) == 0 {
			continue
		}
		var pipes []workflowmodel.Pipeline
		for _, id := range s.Pipelines {
			p := m.Pipeline(id)
			if p == nil || p.System != workflowmodel.SystemTekton || p.TektonRuns == nil {
				continue
			}
			pipes = append(pipes, *p)
		}
		if len(pipes) > 0 {
			out = append(out, PostMergeColumn{ID: s.ID, Pipelines: pipes})
		}
	}
	return out
}
