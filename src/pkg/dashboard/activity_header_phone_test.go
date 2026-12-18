package dashboard

import (
	"strings"
	"testing"
)

// TestActivityMonitorHeaderFitsPhone guards hivecommons/hive#22815: at 390px
// the activity monitor's title row ran 452px wide in a 340px header, so the
// ⛶ and 📺 tools sat off screen, and the fixed usage gauges covered ⚙ and ⧉.
// Below 480px the title row wraps its controls and the usage gauges hide.
func TestActivityMonitorHeaderFitsPhone(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"#activity-monitor-section .dash-card-title { flex: 1 1 auto; flex-wrap: nowrap; align-items: center; row-gap: 0; min-width: 0; }",
		"#activity-monitor-section .dash-card-title-text { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;",
		"#activity-monitor-section .dash-card-header > :is(.dash-card-badges, .dash-card-actions):empty { display: none; }",
		"#activity-monitor-section .ham-header-more { display: inline-flex; }",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("static/index.html is missing the phone header rule %q", want)
		}
	}
	i := strings.Index(html, "#activity-monitor-section .dash-card-title { flex: 1 1 auto;")
	if i < 0 || !strings.Contains(html[max(0, i-400):i], "@media (max-width: 640px), ((pointer: coarse) and (max-width: 820px))") {
		t.Error("the activity monitor header rule must sit inside the phone/tablet tier query")
	}
	if !strings.Contains(html, "@media (max-width: 480px) {\n      .usage-mini { display: none; }") {
		t.Error("the usage gauges (.usage-mini) must hide below 480px so they do not cover header controls")
	}
}
