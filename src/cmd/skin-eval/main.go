package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// Brief represents a plain-language design brief for a skin.
type Brief struct {
	ID          string
	Name        string
	Mood        string
	Palette     string
	FormFactors []string
	Surfaces    []string
	Description string
	MustHave    MustHave
	Layout      LayoutSpec
	Charts      ChartsSpec
	Widgets     []WidgetSpec
	Assets      []AssetSpec
	License     string
}

// MustHave contains the required skin properties from the brief.
type MustHave struct {
	Density   string
	Corners   string
	Shadows   string
	Motion    string
	TypeScale float64
	BaseTheme string
	Tokens    map[string]string
	Fonts     FontSpec
	CustomCSS string
}

// FontSpec describes font choices.
type FontSpec struct {
	UI   string
	Mono string
}

// LayoutSpec describes layout requirements.
type LayoutSpec struct {
	Desktop LayoutDetail
	Tablet  LayoutDetail
	Phone   LayoutDetail
	TV      LayoutDetail
	Wide    LayoutDetail
}

// LayoutDetail describes layout for a form factor.
type LayoutDetail struct {
	Order     []string
	Spans     map[string]string
	Regions   map[string][]string
	Hide      []string
	Collapse  []string
	Only      bool
	BottomBar []string
	Playlist  []string
	Interval  string
	TypeScale float64
}

// ChartsSpec describes chart requirements.
type ChartsSpec struct {
	Series       string
	Share        string
	Gauge        string
	Distribution string
	Gridlines    string
	Curve        string
	Palette      []string
	Range        string
}

// WidgetSpec describes a widget configuration.
type WidgetSpec struct {
	Key   string
	Tiles []string
	Chart string
	Range string
	Size  string
}

// AssetSpec describes an asset.
type AssetSpec struct {
	Name        string
	Description string
}

// EvalResult holds the evaluation result for one brief.
type EvalResult struct {
	BriefID   string
	BriefName string
	Pass      bool
	Problems  []skin.Problem
	SkinDoc   *skin.Skin
	Error     string
}

// Baseline stores the committed baseline pass count.
type Baseline struct {
	PassCount int `json:"pass_count"`
	Total     int `json:"total"`
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	switch cmd {
	case "run":
		runEval()
	case "baseline":
		updateBaseline()
	case "check":
		checkRegression()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println("Usage: skin-eval <command>")
	fmt.Println("Commands:")
	fmt.Println("  run       Evaluate all briefs and output results")
	fmt.Println("  baseline  Update the committed baseline (use after verified green)")
	fmt.Println("  check     Check for regression against baseline (exit 1 on regression)")
}

func runEval() {
	briefsDir := "../testdata/skin-eval/briefs"
	results, err := evaluateAll(briefsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evaluation failed: %v\n", err)
		os.Exit(1)
	}

	// Print summary
	passCount := 0
	for _, r := range results {
		status := "PASS"
		if !r.Pass {
			status = "FAIL"
		}
		fmt.Printf("[%s] %s (%s)\n", status, r.BriefName, r.BriefID)
		if !r.Pass {
			for _, p := range r.Problems {
				fmt.Printf("  %s: %s\n  Fix: %s\n", p.Code, p.Message, p.Fix)
			}
			if r.Error != "" {
				fmt.Printf("  Error: %s\n", r.Error)
			}
		}
		if r.Pass {
			passCount++
		}
	}

	fmt.Printf("\nSummary: %d/%d passed\n", passCount, len(results))

	// Write JSON output for CI
	output := map[string]any{
		"total":   len(results),
		"passed":  passCount,
		"failed":  len(results) - passCount,
		"results": results,
	}
	jsonOut, _ := json.MarshalIndent(output, "", "  ")
	if err := os.WriteFile("skin-eval-results.json", jsonOut, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to write results: %v\n", err)
	}

	// Also write summary for GitHub Actions step summary
	writeSummary(results, passCount)
}

func evaluateAll(briefsDir string) ([]EvalResult, error) {
	entries, err := os.ReadDir(briefsDir)
	if err != nil {
		return nil, fmt.Errorf("read briefs dir: %w", err)
	}

	var results []EvalResult
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		path := filepath.Join(briefsDir, entry.Name())
		result, err := evaluateBrief(path)
		if err != nil {
			results = append(results, EvalResult{
				BriefID:   strings.TrimSuffix(entry.Name(), ".md"),
				BriefName: "Unknown",
				Pass:      false,
				Error:     err.Error(),
			})
			continue
		}
		results = append(results, result)
	}

	// Sort by brief ID for stable output
	sort.Slice(results, func(i, j int) bool {
		return results[i].BriefID < results[j].BriefID
	})

	return results, nil
}

func evaluateBrief(path string) (EvalResult, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return EvalResult{}, fmt.Errorf("read brief: %w", err)
	}

	brief, err := parseBrief(string(content), filepath.Base(path))
	if err != nil {
		return EvalResult{}, fmt.Errorf("parse brief: %w", err)
	}

	// Generate skin document from brief
	skinDoc := generateSkin(brief)

	// Validate using skin package
	problems := skin.Check(skinDoc)
	pass := len(problems) == 0

	// Compute digest if valid
	if pass {
		digest, err := skin.Digest(skinDoc)
		if err == nil {
			skinDoc.Digest = digest
		}
	}

	return EvalResult{
		BriefID:   brief.ID,
		BriefName: brief.Name,
		Pass:      pass,
		Problems:  problems,
		SkinDoc:   skinDoc,
	}, nil
}

func parseBrief(content, filename string) (Brief, error) {
	brief := Brief{
		ID: strings.TrimSuffix(filename, ".md"),
	}

	lines := strings.Split(content, "\n")
	var currentSection string
	var inMustHave bool
	var inLayout bool
	var inCharts bool
	var inWidgets bool
	var inAssets bool
	var currentLayoutFormFactor string

	brief.MustHave.Tokens = make(map[string]string)
	brief.Layout.Desktop = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	brief.Layout.Tablet = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	brief.Layout.Phone = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	brief.Layout.TV = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}
	brief.Layout.Wide = LayoutDetail{Spans: make(map[string]string), Regions: make(map[string][]string)}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		// Subsection headers (## or ###)
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			prefixLen := 3
			if strings.HasPrefix(trimmed, "### ") {
				prefixLen = 4
			}
			subsection := strings.TrimSpace(trimmed[prefixLen:])
			currentSection = subsection
			inMustHave = false
			inLayout = false
			inCharts = false
			inWidgets = false
			inAssets = false
			if subsection == "Must have" {
				inMustHave = true
			} else if subsection == "Layout" {
				inLayout = true
			} else if subsection == "Charts" {
				inCharts = true
			} else if subsection == "Widgets" {
				inWidgets = true
			} else if subsection == "Assets" {
				inAssets = true
			} else if subsection == "Description" {
				// Description section - will be handled by key-value
			}
			continue
		}

		// Form factor sub-headers in Layout
		if inLayout && strings.HasPrefix(trimmed, "- ") && strings.Contains(trimmed, ":") {
			parts := strings.SplitN(trimmed[2:], ":", 2)
			if len(parts) == 2 {
				formFactor := strings.TrimSpace(parts[0])
				if formFactor == "Desktop" || formFactor == "Tablet" || formFactor == "Phone" || formFactor == "TV" || formFactor == "Wide" {
					currentLayoutFormFactor = strings.ToLower(formFactor)
				}
			}
			continue
		}

		// Key-value pairs (with or without leading dash)
		kvLine := strings.TrimPrefix(trimmed, "- ")
		if strings.Contains(kvLine, ":") {
			parts := strings.SplitN(kvLine, ":", 2)
			key := strings.TrimSpace(parts[0])
			value := strings.TrimSpace(parts[1])

			switch {
			case key == "Mood" || key == "**Mood**":
				brief.Mood = strings.Trim(value, "*")
			case key == "Palette" || key == "**Palette**":
				brief.Palette = strings.Trim(value, "*")
			case key == "Form factors" || key == "**Form factors**":
				brief.FormFactors = parseList(strings.Trim(value, "*"))
			case key == "Surfaces" || key == "**Surfaces**":
				brief.Surfaces = parseList(strings.Trim(value, "*"))
			case key == "Description" && !inMustHave && !inLayout && !inCharts && !inWidgets && !inAssets:
				brief.Description = value
			case key == "License":
				brief.License = value
			case inMustHave:
				parseMustHave(key, value, &brief.MustHave)
			case inLayout && currentLayoutFormFactor != "":
				parseLayout(key, value, currentLayoutFormFactor, &brief.Layout)
			case inCharts:
				parseCharts(key, value, &brief.Charts)
			case inWidgets:
				parseWidgets(key, value, &brief.Widgets)
			case inAssets:
				parseAssets(key, value, &brief.Assets)
			}
		}

		// List items in Description (before any section)
		if brief.Description == "" && strings.HasPrefix(trimmed, "- ") && currentSection == "" {
			if brief.Description != "" {
				brief.Description += " "
			}
			brief.Description += strings.TrimSpace(trimmed[2:])
		}

		// Bare values after section headers (e.g., ## License followed by CC-BY-4.0)
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			// Already handled above
		} else if currentSection == "License" && brief.License == "" && trimmed != "" && !strings.HasPrefix(trimmed, "-") {
			brief.License = trimmed
		}
	}

	// Extract name from first heading
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "# Brief:") {
			brief.Name = strings.TrimSpace(strings.TrimPrefix(line, "# Brief:"))
			break
		}
	}

	return brief, nil
}
func parseList(value string) []string {
	value = strings.Trim(value, "[]")
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	var result []string
	for _, p := range parts {
		result = append(result, strings.TrimSpace(p))
	}
	return result
}

func parseMustHave(key, value string, mh *MustHave) {
	switch key {
	case "Density":
		mh.Density = value
	case "Corners":
		mh.Corners = value
	case "Shadows":
		mh.Shadows = value
	case "Motion":
		mh.Motion = value
	case "Type scale":
		fmt.Sscanf(value, "%f", &mh.TypeScale)
	case "Base theme":
		mh.BaseTheme = value
	case "Custom tokens":
		// Parse token mappings like "--surface-0: #f6f4ef, --brand: #6b8e5c"
		tokens := strings.Split(value, ",")
		for _, t := range tokens {
			kv := strings.SplitN(strings.TrimSpace(t), ":", 2)
			if len(kv) == 2 {
				mh.Tokens[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
			}
		}
	case "Fonts":
		// Parse "ui: 'Inter', mono: 'SF Mono'"
		fontParts := strings.Split(value, ",")
		for _, fp := range fontParts {
			kv := strings.SplitN(strings.TrimSpace(fp), ":", 2)
			if len(kv) == 2 {
				k := strings.TrimSpace(kv[0])
				v := strings.Trim(strings.TrimSpace(kv[1]), "'\"")
				if k == "ui" {
					mh.Fonts.UI = v
				} else if k == "mono" {
					mh.Fonts.Mono = v
				}
			}
		}
	case "Custom CSS":
		mh.CustomCSS = value
	}
}

func parseLayout(key, value, formFactor string, layout *LayoutSpec) {
	var detail *LayoutDetail
	switch formFactor {
	case "desktop":
		detail = &layout.Desktop
	case "tablet":
		detail = &layout.Tablet
	case "phone":
		detail = &layout.Phone
	case "tv":
		detail = &layout.TV
	case "wide":
		detail = &layout.Wide
	default:
		return
	}

	switch key {
	case "Order":
		detail.Order = parseList(value)
	case "Spans":
		parseStringMap(value, detail.Spans)
	case "Regions":
		parseStringSliceMap(value, detail.Regions)
	case "Hide":
		detail.Hide = parseList(value)
	case "Collapse":
		detail.Collapse = parseList(value)
	case "Only":
		detail.Only = value == "true"
	case "Bottom bar":
		detail.BottomBar = parseList(value)
	case "Playlist":
		detail.Playlist = parseList(value)
	case "Interval":
		detail.Interval = value
	case "Type scale":
		fmt.Sscanf(value, "%f", &detail.TypeScale)
	}
}

func parseStringMap(value string, m map[string]string) {
	value = strings.Trim(value, "{}")
	if value == "" {
		return
	}
	parts := strings.Split(value, ",")
	for _, p := range parts {
		kv := strings.SplitN(strings.TrimSpace(p), ":", 2)
		if len(kv) == 2 {
			m[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
		}
	}
}

func parseStringSliceMap(value string, m map[string][]string) {
	value = strings.Trim(value, "{}")
	if value == "" {
		return
	}
	// Simple parsing for "key: [a, b], key2: [c]"
	// This is a simplified parser; briefs use simpler formats
	parts := strings.Split(value, "],")
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if !strings.Contains(p, ":") {
			continue
		}
		kv := strings.SplitN(p, ":", 2)
		if len(kv) == 2 {
			key := strings.TrimSpace(kv[0])
			vals := strings.Trim(strings.TrimSpace(kv[1]), "[]")
			m[key] = parseList("[" + vals + "]")
		}
	}
}

func parseCharts(key, value string, cs *ChartsSpec) {
	switch key {
	case "Series":
		cs.Series = value
	case "Share":
		cs.Share = value
	case "Gauge":
		cs.Gauge = value
	case "Distribution":
		cs.Distribution = value
	case "Gridlines":
		cs.Gridlines = value
	case "Curve":
		cs.Curve = value
	case "Palette":
		cs.Palette = parseList(value)
	case "Range":
		cs.Range = value
	}
}

func parseWidgets(key, value string, widgets *[]WidgetSpec) {
	// Widget lines like "overview.kpis: tiles [a, b], chart bars, range 7d"
	if strings.Contains(key, ".") && strings.Contains(value, "tiles") {
		parts := strings.SplitN(value, "tiles", 2)
		key = strings.TrimSpace(key)
		tiles := parseList(strings.TrimSpace(parts[1]))
		ws := WidgetSpec{Key: key, Tiles: tiles}

		// Parse remaining for chart and range
		remaining := parts[1]
		if idx := strings.Index(remaining, "chart"); idx >= 0 {
			after := remaining[idx+5:]
			ws.Chart = strings.TrimSpace(strings.Split(after, ",")[0])
		}
		if idx := strings.Index(remaining, "range"); idx >= 0 {
			after := remaining[idx+5:]
			ws.Range = strings.TrimSpace(strings.Split(after, ",")[0])
		}
		if idx := strings.Index(remaining, "size"); idx >= 0 {
			after := remaining[idx+4:]
			ws.Size = strings.TrimSpace(strings.Split(after, ",")[0])
		}
		*widgets = append(*widgets, ws)
	}
}

func parseAssets(key, value string, assets *[]AssetSpec) {
	if key == "Name" || key == "Description" {
		// Simple parsing for asset list
		*assets = append(*assets, AssetSpec{Name: key, Description: value})
	}
}

func generateSkin(brief Brief) *skin.Skin {
	// Build the skin document from the brief
	tokens := brief.MustHave.Tokens
	if tokens == nil {
		tokens = make(map[string]string)
	}

	// Add fonts to tokens if specified
	if brief.MustHave.Fonts.UI != "" {
		tokens["--font-ui"] = brief.MustHave.Fonts.UI
	}
	if brief.MustHave.Fonts.Mono != "" {
		tokens["--font-mono"] = brief.MustHave.Fonts.Mono
	}

	// Build layouts
	layouts := skin.Layouts{}
	surfaces := brief.Surfaces
	if len(surfaces) == 0 {
		surfaces = []string{"spoke"}
	}

	for _, surface := range surfaces {
		ffs := skin.FormFactorLayouts{}
		layoutMap := map[string]LayoutDetail{
			"base":    {Order: []string{"overview-section", "agents-section", "runs-section", "review-queue-section", "repos-section", "inbox-section"}},
			"desktop": brief.Layout.Desktop,
			"tablet":  brief.Layout.Tablet,
			"phone":   brief.Layout.Phone,
			"tv":      brief.Layout.TV,
			"wide":    brief.Layout.Wide,
		}

		for ff, detail := range layoutMap {
			if ff != "base" && len(detail.Order) == 0 && len(detail.Spans) == 0 && len(detail.Hide) == 0 && len(detail.Collapse) == 0 {
				continue
			}
			layout := skin.Layout{
				Order:    detail.Order,
				Hide:     detail.Hide,
				Collapse: detail.Collapse,
				Only:     detail.Only,
				Spans:    detail.Spans,
				Regions:  detail.Regions,
				Widgets:  make(map[string]skin.Widget),
			}
			for _, ws := range brief.Widgets {
				layout.Widgets[ws.Key] = skin.Widget{
					Tiles: ws.Tiles,
					Chart: ws.Chart,
					Range: ws.Range,
				}
			}
			ffs[ff] = layout
		}
		if len(ffs) > 0 {
			layouts[surface] = ffs
		}
	}

	// Build charts
	var charts *skin.Charts
	if brief.Charts.Series != "" || brief.Charts.Share != "" || len(brief.Charts.Palette) > 0 {
		charts = &skin.Charts{
			Defaults:  make(map[string]string),
			Palette:   brief.Charts.Palette,
			Gridlines: brief.Charts.Gridlines,
			Curve:     brief.Charts.Curve,
		}
		if brief.Charts.Series != "" {
			charts.Defaults["series"] = brief.Charts.Series
		}
		if brief.Charts.Share != "" {
			charts.Defaults["share"] = brief.Charts.Share
		}
		if brief.Charts.Gauge != "" {
			charts.Defaults["gauge"] = brief.Charts.Gauge
		}
		if brief.Charts.Distribution != "" {
			charts.Defaults["distribution"] = brief.Charts.Distribution
		}
	}

	// Build feel
	var feel *skin.Feel
	if brief.MustHave.Density != "" || brief.MustHave.Corners != "" || brief.MustHave.Shadows != "" || brief.MustHave.Motion != "" || brief.MustHave.TypeScale != 0 {
		feel = &skin.Feel{
			Density:   brief.MustHave.Density,
			Corners:   brief.MustHave.Corners,
			Shadows:   brief.MustHave.Shadows,
			Motion:    brief.MustHave.Motion,
			TypeScale: brief.MustHave.TypeScale,
		}
	}

	// Build assets
	assets := make(map[string]string)
	for _, a := range brief.Assets {
		// For eval, we use placeholder data URIs
		assets[a.Name] = "data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHdpZHRoPSIxIiBoZWlnaHQ9IjEiPjwvc3ZnPg=="
	}

	// Create the skin
	sk := &skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID:          "eval/" + brief.ID,
			Name:        brief.Name,
			Version:     "1.0.0",
			Description: brief.Description,
			Author:      "skin-eval",
			License:     brief.License,
			Tags:        []string{"eval"},
			Surfaces:    surfaces,
		},
		Spec: skin.Spec{
			Theme: skin.ThemeSpec{
				Base: brief.MustHave.BaseTheme,
				Theme: theme.Theme{
					Tokens:    tokens,
					Fonts:     theme.ThemeFonts{UI: brief.MustHave.Fonts.UI, Mono: brief.MustHave.Fonts.Mono},
					CustomCSS: brief.MustHave.CustomCSS,
				},
			},
			Feel:    feel,
			Layouts: layouts,
			Charts:  charts,
			Assets:  assets,
		},
	}

	return sk
}

func writeSummary(results []EvalResult, passCount int) {
	var sb strings.Builder
	sb.WriteString("### Skin Eval Nightly Report\n\n")
	sb.WriteString(fmt.Sprintf("**Total:** %d  \n", len(results)))
	sb.WriteString(fmt.Sprintf("**Passed:** %d  \n", passCount))
	sb.WriteString(fmt.Sprintf("**Failed:** %d  \n\n", len(results)-passCount))

	sb.WriteString("| Brief | Status | Problems |\n")
	sb.WriteString("|-------|--------|----------|\n")
	for _, r := range results {
		status := "✅ PASS"
		if !r.Pass {
			status = "❌ FAIL"
		}
		problemCount := len(r.Problems)
		sb.WriteString(fmt.Sprintf("| %s | %s | %d |\n", r.BriefName, status, problemCount))
	}

	if err := os.WriteFile("skin-eval-summary.md", []byte(sb.String()), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to write summary: %v\n", err)
	}
}

func updateBaseline() {
	briefsDir := "../testdata/skin-eval/briefs"
	results, err := evaluateAll(briefsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evaluation failed: %v\n", err)
		os.Exit(1)
	}

	passCount := 0
	for _, r := range results {
		if r.Pass {
			passCount++
		}
	}

	baseline := Baseline{
		PassCount: passCount,
		Total:     len(results),
	}

	data, err := json.MarshalIndent(baseline, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal baseline: %v\n", err)
		os.Exit(1)
	}

	if err := os.WriteFile("../testdata/skin-eval/baseline.json", data, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write baseline: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Baseline updated: %d/%d passing\n", passCount, len(results))
}

func checkRegression() {
	baselinePath := "../testdata/skin-eval/baseline.json"
	data, err := os.ReadFile(baselinePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read baseline: %v\n", err)
		os.Exit(1)
	}

	var baseline Baseline
	if err := json.Unmarshal(data, &baseline); err != nil {
		fmt.Fprintf(os.Stderr, "parse baseline: %v\n", err)
		os.Exit(1)
	}

	briefsDir := "../testdata/skin-eval/briefs"
	results, err := evaluateAll(briefsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evaluation failed: %v\n", err)
		os.Exit(1)
	}

	passCount := 0
	for _, r := range results {
		if r.Pass {
			passCount++
		}
	}

	fmt.Printf("Baseline: %d/%d passing\n", baseline.PassCount, baseline.Total)
	fmt.Printf("Current:  %d/%d passing\n", passCount, len(results))

	if passCount < baseline.PassCount {
		fmt.Printf("REGRESSION: %d fewer passing (was %d, now %d)\n", baseline.PassCount-passCount, baseline.PassCount, passCount)
		os.Exit(1)
	}

	fmt.Println("No regression detected.")
}
