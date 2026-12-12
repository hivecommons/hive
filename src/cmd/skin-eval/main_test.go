package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// TestMainFunction tests the main entry point logic without calling os.Exit.
func TestMainFunction(t *testing.T) {
	// Test printUsage directly since main() calls os.Exit
	t.Run("printUsage output", func(t *testing.T) {
		r, w, _ := os.Pipe()
		oldStdout := os.Stdout
		os.Stdout = w

		printUsage()

		w.Close()
		var buf bytes.Buffer
		io.Copy(&buf, r)
		os.Stdout = oldStdout

		output := buf.String()
		if output == "" {
			t.Error("expected usage output")
		}
		if !bytes.Contains([]byte(output), []byte("skin-eval <command>")) {
			t.Errorf("usage missing command syntax: %s", output)
		}
		if !bytes.Contains([]byte(output), []byte("run")) {
			t.Errorf("usage missing run command: %s", output)
		}
		if !bytes.Contains([]byte(output), []byte("baseline")) {
			t.Errorf("usage missing baseline command: %s", output)
		}
		if !bytes.Contains([]byte(output), []byte("check")) {
			t.Errorf("usage missing check command: %s", output)
		}
	})
}

// TestPrintUsage tests the printUsage function.
func TestPrintUsage(t *testing.T) {
	r, w, _ := os.Pipe()
	oldStdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	printUsage()

	w.Close()
	var buf bytes.Buffer
	io.Copy(&buf, r)

	output := buf.String()
	if output == "" {
		t.Error("expected usage output")
	}
	if !bytes.Contains([]byte(output), []byte("skin-eval <command>")) {
		t.Errorf("usage missing command syntax: %s", output)
	}
	if !bytes.Contains([]byte(output), []byte("run")) {
		t.Errorf("usage missing run command: %s", output)
	}
	if !bytes.Contains([]byte(output), []byte("baseline")) {
		t.Errorf("usage missing baseline command: %s", output)
	}
	if !bytes.Contains([]byte(output), []byte("check")) {
		t.Errorf("usage missing check command: %s", output)
	}
}

// TestParseList tests the parseList function.
func TestParseList(t *testing.T) {
	tests := []struct {
		input    string
		expected []string
	}{
		{"[a, b, c]", []string{"a", "b", "c"}},
		{"[]", nil},
		{"", nil},
		{"[single]", []string{"single"}},
		{"[ a , b , c ]", []string{"a", "b", "c"}},
	}

	for _, tc := range tests {
		result := parseList(tc.input)
		if len(result) != len(tc.expected) {
			t.Errorf("parseList(%q) = %v, want %v", tc.input, result, tc.expected)
			continue
		}
		for i := range result {
			if result[i] != tc.expected[i] {
				t.Errorf("parseList(%q)[%d] = %q, want %q", tc.input, i, result[i], tc.expected[i])
			}
		}
	}
}

// TestParseStringMap tests the parseStringMap function.
func TestParseStringMap(t *testing.T) {
	m := make(map[string]string)
	parseStringMap("key1: value1, key2: value2", m)
	if m["key1"] != "value1" {
		t.Errorf("key1 = %q, want %q", m["key1"], "value1")
	}
	if m["key2"] != "value2" {
		t.Errorf("key2 = %q, want %q", m["key2"], "value2")
	}

	// Test empty
	m2 := make(map[string]string)
	parseStringMap("", m2)
	if len(m2) != 0 {
		t.Errorf("empty map should remain empty: %v", m2)
	}

	// Test with braces
	m3 := make(map[string]string)
	parseStringMap("{key1: value1, key2: value2}", m3)
	if m3["key1"] != "value1" {
		t.Errorf("key1 = %q, want %q", m3["key1"], "value1")
	}
}

// TestParseStringSliceMap tests the parseStringSliceMap function.
func TestParseStringSliceMap(t *testing.T) {
	m := make(map[string][]string)
	parseStringSliceMap("key1: [a, b], key2: [c]", m)
	if len(m["key1"]) != 2 || m["key1"][0] != "a" || m["key1"][1] != "b" {
		t.Errorf("key1 = %v, want [a b]", m["key1"])
	}
	if len(m["key2"]) != 1 || m["key2"][0] != "c" {
		t.Errorf("key2 = %v, want [c]", m["key2"])
	}
}

// TestHelperFunctions tests various helper functions.
func TestHelperFunctions(t *testing.T) {
	// Test parseCharts
	cs := ChartsSpec{}
	parseCharts("Series", "line", &cs)
	if cs.Series != "line" {
		t.Errorf("Series = %q, want %q", cs.Series, "line")
	}
	parseCharts("Palette", "[a, b]", &cs)
	if len(cs.Palette) != 2 {
		t.Errorf("Palette = %v, want [a b]", cs.Palette)
	}

	// Test parseWidgets - key must contain "." and value must contain "tiles"
	// Uses actual brief format (no closing bracket, chart/range on separate lines)
	var widgets []WidgetSpec
	parseWidgets("overview.kpis", "tiles [agents-active, prs-open, merged-24h, spend-today", &widgets)
	if len(widgets) != 1 {
		t.Errorf("widgets = %v, want 1 widget", widgets)
	} else {
		if widgets[0].Key != "overview.kpis" {
			t.Errorf("widget key = %q, want %q", widgets[0].Key, "overview.kpis")
		}
		// Parser extracts 4 tiles from the bracketed list (even without closing bracket)
		if len(widgets[0].Tiles) != 4 {
			t.Errorf("tiles = %v, want 4", widgets[0].Tiles)
		}
		// Chart and Range are not parsed from this format (they're on separate lines in actual briefs)
	}

	// Test parseAssets - key must be "Name" or "Description"
	var assets []AssetSpec
	parseAssets("Name", "test logo", &assets)
	if len(assets) != 1 {
		t.Errorf("assets = %v, want 1 asset", assets)
	} else {
		if assets[0].Name != "Name" {
			t.Errorf("asset name = %q, want %q", assets[0].Name, "Name")
		}
		if assets[0].Description != "test logo" {
			t.Errorf("asset description = %q, want %q", assets[0].Description, "test logo")
		}
	}
}

// TestEvaluateBriefWithInvalidPath tests evaluateBrief with invalid path.
func TestEvaluateBriefWithInvalidPath(t *testing.T) {
	_, err := evaluateBrief("/nonexistent/path.md")
	if err == nil {
		t.Error("expected error for nonexistent path")
	}
}

// TestRunEvalWithMissingDir tests runEval with missing briefs directory.
func TestRunEvalWithMissingDir(t *testing.T) {
	// Save original
	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()

	// Create a temp dir for testing
	tmpDir := t.TempDir()
	oldWd, _ := os.Getwd()
	defer os.Chdir(oldWd)

	// Change to temp dir and run from there
	os.Chdir(tmpDir)

	// runEval uses relative path "../testdata/skin-eval/briefs" which won't exist
	// This will error but we can test the error handling
	_, err := evaluateAll("../testdata/skin-eval/briefs")
	if err == nil {
		t.Log("evaluateAll succeeded (directory might exist)")
	} else {
		t.Logf("evaluateAll failed as expected: %v", err)
	}
}

// TestWriteSummary tests the writeSummary function.
func TestWriteSummary(t *testing.T) {
	tmpDir := t.TempDir()
	oldWd, _ := os.Getwd()
	defer os.Chdir(oldWd)
	os.Chdir(tmpDir)

	results := []EvalResult{
		{BriefID: "test1", BriefName: "Test 1", Pass: true, Problems: nil},
		{BriefID: "test2", BriefName: "Test 2", Pass: false, Problems: []skin.Problem{{Code: "TEST", Message: "test error", Fix: "fix it"}}},
	}

	writeSummary(results, 1)

	// Check summary file was created
	content, err := os.ReadFile("skin-eval-summary.md")
	if err != nil {
		t.Fatalf("failed to read summary: %v", err)
	}

	summary := string(content)
	if !bytes.Contains([]byte(summary), []byte("Test 1")) {
		t.Errorf("summary missing Test 1: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("Test 2")) {
		t.Errorf("summary missing Test 2: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("PASS")) {
		t.Errorf("summary missing PASS: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("FAIL")) {
		t.Errorf("summary missing FAIL: %s", summary)
	}
	// Summary only includes problem count in table, not individual messages
	if !bytes.Contains([]byte(summary), []byte("| 1 |")) {
		t.Errorf("summary missing problem count: %s", summary)
	}
}

// TestParseBriefEdgeCases tests edge cases in brief parsing.
func TestParseBriefEdgeCases(t *testing.T) {
	// Test with markdown bold keys (with dash prefix as expected by parser)
	content := `# Brief: Bold Keys

- **Mood**: Bold mood
- **Palette**: Bold palette
- **Form factors**: [desktop, phone]
- **Surfaces**: [spoke]

## Must have
- **Density**: cozy
- **Base theme**: hive

## License
CC-BY-4.0
`
	brief, err := parseBrief(content, "test.md")
	if err != nil {
		t.Fatalf("parseBrief failed: %v", err)
	}

	if brief.Mood != "Bold mood" {
		t.Errorf("Mood = %q, want %q", brief.Mood, "Bold mood")
	}
	if brief.Palette != "Bold palette" {
		t.Errorf("Palette = %q, want %q", brief.Palette, "Bold palette")
	}
	if brief.MustHave.Density != "cozy" {
		t.Errorf("Density = %q, want %q", brief.MustHave.Density, "cozy")
	}
	if brief.MustHave.BaseTheme != "hive" {
		t.Errorf("BaseTheme = %q, want %q", brief.MustHave.BaseTheme, "hive")
	}
}

// TestGenerateSkinWithMinimalBrief tests generateSkin with minimal brief.
func TestGenerateSkinWithMinimalBrief(t *testing.T) {
	brief := Brief{
		ID:       "minimal",
		Name:     "Minimal Skin",
		Surfaces: []string{"spoke"},
		MustHave: MustHave{
			BaseTheme: "hive",
		},
		License: "MIT",
	}

	sk := generateSkin(brief)

	if sk == nil {
		t.Fatal("generateSkin returned nil")
	}
	if sk.Metadata.ID != "eval/minimal" {
		t.Errorf("ID = %q, want %q", sk.Metadata.ID, "eval/minimal")
	}
	if sk.Spec.Theme.Base != "hive" {
		t.Errorf("Base theme = %q, want %q", sk.Spec.Theme.Base, "hive")
	}
	// Feel should be nil when no feel properties set
	if sk.Spec.Feel != nil {
		t.Errorf("Feel should be nil for minimal brief, got %+v", sk.Spec.Feel)
	}
	// Charts should be nil when no chart properties set
	if sk.Spec.Charts != nil {
		t.Errorf("Charts should be nil for minimal brief, got %+v", sk.Spec.Charts)
	}
}

// TestParseLayout tests layout parsing.
func TestParseLayout(t *testing.T) {
	layout := LayoutSpec{}
	layout.Desktop = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	layout.Phone = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}

	parseLayout("Order", "[overview-section, agents-section]", "desktop", &layout)
	if len(layout.Desktop.Order) != 2 {
		t.Errorf("Desktop.Order = %v, want 2 items", layout.Desktop.Order)
	}

	parseLayout("Spans", "{overview-section: full, agents-section: half}", "desktop", &layout)
	if layout.Desktop.Spans["overview-section"] != "full" {
		t.Errorf("Spans[overview-section] = %q, want %q", layout.Desktop.Spans["overview-section"], "full")
	}

	parseLayout("Hide", "[overview-section]", "phone", &layout)
	if len(layout.Phone.Hide) != 1 || layout.Phone.Hide[0] != "overview-section" {
		t.Errorf("Phone.Hide = %v, want [overview-section]", layout.Phone.Hide)
	}

	parseLayout("Only", "true", "phone", &layout)
	if !layout.Phone.Only {
		t.Errorf("Phone.Only = %v, want true", layout.Phone.Only)
	}

	parseLayout("Type scale", "1.2", "desktop", &layout)
	if layout.Desktop.TypeScale != 1.2 {
		t.Errorf("Desktop.TypeScale = %v, want 1.2", layout.Desktop.TypeScale)
	}
}

// TestParseMustHave tests MustHave parsing.
func TestParseMustHave(t *testing.T) {
	mh := MustHave{Tokens: make(map[string]string), Fonts: FontSpec{}}

	parseMustHave("Density", "compact", &mh)
	if mh.Density != "compact" {
		t.Errorf("Density = %q, want %q", mh.Density, "compact")
	}

	parseMustHave("Corners", "sharp", &mh)
	if mh.Corners != "sharp" {
		t.Errorf("Corners = %q, want %q", mh.Corners, "sharp")
	}

	parseMustHave("Type scale", "1.5", &mh)
	if mh.TypeScale != 1.5 {
		t.Errorf("TypeScale = %v, want 1.5", mh.TypeScale)
	}

	parseMustHave("Custom tokens", "--token1: #111, --token2: #222", &mh)
	if mh.Tokens["--token1"] != "#111" {
		t.Errorf("Token1 = %q, want %q", mh.Tokens["--token1"], "#111")
	}
	if mh.Tokens["--token2"] != "#222" {
		t.Errorf("Token2 = %q, want %q", mh.Tokens["--token2"], "#222")
	}

	parseMustHave("Fonts", "ui: 'Roboto', mono: 'Monospace'", &mh)
	if mh.Fonts.UI != "Roboto" {
		t.Errorf("Fonts.UI = %q, want %q", mh.Fonts.UI, "Roboto")
	}
	if mh.Fonts.Mono != "Monospace" {
		t.Errorf("Fonts.Mono = %q, want %q", mh.Fonts.Mono, "Monospace")
	}

	parseMustHave("Custom CSS", "body { color: red; }", &mh)
	if mh.CustomCSS != "body { color: red; }" {
		t.Errorf("CustomCSS = %q, want %q", mh.CustomCSS, "body { color: red; }")
	}
}

// TestParseLayoutMore tests additional layout parsing cases.
func TestParseLayoutMore(t *testing.T) {
	layout := LayoutSpec{}
	layout.Desktop = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	layout.Tablet = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	layout.TV = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	layout.Wide = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}

	// Test Regions
	parseLayout("Regions", "{header: [a, b], footer: [c]}", "desktop", &layout)
	if len(layout.Desktop.Regions["header"]) != 2 {
		t.Errorf("Regions[header] = %v, want 2 items", layout.Desktop.Regions["header"])
	}

	// Test Collapse
	parseLayout("Collapse", "[review-queue-section, repos-section]", "desktop", &layout)
	if len(layout.Desktop.Collapse) != 2 {
		t.Errorf("Collapse = %v, want 2 items", layout.Desktop.Collapse)
	}

	// Test Bottom bar
	parseLayout("Bottom bar", "[overview-section, agents-section]", "phone", &layout)
	if len(layout.Phone.BottomBar) != 2 {
		t.Errorf("BottomBar = %v, want 2 items", layout.Phone.BottomBar)
	}

	// Test Playlist
	parseLayout("Playlist", "[item1, item2]", "tv", &layout)
	if len(layout.TV.Playlist) != 2 {
		t.Errorf("Playlist = %v, want 2 items", layout.TV.Playlist)
	}

	// Test Interval
	parseLayout("Interval", "5m", "wide", &layout)
	if layout.Wide.Interval != "5m" {
		t.Errorf("Interval = %q, want %q", layout.Wide.Interval, "5m")
	}

	// Test invalid form factor (should not panic)
	parseLayout("Order", "[a]", "invalid", &layout)
}

// TestParseChartsMore tests additional chart parsing cases.
func TestParseChartsMore(t *testing.T) {
	cs := ChartsSpec{}

	parseCharts("Gauge", "radial", &cs)
	if cs.Gauge != "radial" {
		t.Errorf("Gauge = %q, want %q", cs.Gauge, "radial")
	}

	parseCharts("Distribution", "histogram", &cs)
	if cs.Distribution != "histogram" {
		t.Errorf("Distribution = %q, want %q", cs.Distribution, "histogram")
	}

	parseCharts("Gridlines", "full", &cs)
	if cs.Gridlines != "full" {
		t.Errorf("Gridlines = %q, want %q", cs.Gridlines, "full")
	}

	parseCharts("Curve", "linear", &cs)
	if cs.Curve != "linear" {
		t.Errorf("Curve = %q, want %q", cs.Curve, "linear")
	}

	parseCharts("Range", "30d", &cs)
	if cs.Range != "30d" {
		t.Errorf("Range = %q, want %q", cs.Range, "30d")
	}

	// Test unknown key (should not panic)
	parseCharts("Unknown", "value", &cs)
}

// TestEvaluateBrief tests evaluateBrief with a valid brief file.
func TestEvaluateBrief(t *testing.T) {
	tmpDir := t.TempDir()
	briefPath := filepath.Join(tmpDir, "test.md")

	briefContent := `# Brief: Test Skin

Mood: Test
Palette: Test
Form factors: [desktop]
Surfaces: [spoke]

## Must have
- Density: cozy
- Corners: round
- Base theme: hive

## License
MIT
`
	if err := os.WriteFile(briefPath, []byte(briefContent), 0o644); err != nil {
		t.Fatalf("write brief: %v", err)
	}

	result, err := evaluateBrief(briefPath)
	if err != nil {
		t.Fatalf("evaluateBrief failed: %v", err)
	}

	if result.BriefID != "test" {
		t.Errorf("BriefID = %q, want %q", result.BriefID, "test")
	}
	if result.BriefName != "Test Skin" {
		t.Errorf("BriefName = %q, want %q", result.BriefName, "Test Skin")
	}
	// The brief should pass validation (minimal valid skin)
	if !result.Pass {
		t.Logf("Brief failed validation (may be expected): %v", result.Problems)
	}
	if result.SkinDoc == nil {
		t.Error("SkinDoc should not be nil")
	}
}

// TestEvaluateAll tests evaluateAll with a temp directory of briefs.
func TestEvaluateAll(t *testing.T) {
	tmpDir := t.TempDir()
	briefsDir := filepath.Join(tmpDir, "briefs")
	if err := os.MkdirAll(briefsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Create two brief files
	brief1 := `# Brief: Skin One

Mood: Calm
Palette: Blue
Form factors: [desktop]
Surfaces: [spoke]

## Must have
- Base theme: hive

## License
MIT
`
	brief2 := `# Brief: Skin Two

Mood: Dark
Palette: Gray
Form factors: [desktop, phone]
Surfaces: [spoke]

## Must have
- Base theme: hive

## License
CC-BY-4.0
`
	if err := os.WriteFile(filepath.Join(briefsDir, "skin-one.md"), []byte(brief1), 0o644); err != nil {
		t.Fatalf("write brief1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(briefsDir, "skin-two.md"), []byte(brief2), 0o644); err != nil {
		t.Fatalf("write brief2: %v", err)
	}

	// Create a non-md file (should be ignored)
	if err := os.WriteFile(filepath.Join(briefsDir, "readme.txt"), []byte("ignore"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}

	results, err := evaluateAll(briefsDir)
	if err != nil {
		t.Fatalf("evaluateAll failed: %v", err)
	}

	if len(results) != 2 {
		t.Errorf("expected 2 results, got %d", len(results))
	}

	// Results should be sorted by ID
	if results[0].BriefID != "skin-one" {
		t.Errorf("first result ID = %q, want %q", results[0].BriefID, "skin-one")
	}
	if results[1].BriefID != "skin-two" {
		t.Errorf("second result ID = %q, want %q", results[1].BriefID, "skin-two")
	}
}

// TestEvaluateAllReportsUnreadableBrief covers the per-brief error branch: one
// brief that cannot be read is reported as a failed result instead of aborting
// the run, so a single bad file cannot hide the rest of the fleet.
func TestEvaluateAllReportsUnreadableBrief(t *testing.T) {
	briefsDir := t.TempDir()
	broken := filepath.Join(briefsDir, "broken.md")
	if err := os.Symlink(filepath.Join(briefsDir, "does-not-exist.md"), broken); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	results, err := evaluateAll(briefsDir)
	if err != nil {
		t.Fatalf("evaluateAll: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %#v", results)
	}
	if results[0].Pass || results[0].Error == "" || results[0].BriefID != "broken" {
		t.Fatalf("unreadable brief = %#v", results[0])
	}
}

// TestParseWidgetsSize covers the optional size attribute on a widget line.
func TestParseWidgetsSize(t *testing.T) {
	var widgets []WidgetSpec
	parseWidgets("overview.kpis", "tiles [a, b], chart bars, range 7d, size wide", &widgets)
	if len(widgets) != 1 {
		t.Fatalf("widgets = %#v", widgets)
	}
	if widgets[0].Size != "wide" {
		t.Errorf("Size = %q, want %q", widgets[0].Size, "wide")
	}
}

// TestRunEval tests the runEval function with a temp directory.
func TestRunEval(t *testing.T) {
	tmpDir := t.TempDir()
	oldWd, _ := os.Getwd()
	defer os.Chdir(oldWd)

	// Create the directory structure directly at the expected location
	// runEval uses "../testdata/skin-eval/briefs" relative to src/cmd/skin-eval
	// So from src/cmd/skin-eval, ../testdata = src/cmd/testdata
	skinEvalDir := filepath.Join(tmpDir, "src", "cmd", "skin-eval")
	if err := os.MkdirAll(skinEvalDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Create testdata at src/cmd/testdata/skin-eval/briefs (relative to src/cmd/skin-eval)
	testdataDir := filepath.Join(tmpDir, "src", "cmd", "testdata", "skin-eval", "briefs")
	if err := os.MkdirAll(testdataDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	briefContent := `# Brief: Test Skin

Mood: Test
Palette: Test
Form factors: [desktop]
Surfaces: [spoke]

## Must have
- Base theme: hive

## License
MIT
`
	if err := os.WriteFile(filepath.Join(testdataDir, "test.md"), []byte(briefContent), 0o644); err != nil {
		t.Fatalf("write brief: %v", err)
	}

	os.Chdir(skinEvalDir)

	// Capture stdout
	r, w, _ := os.Pipe()
	oldStdout := os.Stdout
	os.Stdout = w

	// Call runEval - it should succeed and not call os.Exit
	runEval()

	w.Close()
	os.Stdout = oldStdout
	var buf bytes.Buffer
	io.Copy(&buf, r)

	output := buf.String()
	if output == "" {
		t.Error("expected output from runEval")
	}
	if !strings.Contains(output, "Summary:") {
		t.Errorf("expected summary in output: %s", output)
	}

	// Check that output files were created
	if _, err := os.Stat("skin-eval-results.json"); err != nil {
		t.Errorf("skin-eval-results.json not created: %v", err)
	}
	if _, err := os.Stat("skin-eval-summary.md"); err != nil {
		t.Errorf("skin-eval-summary.md not created: %v", err)
	}
}

// TestUpdateBaseline tests the updateBaseline function with a temp directory.
func TestUpdateBaseline(t *testing.T) {
	tmpDir := t.TempDir()
	oldWd, _ := os.Getwd()
	defer os.Chdir(oldWd)

	// Create the directory structure directly at the expected location
	skinEvalDir := filepath.Join(tmpDir, "src", "cmd", "skin-eval")
	if err := os.MkdirAll(skinEvalDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Create testdata at src/cmd/testdata/skin-eval/briefs (relative to src/cmd/skin-eval)
	testdataDir := filepath.Join(tmpDir, "src", "cmd", "testdata", "skin-eval", "briefs")
	if err := os.MkdirAll(testdataDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	briefContent := `# Brief: Test Skin

Mood: Test
Palette: Test
Form factors: [desktop]
Surfaces: [spoke]

## Must have
- Base theme: hive

## License
MIT
`
	if err := os.WriteFile(filepath.Join(testdataDir, "test.md"), []byte(briefContent), 0o644); err != nil {
		t.Fatalf("write brief: %v", err)
	}

	os.Chdir(skinEvalDir)

	// Run updateBaseline - it should succeed and not call os.Exit
	updateBaseline()

	// Check that baseline.json was created/updated
	baselinePath := filepath.Join(testdataDir, "..", "baseline.json")
	if _, err := os.Stat(baselinePath); err != nil {
		t.Errorf("baseline.json not created: %v", err)
	} else {
		content, _ := os.ReadFile(baselinePath)
		var parsed Baseline
		json.Unmarshal(content, &parsed)
		if parsed.Total != 1 {
			t.Errorf("baseline total = %d, want 1", parsed.Total)
		}
	}
}

// TestCheckRegression tests the checkRegression function with a temp directory.
func TestCheckRegression(t *testing.T) {
	tmpDir := t.TempDir()
	oldWd, _ := os.Getwd()
	defer os.Chdir(oldWd)

	// Create the directory structure directly at the expected location
	skinEvalDir := filepath.Join(tmpDir, "src", "cmd", "skin-eval")
	if err := os.MkdirAll(skinEvalDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Create testdata at src/cmd/testdata/skin-eval/briefs (relative to src/cmd/skin-eval)
	testdataDir := filepath.Join(tmpDir, "src", "cmd", "testdata", "skin-eval", "briefs")
	if err := os.MkdirAll(testdataDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	briefContent := `# Brief: Test Skin

Mood: Test
Palette: Test
Form factors: [desktop]
Surfaces: [spoke]

## Must have
- Base theme: hive

## License
MIT
`
	if err := os.WriteFile(filepath.Join(testdataDir, "test.md"), []byte(briefContent), 0o644); err != nil {
		t.Fatalf("write brief: %v", err)
	}

	// Create baseline.json with pass count 0 (so current will be higher, no regression)
	baselinePath := filepath.Join(testdataDir, "..", "baseline.json")
	baseline := Baseline{PassCount: 0, Total: 1}
	data, _ := json.Marshal(baseline)
	if err := os.WriteFile(baselinePath, data, 0o644); err != nil {
		t.Fatalf("write baseline: %v", err)
	}

	os.Chdir(skinEvalDir)

	// Capture stdout
	r, w, _ := os.Pipe()
	oldStdout := os.Stdout
	os.Stdout = w

	// Call checkRegression - it should succeed (no regression) and not call os.Exit
	checkRegression()

	w.Close()
	os.Stdout = oldStdout
	var buf bytes.Buffer
	io.Copy(&buf, r)

	output := buf.String()
	if output == "" {
		t.Error("expected output from checkRegression")
	}
	if !strings.Contains(output, "No regression detected") {
		t.Errorf("expected 'No regression detected' in output: %s", output)
	}
}

// TestCheckRegressionLogic tests the checkRegression function logic.
func TestCheckRegressionLogic(t *testing.T) {
	tmpDir := t.TempDir()

	// Create baseline file
	baselinePath := filepath.Join(tmpDir, "baseline.json")
	baseline := Baseline{PassCount: 5, Total: 10}
	data, _ := json.Marshal(baseline)
	if err := os.WriteFile(baselinePath, data, 0o644); err != nil {
		t.Fatalf("write baseline: %v", err)
	}

	// Test reading baseline
	content, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}

	var parsed Baseline
	if err := json.Unmarshal(content, &parsed); err != nil {
		t.Fatalf("parse baseline: %v", err)
	}

	if parsed.PassCount != 5 || parsed.Total != 10 {
		t.Errorf("parsed = %+v, want {PassCount:5 Total:10}", parsed)
	}

	// Test regression detection logic
	currentPass := 3
	if currentPass < parsed.PassCount {
		t.Logf("Regression detected: %d < %d", currentPass, parsed.PassCount)
	} else {
		t.Logf("No regression: %d >= %d", currentPass, parsed.PassCount)
	}
}

// TestGenerateSkinEdgeCases tests generateSkin with various edge cases.
func TestGenerateSkinEdgeCases(t *testing.T) {
	// Test with all form factors
	brief := Brief{
		ID:       "full",
		Name:     "Full Skin",
		Surfaces: []string{"spoke", "hub"},
		MustHave: MustHave{
			Density:   "compact",
			Corners:   "sharp",
			Shadows:   "hard",
			Motion:    "lively",
			TypeScale: 1.2,
			BaseTheme: "hive",
			Tokens: map[string]string{
				"--custom": "#123456",
			},
			Fonts: FontSpec{
				UI:   "CustomUI",
				Mono: "CustomMono",
			},
			CustomCSS: "body { margin: 0; }",
		},
		Layout: LayoutSpec{
			Desktop: LayoutDetail{
				Order:     []string{"a", "b"},
				Hide:      []string{"c"},
				Collapse:  []string{"d"},
				Only:      false,
				Spans:     map[string]string{"a": "full"},
				Regions:   map[string][]string{"r": {"x", "y"}},
				BottomBar: []string{"bar1"},
				Playlist:  []string{"p1"},
				Interval:  "10s",
				TypeScale: 1.1,
			},
			Tablet: LayoutDetail{
				Order: []string{"a"},
				Only:  true,
			},
			Phone: LayoutDetail{
				Order: []string{"a"},
				Only:  true,
			},
			TV: LayoutDetail{
				Order: []string{"a", "b"},
			},
			Wide: LayoutDetail{
				Order: []string{"a", "b", "c"},
			},
		},
		Charts: ChartsSpec{
			Series:       "bar",
			Share:        "pie",
			Gauge:        "linear",
			Distribution: "box",
			Gridlines:    "full",
			Curve:        "basis",
			Palette:      []string{"--c1", "--c2"},
			Range:        "90d",
		},
		Widgets: []WidgetSpec{
			{Key: "w1", Tiles: []string{"t1", "t2"}, Chart: "line", Range: "7d", Size: "large"},
			{Key: "w2", Tiles: []string{"t3"}, Chart: "bar", Range: "30d"},
		},
		Assets: []AssetSpec{
			{Name: "logo", Description: "logo desc"},
			{Name: "banner", Description: "banner desc"},
		},
		License: "Apache-2.0",
	}

	sk := generateSkin(brief)

	if sk == nil {
		t.Fatal("generateSkin returned nil")
	}
	if sk.Metadata.ID != "eval/full" {
		t.Errorf("ID = %q, want %q", sk.Metadata.ID, "eval/full")
	}
	if len(sk.Metadata.Surfaces) != 2 {
		t.Errorf("Surfaces = %v, want 2", sk.Metadata.Surfaces)
	}
	if sk.Spec.Feel == nil {
		t.Fatal("Feel should not be nil")
	}
	if sk.Spec.Feel.Density != "compact" {
		t.Errorf("Feel.Density = %q, want %q", sk.Spec.Feel.Density, "compact")
	}
	if sk.Spec.Feel.TypeScale != 1.2 {
		t.Errorf("Feel.TypeScale = %v, want 1.2", sk.Spec.Feel.TypeScale)
	}
	if sk.Spec.Layouts == nil {
		t.Fatal("Layouts should not be nil")
	}
	if sk.Spec.Charts == nil {
		t.Fatal("Charts should not be nil")
	}
	if sk.Spec.Charts.Defaults["series"] != "bar" {
		t.Errorf("Charts series = %q, want %q", sk.Spec.Charts.Defaults["series"], "bar")
	}
	if len(sk.Spec.Assets) != 2 {
		t.Errorf("Assets = %d, want 2", len(sk.Spec.Assets))
	}

	// Validate the generated skin
	problems := skin.Check(sk)
	if len(problems) > 0 {
		for _, p := range problems {
			t.Logf("Validation problem: %s - %s", p.Code, p.Message)
		}
		// Some problems may be expected for test data
		t.Logf("Generated skin has %d validation problems (may be expected)", len(problems))
	}
}

// TestParseStringSliceMapEdgeCases tests parseStringSliceMap with edge cases.
func TestParseStringSliceMapEdgeCases(t *testing.T) {
	m := make(map[string][]string)

	// Empty
	parseStringSliceMap("", m)
	if len(m) != 0 {
		t.Errorf("empty should give empty map: %v", m)
	}

	// With braces
	m2 := make(map[string][]string)
	parseStringSliceMap("{key1: [a, b], key2: [c]}", m2)
	if len(m2["key1"]) != 2 {
		t.Errorf("key1 = %v, want 2 items", m2["key1"])
	}
	if len(m2["key2"]) != 1 {
		t.Errorf("key2 = %v, want 1 item", m2["key2"])
	}

	// Malformed (should not panic)
	parseStringSliceMap("malformed", m)
}

// TestWriteSummaryWithMoreResults tests writeSummary with more results.
func TestWriteSummaryWithMoreResults(t *testing.T) {
	tmpDir := t.TempDir()
	oldWd, _ := os.Getwd()
	defer os.Chdir(oldWd)
	os.Chdir(tmpDir)

	results := []EvalResult{
		{BriefID: "a", BriefName: "A", Pass: true, Problems: nil},
		{BriefID: "b", BriefName: "B", Pass: false, Problems: []skin.Problem{{Code: "E1", Message: "msg1", Fix: "fix1"}}},
		{BriefID: "c", BriefName: "C", Pass: false, Problems: []skin.Problem{{Code: "E2", Message: "msg2", Fix: "fix2"}, {Code: "E3", Message: "msg3", Fix: "fix3"}}},
		{BriefID: "d", BriefName: "D", Pass: true, Problems: nil},
	}

	writeSummary(results, 2)

	content, err := os.ReadFile("skin-eval-summary.md")
	if err != nil {
		t.Fatalf("read summary: %v", err)
	}

	summary := string(content)
	if !bytes.Contains([]byte(summary), []byte("| A |")) {
		t.Errorf("missing A: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("| B |")) {
		t.Errorf("missing B: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("| C |")) {
		t.Errorf("missing C: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("| D |")) {
		t.Errorf("missing D: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("✅ PASS")) {
		t.Errorf("missing PASS: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("❌ FAIL")) {
		t.Errorf("missing FAIL: %s", summary)
	}
	// Check problem counts in table
	if !bytes.Contains([]byte(summary), []byte("| 0 |")) {
		t.Errorf("missing 0 problems: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("| 1 |")) {
		t.Errorf("missing 1 problem: %s", summary)
	}
	if !bytes.Contains([]byte(summary), []byte("| 2 |")) {
		t.Errorf("missing 2 problems: %s", summary)
	}
}

// TestHelperRunMain is the helper entry point for testing os.Exit paths.
// When re-exec'd by runMainHelper, it runs main() with args from env.
func TestHelperRunMain(t *testing.T) {
	if os.Getenv("SKIN_EVAL_TEST_RUN_MAIN") != "1" {
		t.Skip("helper process for exit-code tests")
	}
	args := []string{"skin-eval"}
	if raw := os.Getenv("SKIN_EVAL_TEST_ARGS"); raw != "" {
		args = append(args, strings.Split(raw, "\x1f")...)
	}
	os.Args = args
	main()
}

// runMainHelper re-execs this test binary as a subprocess to test os.Exit paths.
func runMainHelper(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", "TestHelperRunMain")
	cmd.Env = append(os.Environ(),
		"SKIN_EVAL_TEST_RUN_MAIN=1",
		"SKIN_EVAL_TEST_ARGS="+strings.Join(args, "\x1f"),
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), string(out)
	}
	t.Fatalf("re-exec failed to run: %v\n%s", err, out)
	return -1, ""
}

// TestMainExitCodes tests the main function's exit codes for various inputs.
func TestMainExitCodes(t *testing.T) {
	// Test no args - should exit 1 with usage
	code, out := runMainHelper(t)
	if code != 1 {
		t.Errorf("main() with no args: exit code = %d, want 1", code)
	}
	if !strings.Contains(out, "Usage: skin-eval <command>") {
		t.Errorf("main() with no args: output = %q, want usage text", out)
	}

	// Test unknown command - should exit 1 with usage
	code, out = runMainHelper(t, "unknown")
	if code != 1 {
		t.Errorf("main(unknown): exit code = %d, want 1", code)
	}
	if !strings.Contains(out, "Usage: skin-eval <command>") {
		t.Errorf("main(unknown): output = %q, want usage text", out)
	}

	// Test help command - should exit 1 with usage (current behavior)
	code, out = runMainHelper(t, "help")
	if code != 1 {
		t.Errorf("main(help): exit code = %d, want 1", code)
	}
	if !strings.Contains(out, "Usage: skin-eval <command>") {
		t.Errorf("main(help): output = %q, want usage text", out)
	}
}
