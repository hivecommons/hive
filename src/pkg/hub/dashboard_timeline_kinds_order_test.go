package hub

import (
	"regexp"
	"strings"
	"testing"
)

// The first script block ends by calling init(), whose cached first paint
// (paintCachedHives -> renderHives -> healthBadge -> hoverEventRows) reads
// TIMELINE_KINDS. A var declared in a later script block does not exist yet
// at that point, so the cached render threw ReferenceError and always fell
// back to the network (#20460). The declaration must sit in the same block
// as hoverEventRows, or in an earlier one.
func TestDashboardTimelineKindsDefinedBeforeHoverEventRows(t *testing.T) {
	decl := regexp.MustCompile(`(?m)^ {4}var TIMELINE_KINDS\b`)
	declBlock, useBlock := -1, -1
	for i, block := range dashboardScriptBlocks(t) {
		if declBlock < 0 && decl.MatchString(block) {
			declBlock = i
		}
		if useBlock < 0 && strings.Contains(block, "function hoverEventRows(") {
			useBlock = i
		}
	}
	if useBlock < 0 {
		t.Fatal("function hoverEventRows not found in any dashboard script block")
	}
	if declBlock < 0 {
		t.Fatal("var TIMELINE_KINDS is not declared at top level of any dashboard script block")
	}
	if declBlock > useBlock {
		t.Errorf("var TIMELINE_KINDS is declared in script block %d, after hoverEventRows in block %d; "+
			"the cached render in init() throws ReferenceError before the later block runs", declBlock, useBlock)
	}
}
