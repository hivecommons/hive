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
		"#activity-monitor-section .dash-card-title { flex: 1 1 auto; flex-wrap: wrap;",
		"#activity-monitor-section .dash-card-title-text { flex: 1 1 100%; min-width: 0; overflow: hidden; text-overflow: ellipsis;",
		"#activity-monitor-section .dash-card-header > :is(.dash-card-badges, .dash-card-actions):empty { display: none; }",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("static/index.html is missing the phone header rule %q", want)
		}
	}
	i := strings.Index(html, "#activity-monitor-section .dash-card-title { flex: 1 1 auto;")
	if i < 0 || !strings.Contains(html[max(0, i-200):i], "@media (max-width: 480px)") {
		t.Error("the activity monitor header wrap rule must sit inside @media (max-width: 480px)")
	}
	if !strings.Contains(html, "@media (max-width: 480px) {\n      .usage-mini { display: none; }") {
		t.Error("the usage gauges (.usage-mini) must hide below 480px so they do not cover header controls")
	}
}
