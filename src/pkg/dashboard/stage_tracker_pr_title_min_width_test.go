package dashboard

import (
	"strings"
	"testing"
)

// TestStageTrackerPRTitleKeepsAMinimumWidth guards the title line after the
// title moved onto its own full-width row (hivecommons/hive#23972): a crowded
// chip cluster used to leave the title a sliver, and overflow-wrap: anywhere
// split words mid-word. The title now rides .ham-row-title, a full-width
// truncating line, and the inline title span never breaks a word; the
// linked-PR ref keeps its own minimum width.
func TestStageTrackerPRTitleKeepsAMinimumWidth(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		".ham-head-cols .ham-seg.ham-head-pr > .ham-pr-line > .ham-pr-ref { flex: 1 1 0; min-width: min(100%, 12em); }",
		".ham-row-title { grid-column: 1 / -1; grid-row: 2; display: block; min-width: 0; max-width: 100%; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; overflow-wrap: normal; word-break: normal; line-height: 1.3; }",
		".ham-row-title > .ham-title { display: inline; flex: none; min-width: 0; max-width: none; white-space: nowrap; overflow: visible; text-overflow: clip; overflow-wrap: normal; word-break: normal; }",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("PR title full-width line missing %q", want)
		}
	}
	if strings.Contains(html, ".ham-head-pr > .ham-pr-line > .ham-pr-ref { flex: 1 1 0; min-width: 0; }") {
		t.Fatal("the PR ref inside a PR line must not shrink to zero width")
	}
}
