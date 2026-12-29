package automerge

import (
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// An owner keeps its place when the verdict is a self-clearing transient (or
// the evaluation errored), and still loses it when the PR is really out of the
// line.
func TestPreparationKeepsOwnerTransientReasons(t *testing.T) {
	for _, reason := range []string{prstage.StageReasonMergeableUnknown, releaseInProgressStatusContext, trustedAuthorReasonLeftToContributor} {
		if !preparationKeepsOwner(reason, nil) {
			t.Errorf("reason %q released the base-preparation owner", reason)
		}
		if !preparationKeepsOwner(reason, errors.New("boom")) {
			t.Errorf("reason %q with an error released the owner", reason)
		}
	}
	for _, reason := range []string{"conflicting", "draft", "closed"} {
		if preparationKeepsOwner(reason, nil) {
			t.Errorf("reason %q kept the owner", reason)
		}
	}
}
