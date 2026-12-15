package skin

import (
	"reflect"
	"testing"
)

// layout_test.go pins the skin → layout snapshot compile (RFC #22969 S-17):
// the base + form-factor merge, template fallback for unlisted sections,
// the hide denylist, only:true, spans, regions and widget prefs.

func compileFixture() Skin {
	return Skin{
		APIVersion: APIVersion,
		Kind:       KindSkin,
		Metadata:   Metadata{ID: "clubanderson/honey-amp", Name: "Honey Amp", Version: "1.2.0"},
		Spec: Spec{
			Layouts: Layouts{
				"spoke": {
					"base": {
						Order:    []string{"overview-section", "activity-monitor-section", "agents-section"},
						Hide:     []string{"cost-panel"},
						Collapse: []string{"faq-section"},
						Spans:    map[string]string{"activity-monitor-section": "full", "pr-throughput-section": "half"},
						Regions:  map[string][]string{"aside": {"token-panel"}},
						Widgets:  map[string]Widget{"throughput.trend": {Chart: "bars"}},
					},
					"phone": {
						Order: []string{"overview-section", "activity-monitor-section", "agents-section"},
						Only:  true,
						Spans: map[string]string{"pr-throughput-section": "full"},
					},
				},
			},
		},
	}
}

func TestCompileLayoutIdentityWhenSkinHasNoLayout(t *testing.T) {
	s := compileFixture()
	s.Spec.Layouts = nil
	snap := CompileLayout(s, "spoke", "base")
	if !reflect.DeepEqual(snap.Layout.Main, SectionTemplate) {
		t.Fatalf("a skin with no layout must compile to the template order, got %v", snap.Layout.Main)
	}
	if len(snap.Hidden) != 0 || len(snap.Collapsed) != 0 || snap.Spans != nil || snap.Regions != nil || snap.Widgets != nil || snap.Only {
		t.Fatalf("identity snapshot must hide, collapse, span, region and configure nothing: %+v", snap)
	}
	if snap.V != SnapshotLayoutVersion || snap.Layout.V != SnapshotLayoutVersion {
		t.Fatalf("snapshot version = %d/%d", snap.V, snap.Layout.V)
	}
}

func TestCompileLayoutBase(t *testing.T) {
	snap := CompileLayout(compileFixture(), "spoke", "base")
	// The three listed sections come first, in skin order; every other
	// template section keeps template order after them.
	wantHead := []string{"overview-section", "activity-monitor-section", "agents-section"}
	if !reflect.DeepEqual(snap.Layout.Main[:3], wantHead) {
		t.Fatalf("head = %v, want %v", snap.Layout.Main[:3], wantHead)
	}
	if len(snap.Layout.Main) != len(SectionTemplate) {
		t.Fatalf("unlisted sections must keep template order: %d of %d sections", len(snap.Layout.Main), len(SectionTemplate))
	}
	if !snap.Hidden["cost-panel"] || len(snap.Hidden) != 1 {
		t.Fatalf("hidden = %v", snap.Hidden)
	}
	if !snap.Collapsed["faq-section"] || len(snap.Collapsed) != 1 {
		t.Fatalf("collapsed = %v", snap.Collapsed)
	}
	// A lone half has no sibling to fill its row and is promoted to full; a
	// full stays full. (Row fill: see TestLoneHalfIsPromoted.)
	if snap.Spans["pr-throughput-section"] != "full" || snap.Spans["activity-monitor-section"] != "full" {
		t.Fatalf("spans = %v", snap.Spans)
	}
	if !reflect.DeepEqual(snap.Regions["aside"], []string{"token-panel"}) {
		t.Fatalf("regions = %v", snap.Regions)
	}
	if snap.Widgets["throughput.trend"].Chart != "bars" {
		t.Fatalf("widgets = %v", snap.Widgets)
	}
	if snap.Only {
		t.Fatal("base only must be false")
	}
}

func TestCompileLayoutFormFactorOverlaysBase(t *testing.T) {
	snap := CompileLayout(compileFixture(), "spoke", "phone")
	if !snap.Only {
		t.Fatal("phone only:true must carry into the snapshot")
	}
	// only:true hides every template section the phone order does not list;
	// the base hide list still applies on top (cost-panel stays hidden).
	if !snap.Hidden["faq-section"] {
		t.Fatal("faq-section is unlisted in the phone order, so only:true must hide it")
	}
	for _, id := range []string{"repos-section", "cost-panel", "token-panel", "faq-section"} {
		if !snap.Hidden[id] {
			t.Errorf("only:true must hide unlisted %s", id)
		}
	}
	if snap.Hidden["overview-section"] {
		t.Error("only:true must not hide a listed section")
	}
	// The phone span wins over the base span for the same section.
	if snap.Spans["pr-throughput-section"] != "full" {
		t.Fatalf("phone span must override the base span, got %v", snap.Spans)
	}
	// Base prefs the phone block does not touch still apply.
	if !snap.Collapsed["faq-section"] {
		t.Fatal("base collapse must survive a form-factor overlay")
	}
}

func TestCompileLayoutDropsUnknownSectionsAndAliasedIds(t *testing.T) {
	s := compileFixture()
	base := s.Spec.Layouts["spoke"]["base"]
	base.Order = []string{"overview-section", "no-such-section", "review-pipeline-section"}
	base.Collapse = []string{"inception-section", "bogus-section"}
	s.Spec.Layouts["spoke"]["base"] = base
	snap := CompileLayout(s, "spoke", "base")
	for _, id := range snap.Layout.Main {
		if id == "no-such-section" || id == "review-pipeline-section" {
			t.Fatalf("unknown or aliased id %q must not appear in the compiled order", id)
		}
	}
	if !snap.Collapsed["sessions-section"] {
		t.Fatal("inception-section must compile to its alias sessions-section")
	}
	if snap.Collapsed["bogus-section"] {
		t.Fatal("unknown collapse ids must drop")
	}
}

func TestCompileLayoutEnforcesHideDenylist(t *testing.T) {
	s := compileFixture()
	base := s.Spec.Layouts["spoke"]["base"]
	base.Hide = []string{"overview-section", "dash-notices", "cost-panel"}
	s.Spec.Layouts["spoke"]["base"] = base
	snap := CompileLayout(s, "spoke", "base")
	if snap.Hidden["overview-section"] || snap.Hidden["dash-notices"] {
		t.Fatalf("compile must enforce the hide denylist even for unvalidated skins: %v", snap.Hidden)
	}
	if !snap.Hidden["cost-panel"] {
		t.Fatal("a legal hide must survive")
	}
}

func TestCompileLayoutFiltersWidget(t *testing.T) {
	s := compileFixture()
	base := s.Spec.Layouts["spoke"]["base"]
	base.Widgets = map[string]Widget{
		"throughput.trend": {Chart: "donut"}, // not allowed for this widget
		"cost.trend":       {Chart: "line"},  // allowed
		"no.such-widget":   {Chart: "line"},  // unknown widget
		"budget.window":    {},               // no chart set
	}
	s.Spec.Layouts["spoke"]["base"] = base
	snap := CompileLayout(s, "spoke", "base")
	if _, ok := snap.Widgets["throughput.trend"]; ok {
		t.Error("a disallowed chart kind must not compile")
	}
	if _, ok := snap.Widgets["no.such-widget"]; ok {
		t.Error("an unknown widget must not compile")
	}
	if _, ok := snap.Widgets["budget.window"]; ok {
		t.Error("a widget pref with no chart must not compile")
	}
	if snap.Widgets["cost.trend"].Chart != "line" {
		t.Fatalf("an allowed chart kind must compile, got %v", snap.Widgets)
	}
}

func TestCompileLayoutUnknownSurfaceIsEmpty(t *testing.T) {
	snap := CompileLayout(compileFixture(), "hub", "base")
	if !reflect.DeepEqual(snap.Layout.Main, SectionTemplate) {
		t.Fatalf("a skin with no hub layout must compile to the template order")
	}
}

func TestCompileLayoutAliasesInRegionsAndSpans(t *testing.T) {
	s := compileFixture()
	base := s.Spec.Layouts["spoke"]["base"]
	base.Regions = map[string][]string{"aside": {"review-pipeline-section", "bogus"}}
	base.Spans = map[string]string{"inception-section": "half", "bogus-section": "full"}
	s.Spec.Layouts["spoke"]["base"] = base
	snap := CompileLayout(s, "spoke", "base")
	if !reflect.DeepEqual(snap.Regions["aside"], []string{"review-queue-section"}) {
		t.Fatalf("regions = %v", snap.Regions)
	}
	// The alias normalizes inception-section to sessions-section; with no
	// sibling half it is then promoted to full by the row-fill rule.
	if snap.Spans["sessions-section"] != "full" || snap.Spans["bogus-section"] != "" {
		t.Fatalf("spans = %v", snap.Spans)
	}
}
