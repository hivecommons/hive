package skin

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// widgets_test.go pins the two copies of the widget registry to each other
// (RFC #22969 S-13): static-src/js/widgets.js is what the browser renders
// from, widgets.go is what Validate and CompileLayout check against, and
// neither may drift. Same pattern as TestTrackerViewSharedAssetCompat pins
// the tracker-view shared asset to the spoke page.

type jsWidgetDef struct {
	id           string
	section      string
	data         string
	charts       []string
	defaultChart string
	sizes        []string
}

var (
	jsWidgetRe   = regexp.MustCompile(`(?s)hiveRegisterWidget\(\{(.*?)\}\);`)
	jsStringList = func(name string) *regexp.Regexp {
		return regexp.MustCompile(name + `:\s*\[(.*?)\]`)
	}
	jsField = func(name string) *regexp.Regexp {
		return regexp.MustCompile(name + `:\s*'([^']*)'`)
	}
	jsIDRe      = jsField(`id`)
	jsSectionRe = jsField(`section`)
	jsDataRe    = jsField(`data`)
	jsChartsRe  = jsStringList(`charts`)
	jsDefaultRe = jsField(`defaultChart`)
	jsSizesRe   = jsStringList(`sizes`)
	jsQuotesRe  = regexp.MustCompile(`'([^']*)'`)
)

// parseJSWidgets reads the hiveRegisterWidget calls out of widgets.js in
// registry order.
func parseJSWidgets(t *testing.T) []jsWidgetDef {
	t.Helper()
	data, err := os.ReadFile("../static-src/js/widgets.js")
	if err != nil {
		t.Fatalf("reading widgets.js: %v", err)
	}
	var out []jsWidgetDef
	for _, m := range jsWidgetRe.FindAllStringSubmatch(string(data), -1) {
		body := m[1]
		def := jsWidgetDef{
			id:      jsIDRe.FindStringSubmatch(body)[1],
			section: jsSectionRe.FindStringSubmatch(body)[1],
		}
		if dm := jsDataRe.FindStringSubmatch(body); dm != nil {
			def.data = dm[1]
		}
		if cm := jsChartsRe.FindStringSubmatch(body); cm != nil {
			def.charts = parseJSList(cm[1])
		}
		if dm := jsDefaultRe.FindStringSubmatch(body); dm != nil {
			def.defaultChart = dm[1]
		}
		if sm := jsSizesRe.FindStringSubmatch(body); sm != nil {
			def.sizes = parseJSList(sm[1])
		}
		out = append(out, def)
	}
	if len(out) == 0 {
		t.Fatal("widgets.js registers no widgets")
	}
	return out
}

func parseJSList(body string) []string {
	var out []string
	for _, q := range jsQuotesRe.FindAllStringSubmatch(body, -1) {
		out = append(out, q[1])
	}
	return out
}

// TestWidgetRegistryMatchesJS fails when widgets.go and widgets.js disagree:
// same widgets, same order, same section, data shape, chart lists, defaults
// and sizes.
func TestWidgetRegistryMatchesJS(t *testing.T) {
	js := parseJSWidgets(t)
	goDefs := Widgets()
	if len(js) != len(goDefs) {
		t.Fatalf("widget registry drift: widgets.js registers %d widgets, widgets.go mirrors %d", len(js), len(goDefs))
	}
	for i, want := range js {
		got := goDefs[i]
		if got.ID != want.id {
			t.Errorf("widget %d: js id %q, go id %q", i, want.id, got.ID)
		}
		if got.Section != want.section {
			t.Errorf("%s: js section %q, go section %q", want.id, want.section, got.Section)
		}
		if got.Data != want.data {
			t.Errorf("%s: js data %q, go data %q", want.id, want.data, got.Data)
		}
		if strings.Join(got.Charts, ",") != strings.Join(want.charts, ",") {
			t.Errorf("%s: js charts %v, go charts %v", want.id, want.charts, got.Charts)
		}
		if got.DefaultChart != want.defaultChart {
			t.Errorf("%s: js defaultChart %q, go DefaultChart %q", want.id, want.defaultChart, got.DefaultChart)
		}
		if strings.Join(got.Sizes, ",") != strings.Join(want.sizes, ",") {
			t.Errorf("%s: js sizes %v, go sizes %v", want.id, want.sizes, got.Sizes)
		}
	}
}

// TestChartKindsMatchJS pins the twelve chart kinds charts.js renders to the
// Go list Validate checks skin chart overrides against.
func TestChartKindsMatchJS(t *testing.T) {
	data, err := os.ReadFile("../static-src/js/charts.js")
	if err != nil {
		t.Fatalf("reading charts.js: %v", err)
	}
	m := regexp.MustCompile(`var HC_KINDS = \[(.*?)\];`).FindStringSubmatch(string(data))
	if m == nil {
		t.Fatal("charts.js has no HC_KINDS list")
	}
	js := parseJSList(m[1])
	if strings.Join(js, ",") != strings.Join(ChartKindNames, ",") {
		t.Fatalf("chart kind drift: charts.js %v, widgets.go %v", js, ChartKindNames)
	}
}

// TestSectionTemplateMatchesJS pins SectionTemplate to
// DASHBOARD_LAYOUT_TEMPLATE.main in layout.js: CompileLayout places
// unlisted sections by it and the browser's identity-snapshot guard
// (skin-engine.js) compares a compiled order against it, so the two lists
// must say the same thing.
func TestSectionTemplateMatchesJS(t *testing.T) {
	data, err := os.ReadFile("../static-src/js/layout.js")
	if err != nil {
		t.Fatalf("reading layout.js: %v", err)
	}
	m := regexp.MustCompile(`DASHBOARD_LAYOUT_TEMPLATE=\{main:\[(.*?)\]`).FindStringSubmatch(string(data))
	if m == nil {
		t.Fatal("layout.js has no DASHBOARD_LAYOUT_TEMPLATE")
	}
	js := parseJSList(m[1])
	if strings.Join(js, ",") != strings.Join(SectionTemplate, ",") {
		t.Fatalf("section template drift: layout.js %v, widgets.go %v", js, SectionTemplate)
	}
}

// TestWidgetsRegistryInvariants keeps the registry itself honest.
func TestWidgetsRegistryInvariants(t *testing.T) {
	seen := map[string]bool{}
	for _, def := range Widgets() {
		if seen[def.ID] {
			t.Fatalf("duplicate widget id %q", def.ID)
		}
		seen[def.ID] = true
		if def.Section != settingsSectionContext && !knownSection(def.Section) {
			t.Errorf("%s: section %q is not a dashboard section", def.ID, def.Section)
		}
		for _, kind := range def.Charts {
			if !containsString(ChartKindNames, kind) {
				t.Errorf("%s: chart %q is not a chart kind charts.js renders", def.ID, kind)
			}
		}
		if def.DefaultChart != "" && !containsString(def.Charts, def.DefaultChart) {
			t.Errorf("%s: default chart %q is not in the widget's chart list", def.ID, def.DefaultChart)
		}
		if def.DefaultChart != "" && def.Data == "none" {
			t.Errorf("%s: a widget with a default chart cannot have data none", def.ID)
		}
	}
	if _, ok := WidgetByID("throughput.trend"); !ok {
		t.Fatal("throughput.trend missing from the registry")
	}
	if WidgetChartAllowed("throughput.trend", "donut") {
		t.Error("throughput.trend must not allow donut")
	}
	if !WidgetChartAllowed("throughput.trend", "bars") {
		t.Error("throughput.trend must allow bars")
	}
}

// settingsSectionContext names the Settings dialog as a widget context:
// compliance.trend and watchdog.activity render in the dialog's tabs, not
// in a dashboard section.
const settingsSectionContext = "settings"

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
