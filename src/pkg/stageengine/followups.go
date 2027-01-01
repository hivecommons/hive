package stageengine

import (
	"context"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// FollowUpRequest is one already-journalled transition action. Run false is
// the workflow rollback mode: the adapter logs it but must not write.
type FollowUpRequest struct {
	Ref      Ref
	Workflow string
	From     string
	To       string
	Effect   workflowmodel.Effect
	Run      bool
}

// FollowUpWriter is the forge adapter's bounded action executor.
type FollowUpWriter interface {
	ApplyWorkflowFollowUp(context.Context, FollowUpRequest) (FollowUpResult, error)
}

// FollowUpResult says whether the write changed forge state that can feed a
// later derivation. The stage store records it after the admitted write.
//
// Held reports that the write-back gate refused the action below the
// repository's ACMM level: the action was journalled and logged but never
// ran, which is the issue's "logged and not run" cap
// (hivecommons/hive#28727). Without it a held action is indistinguishable
// from one that ran.
type FollowUpResult struct {
	Changed bool
	Held    bool
}
