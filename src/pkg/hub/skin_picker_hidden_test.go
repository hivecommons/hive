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
		".hub-skin-card[hidden]",
		".hub-skin-picker[hidden]",
		".hub-skin-jam[hidden]",
		".hub-skin-week[hidden]",
	} {
		if !strings.Contains(dashboardHTML, rule) {
			t.Errorf("dashboard.html missing %s { display: none } override", rule)
		}
	}
	if !strings.Contains(dashboardHTML, "position: absolute; top: 100%; left: 0;") {
		t.Error("dashboard.html .hub-skin-picker must set top: 100%; left: 0 so it drops below the card")
	}
}
