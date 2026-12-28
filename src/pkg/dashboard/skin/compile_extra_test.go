package skin

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompileRefusesNilAndUnknownSurface(t *testing.T) {
	if _, err := Compile(nil, "spoke", "phone"); err == nil {
		t.Fatal("Compile accepted a nil document")
	}
	if _, _, _, err := CompileCSS(nil, "spoke"); err == nil {
		t.Fatal("CompileCSS accepted a nil document")
	}
	if _, err := Compile(validSkin(), "widget", "phone"); err == nil {
		t.Fatal("Compile accepted a layout-less surface")
	}
	if _, _, _, err := CompileCSS(validSkin(), "widget"); err == nil {
		t.Fatal("CompileCSS accepted a layout-less surface")
	}
	// A surface without a block for the requested device still compiles: the
	// base block applies everywhere.
	if _, err := Compile(validSkin(), "hub", "phone"); err != nil {
		t.Fatalf("Compile hub/phone: %v", err)
	}
}

func TestResolveLayoutMergesEveryField(t *testing.T) {
	if got := ResolveLayout(nil, "phone"); got.Order != nil || got.Hide != nil {
		t.Fatalf("nil layouts = %+v, want the zero layout", got)
	}
	ffs := FormFactorLayouts{
		"base": {
			Order:    []string{"overview-section"},
			Hide:     []string{"cost-panel"},
			Collapse: []string{"faq-section"},
			Pin:      []string{"faq-section"},
			Regions:  map[string][]string{"aside": {"token-panel"}},
			Widgets:  map[string]Widget{"overview.kpis": {Chart: "bars"}},
		},
		"tablet": {
			Hide:    []string{"cost-panel", "debug-section"},
			Only:    true,
			Pin:     []string{"faq-section", "search-section"},
			Regions: map[string][]string{"main": {"governor"}},
			Widgets: map[string]Widget{"throughput.trend": {Tiles: []string{"merged-24h"}}},
			Spans:   map[string]string{"activity-monitor-section": "full"},
		},
	}
	base := ResolveLayout(ffs, "base")
	if base.Only || len(base.Order) != 1 || base.Order[0] != "overview-section" {
		t.Fatalf("base = %+v", base)
	}
	if len(base.Pin) != 1 || base.Pin[0] != "faq-section" {
		t.Fatalf("base pin = %v, want [faq-section]", base.Pin)
	}
	got := ResolveLayout(ffs, "tablet")
	if !got.Only || len(got.Order) != 1 || got.Order[0] != "overview-section" {
		t.Fatalf("tablet order/only = %+v", got)
	}
	if len(got.Hide) != 2 || len(got.Regions["aside"]) != 1 || len(got.Regions["main"]) != 1 {
		t.Fatalf("tablet merged hide/regions = %+v", got)
	}
	if len(got.Pin) != 2 {
		t.Fatalf("tablet merged pin = %v, want the union of base and tablet pins", got.Pin)
	}
	if got.Spans["activity-monitor-section"] != "full" {
		t.Fatalf("tablet spans = %+v", got.Spans)
	}
	if len(got.Widgets) != 2 || got.Widgets["overview.kpis"].Chart != "bars" {
		t.Fatalf("tablet widgets = %+v", got.Widgets)
	}
}

func TestFeelTokensEveryChoice(t *testing.T) {
	if got := feelTokens(nil); len(got) != 0 {
		t.Fatalf("nil feel = %+v", got)
	}
	if got := feelTokens(&Feel{Density: "cozy", Corners: "soft", Shadows: "soft", Motion: "subtle", TypeScale: 1}); len(got) != 0 {
		t.Fatalf("default choices wrote tokens: %+v", got)
	}
	roomy := feelTokens(&Feel{Density: "roomy"})
	if roomy["--sp-6"] != "20px" {
		t.Fatalf("roomy spacing = %q", roomy["--sp-6"])
	}
	sharp := feelTokens(&Feel{Corners: "sharp"})
	if sharp["--r-lg"] != "4px" {
		t.Fatalf("sharp corners = %+v", sharp)
	}
	deep := feelTokens(&Feel{Shadows: "deep"})
	if !strings.Contains(deep["--shadow-raised"], "30px") {
		t.Fatalf("deep shadows = %+v", deep)
	}
	full := feelTokens(&Feel{Motion: "full"})
	if full["--ham-move-ms"] != "420ms" {
		t.Fatalf("full motion = %+v", full)
	}
	small := feelTokens(&Feel{TypeScale: 0.85})
	if small["--fs-3xl"] != "1.7rem" {
		t.Fatalf("type scale = %+v", small)
	}
}

func TestScaleHelpersKeepUnknownValues(t *testing.T) {
	if got := scalePx("calc(1px)", 0.8); got != "calc(1px)" {
		t.Fatalf("scalePx unknown = %q", got)
	}
	if got := scaledRem("auto", 1.2); got != "autorem" {
		t.Fatalf("scaledRem unknown = %q", got)
	}
	if got := trimNumber(1.200); got != "1.2" {
		t.Fatalf("trimNumber = %q", got)
	}
}

func TestMinimalDocumentStartsFromTheDefaultTheme(t *testing.T) {
	s := Skin{
		APIVersion: APIVersion,
		Kind:       KindSkin,
		Metadata:   Metadata{ID: "me/minimal", Name: "Minimal", Version: "1.0.0"},
	}
	if err := Validate(&s); err != nil {
		t.Fatalf("minimal document is invalid: %v", err)
	}
	css, layouts, digest, err := CompileCSS(&s, "spoke")
	if err != nil {
		t.Fatalf("CompileCSS: %v", err)
	}
	if css == "" || digest == "" || len(layouts) == 0 {
		t.Fatalf("minimal compile = css %d layouts %d digest %q", len(css), len(layouts), digest)
	}
}

func TestWidgetAndChartValidationChoices(t *testing.T) {
	// A full widget/chart document validates.
	good := validSkin()
	setBase(good, func(l *Layout) {
		l.Widgets = map[string]Widget{"overview.kpis": {Tiles: []string{"agents-active"}, Chart: "bars", Range: "14d"}}
	})
	good.Spec.Charts = &Charts{
		Defaults:  map[string]string{"series": "line", "share": "bars"},
		Palette:   []string{"--chart-1", "--chart-8"},
		Gridlines: "subtle",
		Curve:     "monotone",
	}
	if err := Validate(good); err != nil {
		t.Fatalf("good widget/chart document rejected: %v", err)
	}

	cases := []struct {
		name string
		edit func(*Skin)
		code string
	}{
		{"too many widgets", func(s *Skin) {
			ws := map[string]Widget{}
			for i := 0; i < MaxWidgetsPerLayout+1; i++ {
				ws[fmt.Sprintf("w%d", i)] = Widget{}
			}
			setBase(s, func(l *Layout) { l.Widgets = ws })
		}, CodeWidget},
		{"too many tiles", func(s *Skin) {
			tiles := make([]string, MaxTilesPerWidget+1)
			for i := range tiles {
				tiles[i] = fmt.Sprintf("t%d", i)
			}
			setBase(s, func(l *Layout) { l.Widgets = map[string]Widget{"w": {Tiles: tiles}} })
		}, CodeWidget},
		{"bad tile", func(s *Skin) {
			setBase(s, func(l *Layout) { l.Widgets = map[string]Widget{"w": {Tiles: []string{"Bad Tile"}}} })
		}, CodeWidget},
		{"bad range", func(s *Skin) {
			setBase(s, func(l *Layout) { l.Widgets = map[string]Widget{"w": {Range: "90d"}} })
		}, CodeWidgetChoice},
		{"bad chart default", func(s *Skin) {
			s.Spec.Charts = &Charts{Defaults: map[string]string{"series": "pie"}}
		}, CodeWidgetChoice},
		{"large palette", func(s *Skin) {
			s.Spec.Charts = &Charts{Palette: []string{"--chart-1", "--chart-2", "--chart-3", "--chart-4", "--chart-5", "--chart-6", "--chart-7", "--chart-8", "--chart-1"}}
		}, CodeChartPalette},
		{"bad gridlines", func(s *Skin) { s.Spec.Charts = &Charts{Gridlines: "loud"} }, CodeWidgetChoice},
		{"bad curve", func(s *Skin) { s.Spec.Charts = &Charts{Curve: "bezier"} }, CodeWidgetChoice},
	}
	for _, c := range cases {
		s := validSkin()
		c.edit(s)
		if !hasCode(Check(s), c.code) {
			t.Errorf("%s: want %s, got %v", c.name, c.code, codes(Check(s)))
		}
	}
}

func hasCode(ps []Problem, code string) bool {
	for _, p := range ps {
		if p.Code == code {
			return true
		}
	}
	return false
}
