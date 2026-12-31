package dashboard

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// TestCopilotPinnedCLIModelsMatchCrux detects IDs missing on either side.
// Canonicalization alone cannot do this because it passes unknown IDs through.
func TestCopilotPinnedCLIModelsMatchCrux(t *testing.T) {
	cruxIDs := crux.CopilotModelAliasTargets()
	var pickerIDs []string
	for _, id := range copilotPinnedCLIModels {
		if id != copilotAutoModel {
			pickerIDs = append(pickerIDs, id)
		}
	}
	slices.Sort(cruxIDs)
	slices.Sort(pickerIDs)
	if !slices.Equal(pickerIDs, cruxIDs) {
		t.Errorf("copilotPinnedCLIModels (excluding auto) = %q; copilotCLIAcceptedModels = %q", pickerIDs, cruxIDs)
	}
}
