package dashboard

import (
	"strings"
	"testing"
)

// The owner does not need to know whether a Spek session is active in the top
// bar, so the always-present "idle" chip was removed along with the updater
// that drove it. renderRuns keeps its own counters; this guards against the
// chip or its dead updater creeping back.
func TestTopbarHasNoBackgroundActivityChip(t *testing.T) {
	html := indexHTML(t)
	for _, dead := range []string{
		"background-activity",
		"background-activity-text",
		"updateBackgroundActivityIndicator",
	} {
		if strings.Contains(html, dead) {
			t.Errorf("the top bar idle marker was removed, but %q is still in the dashboard", dead)
		}
	}
	if topbar := dashboardTopbarHTML(t); strings.Contains(topbar, "background-activity") {
		t.Error("the top bar still renders the background-activity chip")
	}
	// Removing the badge must not remove the runs counters it lived beside.
	for _, keep := range []string{`id="runs-sidebar-badge"`, `id="runs-summary-badge"`} {
		if !strings.Contains(html, keep) {
			t.Errorf("runs counter %q disappeared with the idle chip; only the idle chip should go", keep)
		}
	}
}
