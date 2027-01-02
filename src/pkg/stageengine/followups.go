package stageengine

import (
	"context"
	"sync"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// followUpLocks serializes follow-up execution per Ref across every
// reconciler instance in the process. The sweeps' reconciler and the
// out-of-cycle stage-facts reconciler are separate instances that share the
// stage store but not per-Ref locks, so without this registry a webhook
// driven fact racing a sweep could both retry one journalled entry — or
// pick up an entry the other just journalled — and run a non-idempotent
// action twice (#28727). Reconcile's own instance lock is not enough: it
// lives on the reconciler, and there are two.
var followUpLocks sync.Map // Ref.Key() → *sync.Mutex

func followUpLock(key string) func() {
	m, _ := followUpLocks.LoadOrStore(key, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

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
