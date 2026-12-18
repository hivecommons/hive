package spektacular

import (
	"testing"

	"github.com/hivecommons/hive/pkg/planengine"
)

// TestAliasesMatchPlanengine pins the type parity: the pkg/spektacular names
// are aliases, so values flow between the two packages without conversion.
func TestAliasesMatchPlanengine(t *testing.T) {
	var _ planengine.ArtifactStatus = ArtifactStatus{}
	var _ planengine.Plan = Plan{Tasks: []PlanTask{{Ref: "T1"}}}
	var _ planengine.DocumentStatus = DocumentFinal
	var _ error = (*planengine.NotFoundError)(&NotFoundError{})
	var _ error = (*planengine.VerbError)(&VerbError{})
	var _ error = (*planengine.ContractError)(&ContractError{})
	var _ error = (*planengine.WorkDirError)(&WorkDirError{})
	var _ error = (*planengine.PlanImportError)(&PlanImportError{})
	if DocumentStale != planengine.DocumentStale || DocumentSuperseded != planengine.DocumentSuperseded ||
		DocumentArchived != planengine.DocumentArchived || DocumentDraft != planengine.DocumentDraft {
		t.Fatal("document status constants diverged from planengine")
	}
}
