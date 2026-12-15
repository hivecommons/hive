package dashboard

import (
	"strings"
	"testing"
)

// TestRepoLegendGroupsStackOnLegendWidth pins #24019: the pill legend's groups
// size against the legend itself, not the window. A skin that puts Projects in
// the wide layout's ~30rem aside (Calm Hive at 1920px) kept a window-based
// three-column grid, so each ~140px group's max-content pills spilled over the
// next group's captions. The legend is its own size container and the groups
// stack below the width three pill-plus-caption columns need, at any window
// width; the window media query that could not see the aside is gone.
func TestRepoLegendGroupsStackOnLegendWidth(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		".repo-legend-v2 { container: repo-legend / inline-size; }",
		".repo-legend-v2 .repo-legend-body { display:grid; grid-template-columns:repeat(3, minmax(0, 1fr));",
		"@container repo-legend (max-width: 56rem) { .repo-legend-v2 .repo-legend-body { grid-template-columns:minmax(0, 1fr); } }",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing #24019 legend container-query rule %q", want)
		}
	}
	for _, gone := range []string{
		"@media (max-width:640px) { .repo-legend-v2 .repo-legend-body",
	} {
		if strings.Contains(html, gone) {
			t.Errorf("index.html still lays the legend out on a fixed or window-based grid: %q", gone)
		}
	}
}
