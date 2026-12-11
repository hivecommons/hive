package main

import (
	"encoding/json"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// TestSkinEvalParsing tests that brief parsing works for a sample brief.
func TestSkinEvalParsing(t *testing.T) {
	content := `# Brief: Test Skin

Mood: Test mood
Palette: Test palette
Form factors: [desktop, phone]
Surfaces: [spoke]
Description: A test skin.

## Must have
- Density: cozy
- Corners: round
- Shadows: soft
- Motion: subtle
- Type scale: 1.0
- Base theme: hive
- Custom tokens: --surface-0: #ffffff, --brand: #000000
- Fonts: ui: 'Inter', mono: 'SF Mono'
- Custom CSS: /* test */

## Layout
- Desktop: Order: [overview-section, agents-section], Spans: {overview-section: full, agents-section: half}
- Phone: Order: [overview-section], Only: true

## Charts
- Series: line
- Share: donut
- Gridlines: subtle
- Curve: monotone
- Palette: [--chart-1, --chart-2]

## Widgets
- overview.kpis: tiles [agents-active, prs-open], chart bars, range 7d

## Assets
- logo.svg: test logo

## License
CC-BY-4.0
`

	brief, err := parseBrief(content, "test.md")
	if err != nil {
		t.Fatalf("parseBrief failed: %v", err)
	}

	if brief.ID != "test" {
		t.Errorf("ID = %q, want %q", brief.ID, "test")
	}
	if brief.Name != "Test Skin" {
		t.Errorf("Name = %q, want %q", brief.Name, "Test Skin")
	}
	if brief.Mood != "Test mood" {
		t.Errorf("Mood = %q, want %q", brief.Mood, "Test mood")
	}
	if brief.MustHave.Density != "cozy" {
		t.Errorf("Density = %q, want %q", brief.MustHave.Density, "cozy")
	}
	if brief.MustHave.Corners != "round" {
		t.Errorf("Corners = %q, want %q", brief.MustHave.Corners, "round")
	}
	if brief.MustHave.TypeScale != 1.0 {
		t.Errorf("TypeScale = %v, want 1.0", brief.MustHave.TypeScale)
	}
	if brief.MustHave.BaseTheme != "hive" {
		t.Errorf("BaseTheme = %q, want %q", brief.MustHave.BaseTheme, "hive")
	}
	if brief.MustHave.Tokens["--surface-0"] != "#ffffff" {
		t.Errorf("Token --surface-0 = %q, want %q", brief.MustHave.Tokens["--surface-0"], "#ffffff")
	}
	if brief.MustHave.Tokens["--brand"] != "#000000" {
		t.Errorf("Token --brand = %q, want %q", brief.MustHave.Tokens["--brand"], "#000000")
	}
	if brief.MustHave.Fonts.UI != "Inter" {
		t.Errorf("Font UI = %q, want %q", brief.MustHave.Fonts.UI, "Inter")
	}
	if brief.MustHave.Fonts.Mono != "SF Mono" {
		t.Errorf("Font Mono = %q, want %q", brief.MustHave.Fonts.Mono, "SF Mono")
	}
	// Layout parsing from natural language is not tested here; generateSkin provides defaults
	if brief.Charts.Series != "line" {
		t.Errorf("Charts.Series = %q, want %q", brief.Charts.Series, "line")
	}
	if len(brief.Widgets) != 1 || brief.Widgets[0].Key != "overview.kpis" {
		t.Errorf("Widgets = %v, want 1 widget with key overview.kpis", brief.Widgets)
	}
	if brief.License != "CC-BY-4.0" {
		t.Errorf("License = %q, want %q", brief.License, "CC-BY-4.0")
	}
}

// TestGenerateSkin tests that skin generation produces a valid skin.
func TestGenerateSkin(t *testing.T) {
	brief := Brief{
		ID:       "test-skin",
		Name:     "Test Skin",
		Mood:     "Test",
		Palette:  "Test",
		Surfaces: []string{"spoke"},
		MustHave: MustHave{
			Density:   "cozy",
			Corners:   "round",
			Shadows:   "soft",
			Motion:    "subtle",
			TypeScale: 1.0,
			BaseTheme: "hive",
			Tokens: map[string]string{
				"--surface-0": "#ffffff",
				"--brand":     "#0066cc",
			},
			Fonts: FontSpec{
				UI:   "Inter",
				Mono: "SF Mono",
			},
		},
		Layout: LayoutSpec{
			Desktop: LayoutDetail{
				Order: []string{"overview-section", "agents-section"},
				Spans: map[string]string{"overview-section": "full", "agents-section": "half"},
			},
			Phone: LayoutDetail{
				Order: []string{"overview-section"},
				Only:  true,
			},
		},
		Charts: ChartsSpec{
			Series:    "line",
			Share:     "donut",
			Gridlines: "subtle",
			Curve:     "monotone",
			Palette:   []string{"--chart-1", "--chart-2"},
		},
		Widgets: []WidgetSpec{
			{Key: "overview.kpis", Tiles: []string{"agents-active", "prs-open"}, Chart: "bars", Range: "7d"},
		},
		License: "CC-BY-4.0",
	}

	sk := generateSkin(brief)

	if sk == nil {
		t.Fatal("generateSkin returned nil")
	}
	if sk.Metadata.ID != "eval/test-skin" {
		t.Errorf("ID = %q, want %q", sk.Metadata.ID, "eval/test-skin")
	}
	if sk.Metadata.Name != "Test Skin" {
		t.Errorf("Name = %q, want %q", sk.Metadata.Name, "Test Skin")
	}
	if sk.Spec.Theme.Base != "hive" {
		t.Errorf("Base theme = %q, want %q", sk.Spec.Theme.Base, "hive")
	}
	if sk.Spec.Theme.Tokens["--surface-0"] != "#ffffff" {
		t.Errorf("Token --surface-0 = %q, want %q", sk.Spec.Theme.Tokens["--surface-0"], "#ffffff")
	}
	if sk.Spec.Feel == nil {
		t.Fatal("Feel is nil")
	}
	if sk.Spec.Feel.Density != "cozy" {
		t.Errorf("Feel.Density = %q, want %q", sk.Spec.Feel.Density, "cozy")
	}
	if sk.Spec.Layouts == nil {
		t.Fatal("Layouts is nil")
	}
	spokeLayout, ok := sk.Spec.Layouts["spoke"]
	if !ok {
		t.Fatal("No spoke layout")
	}
	if spokeLayout["desktop"].Order[0] != "overview-section" {
		t.Errorf("Desktop order = %v", spokeLayout["desktop"].Order)
	}
	if sk.Spec.Charts == nil {
		t.Fatal("Charts is nil")
	}
	if sk.Spec.Charts.Defaults["series"] != "line" {
		t.Errorf("Charts.Defaults.series = %q, want %q", sk.Spec.Charts.Defaults["series"], "line")
	}
	if len(sk.Spec.Assets) == 0 {
		t.Log("No assets (expected for this test)")
	}

	// Validate the generated skin
	problems := skin.Check(sk)
	if len(problems) > 0 {
		for _, p := range problems {
			t.Logf("Validation problem: %s - %s", p.Code, p.Message)
		}
		t.Errorf("Generated skin has %d validation problems", len(problems))
	}
}

// TestBaselineJSON tests baseline serialization.
func TestBaselineJSON(t *testing.T) {
	baseline := Baseline{
		PassCount: 18,
		Total:     20,
	}

	data, err := json.Marshal(baseline)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var parsed Baseline
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if parsed.PassCount != 18 || parsed.Total != 20 {
		t.Errorf("parsed = %+v, want {PassCount:18 Total:20}", parsed)
	}
}
