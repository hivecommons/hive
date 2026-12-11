package skin

import (
	"slices"
	"strings"
)

// widgets.go is the Go mirror of the browser widget registry
// (static-src/js/widgets.js, RFC #22969 S-13). The registry is the one list
// of widgets a skin may configure; the browser renders from it and Validate
// checks chart kinds against it, so the two copies must say the same thing.
// TestWidgetRegistryMatchesJS (widgets_test.go) fails on drift, the same way
// TestTrackerViewSharedAssetCompat pins the tracker-view shared asset.

// ChartKindNames are the chart kinds js/charts.js renders (RFC #22969
// S-12, plus table): the same list as chartKinds in skin.go, exposed for
// the registry drift test and the widget-registry consumers. A skin may
// only ask a widget for one of these, and only for one the widget lists in
// Charts; Validate checks the kind against chartKinds and the compile and
// the browser registry check the per-widget list.
var ChartKindNames = chartKinds

// WidgetDef describes one dashboard widget the skin system knows about.
type WidgetDef struct {
	// ID is the stable widget id a skin addresses, "section.widget".
	ID string
	// Section is the dashboard section id the widget renders in.
	Section string
	// Data names the shape the widget feeds hiveChart: series, tiles, gauge
	// or none (a widget with no chart of its own).
	Data string
	// Charts lists the chart kinds a skin may switch this widget to.
	Charts []string
	// DefaultChart is the widget's own chart kind: what renders when a skin
	// does not override it (today, the widget's hand-tuned renderer).
	DefaultChart string
	// Sizes are the widget footprint sizes the skin may pick.
	Sizes []string
}

// widgetDefs mirrors the hiveRegisterWidget calls in static-src/js/widgets.js.
// Keep the two lists in the same order; the drift test compares entry by
// entry so a reordering on either side fails loudly.
var widgetDefs = []WidgetDef{
	{"overview.kpis", "overview-section", "tiles", []string{"number"}, "number", []string{"s", "m", "l"}},
	{"throughput.trend", "pr-throughput-section", "series", []string{"area", "line", "bars", "step", "sparkline", "stacked-bar"}, "area", []string{"s", "m", "l"}},
	{"throughput.metric-sparks", "pr-throughput-section", "series", []string{"sparkline", "line", "area", "bars", "step"}, "sparkline", []string{"s", "m"}},
	{"cost.trend", "cost-panel", "series", []string{"area", "line", "bars", "step", "sparkline"}, "area", []string{"s", "m", "l"}},
	{"cost.mini", "cost-panel", "series", []string{"sparkline", "line", "area", "bars"}, "sparkline", []string{"s"}},
	{"budget.history", "cost-panel", "series", []string{"bars", "line", "area", "step", "sparkline"}, "bars", []string{"s", "m", "l"}},
	{"budget.window", "cost-panel", "gauge", []string{"bar", "arc", "number"}, "bar", []string{"s", "m"}},
	{"subscription.gauge", "overview-section", "gauge", []string{"arc", "number", "bar"}, "arc", []string{"s", "m"}},
	{"history.sparklines", "governor", "series", []string{"sparkline", "line", "area", "bars", "step"}, "sparkline", []string{"s", "m"}},
	{"tokens.by-backend", "token-panel", "series", []string{"bar", "donut", "treemap", "stacked-bar", "heat-strip"}, "bar", []string{"s", "m", "l"}},
	{"compliance.trend", "audit-section", "series", []string{"heat-strip", "bars", "sparkline", "line"}, "heat-strip", []string{"s", "m"}},
	{"evidence.sentinel", "evidence-section", "series", []string{"sparkline", "line", "area", "bars", "step"}, "sparkline", []string{"s", "m"}},
	{"watchdog.activity", "agents-section", "series", []string{"sparkline", "line", "area", "bars", "step"}, "sparkline", []string{"s", "m"}},
	{"agents.cards", "agents-section", "none", nil, "", []string{"s", "m", "l"}},
	{"tracker.rows", "activity-monitor-section", "none", nil, "", []string{"s", "m", "l"}},
	{"people.graph", "contributors-section", "none", nil, "", []string{"s", "m", "l"}},
}

// Widgets returns every widget definition, in registry order.
func Widgets() []WidgetDef {
	return slices.Clone(widgetDefs)
}

// WidgetByID looks a widget up by id. (The name avoids the Widget document
// type in skin.go.)
func WidgetByID(id string) (WidgetDef, bool) {
	for _, def := range widgetDefs {
		if def.ID == id {
			return def, true
		}
	}
	return WidgetDef{}, false
}

// SectionTemplate is the dashboard's template section order, mirroring
// DASHBOARD_LAYOUT_TEMPLATE.main in static-src/js/layout.js. CompileLayout
// uses it to place sections a skin does not list and to drop ids the
// dashboard no longer has; the browser re-normalizes with the same list, so
// the two cannot disagree about what a valid section is.
var SectionTemplate = []string{
	"overview-section", "governor", "runs-section", "pr-throughput-section", "repos-section",
	"activity-monitor-section", "knowledge-section", "search-section", "inbox-section",
	"calendar-section", "meetings-section", "customers-section", "review-queue-section",
	"contributors-section", "advisory-section", "token-panel", "cost-panel", "sessions-section",
	"acmm-eval-section", "debug-section", "audit-section", "approvals-section", "nous-section",
	"logs-section", "agents-section", "agent-activity-section", "faq-section",
}

// knownSection reports whether id is a template section. Layout aliases
// (review-pipeline-section, inception-section) are accepted too; the browser
// normalizes them the same way dashboardAliasSectionId does.
func knownSection(id string) bool {
	if id == "review-pipeline-section" || id == "inception-section" {
		return true
	}
	return slices.Contains(SectionTemplate, id)
}

// WidgetChartAllowed reports whether widget id may render chart kind.
func WidgetChartAllowed(id, chart string) bool {
	def, ok := WidgetByID(id)
	if !ok {
		return false
	}
	return slices.Contains(def.Charts, chart)
}

// widgetChartLabel renders the widget's chart list for a validation message.
func widgetChartLabel(id string) string {
	def, ok := WidgetByID(id)
	if !ok {
		return ""
	}
	return strings.Join(def.Charts, ", ")
}
