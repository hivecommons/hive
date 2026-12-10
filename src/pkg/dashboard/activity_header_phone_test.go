package dashboard

import (
	"strings"
	"testing"
)

// TestActivityMonitorHeaderFitsPhone guards hivecommons/hive#22815: at 390px
// the activity monitor's title row ran 452px wide in a 340px header, so the
// ⛶ and 📺 tools sat off screen, and the fixed usage gauges covered ⚙ and ⧉.
// Below 480px the pop out, full screen and display tools fold into one
// disclosure, the title shrinks and ellipsizes beside its count, the empty
// badge / action spans drop out, and the usage gauges hide.
func TestActivityMonitorHeaderFitsPhone(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`<span class="ham-header-tools" data-ham-tools-open="false">`,
		`id="activity-monitor-tools" data-action="toggleStageTrackerTools"`,
		`<span class="ham-tools-menu" id="activity-monitor-tools-menu"`,
		"#activity-monitor-section .ham-tools-toggle { display: inline-flex; }",
		`body .ham-tools-menu[data-ham-tools-open="true"] { display: flex; }`,
		"#activity-monitor-section .dash-card-title-text { display: inline-flex; align-items: center; gap: var(--sp-2); flex: 0 1 auto; min-width: 0; overflow: hidden; }",
		"#activity-monitor-section .dash-card-header > :is(.dash-card-badges, .dash-card-actions):empty { display: none; }",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("static/index.html is missing the phone header rule %q", want)
		}
	}
	i := strings.Index(html, "#activity-monitor-section .ham-tools-toggle { display: inline-flex; }")
	if i < 0 || !strings.Contains(html[max(0, i-400):i], "@media (max-width: 480px)") {
		t.Error("the activity monitor header disclosure rule must sit inside @media (max-width: 480px)")
	}
	if !strings.Contains(html, "@media (max-width: 480px) {\n      .usage-mini { display: none; }") {
		t.Error("the usage gauges (.usage-mini) must hide below 480px so they do not cover header controls")
	}
	// The wrap-only fix this test first pinned is gone: the title shares its
	// line with the controls and the three tools live in the disclosure.
	if strings.Contains(html, "#activity-monitor-section .dash-card-title { flex: 1 1 auto; flex-wrap: wrap;") {
		t.Error("the header must not wrap the controls onto a second line; the tools fold into the disclosure")
	}
}
