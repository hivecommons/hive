package hub

import (
	"strings"
	"testing"
)

// TestDashboardSkinWidgetsHonorHidden pins the CSS that keeps the skin picker
// closed on load and anchored under the Change button. An author display rule
// beats the built-in [hidden] rule, so each flex class needs its own override.
func TestDashboardSkinWidgetsHonorHidden(t *testing.T) {
	for _, rule := range []string{
		".hub-skins-section[hidden]",
		".hub-skin-picker[hidden]",
		".hub-skin-jam[hidden]",
		".hub-skin-week[hidden]",
		".hub-settings-popover[hidden]",
	} {
		if !strings.Contains(dashboardHTML, rule) {
			t.Errorf("dashboard.html missing %s { display: none } override", rule)
		}
	}
	// The picker now lives inside the settings popover and expands inline
	// under the collapsible Skins header, so it no longer anchors absolutely.
	if !strings.Contains(dashboardHTML, ".hub-skin-picker { margin-top: var(--sp-1);") {
		t.Error("dashboard.html .hub-skin-picker must expand inline inside the settings popover")
	}
}
