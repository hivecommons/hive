package dashboard

import (
	"strings"
	"testing"
)

// The model name on a Live activity line is in the hive's amber, so it stands
// out from the grey text around it.
func TestLiveActivityModelNameIsHighlighted(t *testing.T) {
	const rule = ".cc-loadout-model{color:var(--cc-amber);font-weight:600}"
	if !strings.Contains(renderContributePage(t), rule) {
		t.Fatalf("the page has no %q rule, so the model name on a Live activity line is plain grey", rule)
	}
}
