package webstatic

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

type styleRatchetCounts struct {
	inlineStyles   int
	rawColors      int
	rawFontSizes   int
	rawPadding     int
	rawBorderRadii int
}

// These baselines are the current dashboard styling-debt counts measured on
// 2026-09-23 in PR #8584 for #8536, immediately after the
// shared tokens.css layer landed in #8579. They are ratchets, not targets:
// counts may go DOWN freely — lower the matching constant in the same PR that
// removes raw styling — but they must not go UP.
var styleRatchetBaselines = map[string]styleRatchetCounts{
	// v6 carries surfaces v5 does not have (runs section, standby, wavefront
	// fan-out UI); these baselines are v6's own counts, not v5's. The
	// operator page holds eleven more inline styles from v5 markup the top-up
	// merged (raw colors 133→135, raw padding 206→207).
	"operator static/index.html": {
		// Lowered with the dialog element recipes (#28842): field labels,
		// inputs, tables, badges and help notes moved to shared recipes in
		// components.css, and the repeated inline help/callout styles in the
		// Settings tab templates became classes (muted-xs, eyebrow,
		// config-callout).
		inlineStyles:   1315,
		rawColors:      127,
		rawFontSizes:   463,
		rawPadding:     193,
		rawBorderRadii: 170,
	},
	"contributor landing": {
		inlineStyles:   86,
		rawColors:      106,
		rawFontSizes:   197,
		rawPadding:     105,
		rawBorderRadii: 53,
	},
	"hub static pages": {
		// Lowered with the My Hives experience-tiers work (#24418): the
		// typography/color token sweep replaced raw literals with --fs-* /
		// --hub-* tokens, and the new markup's repeated inline styles moved
		// to classes (hive-menu-sep, access-note, alert-panel helpers) so
		// the style= count stays under the old baseline too. Lowered again
		// with the settings popover + Beginner trim (#24595): the popover
		// markup is class-based, so two inline styles went away. Lowered
		// again with the Beginner row menu (#24829): the shared menu
		// builder replaced per-tier inline-styled menu cells. Lowered
		// again after the My Hives header fix (#24901) moved its two
		// one-off inline flex styles into classes.
		inlineStyles:   916,
		rawColors:      389,
		rawFontSizes:   344,
		rawPadding:     160,
		rawBorderRadii: 103,
	},
	"design system preview": {},
}

var (
	styleAttributeStartRE  = regexp.MustCompile(`(?i)\bstyle\s*=\s*["']`)
	doubleStyleAttributeRE = regexp.MustCompile(`(?is)\bstyle\s*=\s*"([^"]*)"`)
	singleStyleAttributeRE = regexp.MustCompile(`(?is)\bstyle\s*=\s*'([^']*)'`)
	styleBlockRE           = regexp.MustCompile(`(?is)<style\b[^>]*>(.*?)</style>`)
	cssCommentRE           = regexp.MustCompile(`(?s)/\*.*?\*/`)
	hexColorRE             = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	colorFunctionRE        = regexp.MustCompile(`(?i)\b(?:rgb|rgba|hsl|hsla)\s*\(`)
	urlFragmentRE          = regexp.MustCompile(`(?i)url\(\s*["']?#[^)]+\)`)
	hrefFragmentRE         = regexp.MustCompile(`(?i)href\s*=\s*["']#[^"']*["']`)
	customPropertyLineRE   = regexp.MustCompile(`^\s*--[-\w]+\s*:`)
	fontSizeRE             = regexp.MustCompile(`(?ims)(^|[;{])\s*font-size\s*:\s*([^;{}]+)`)
	paddingRE              = regexp.MustCompile(`(?ims)(^|[;{])\s*padding(?:-(?:top|right|bottom|left|block|block-start|block-end|inline|inline-start|inline-end))?\s*:\s*([^;{}]+)`)
	borderRadiusRE         = regexp.MustCompile(`(?ims)(^|[;{])\s*border-radius\s*:\s*([^;{}]+)`)
	pxOrRemRE              = regexp.MustCompile(`(?i)[-+]?\d*\.?\d+(?:px|rem)\b`)
	tokenDefinitionRE      = regexp.MustCompile(`(?m)^\s*(--[-_a-zA-Z0-9]+)\s*:`)
	tokenReferenceRE       = regexp.MustCompile(`var\(\s*(--[-_a-zA-Z0-9]+)`)
)

// TestStyleRatchet fails when dashboard raw styling grows on any surface. The
// counters are deliberately simple regexes so the test stays deterministic and
// fast; they count style= attributes even inside scripts/templates because
// those snippets end up in the DOM. Raw value counters inspect inline <style>
// blocks and style attributes; custom-property declaration lines are excluded
// so the legacy token aliases can keep their current literals until migrated.
func TestStyleRatchet(t *testing.T) {
	surfaces := loadStyleRatchetSurfaces(t)
	for _, surface := range surfaces {
		counts := countStyleRatchet(surface.contents)
		t.Logf("%s: style=%d raw-colors=%d raw-font-size=%d raw-padding=%d raw-border-radius=%d",
			surface.name, counts.inlineStyles, counts.rawColors, counts.rawFontSizes, counts.rawPadding, counts.rawBorderRadii)
		baseline := styleRatchetBaselines[surface.name]
		// Linux CI currently sees one additional raw padding token in the operator
		// static page than Darwin local runs; keep the ratchet exact per platform.
		if surface.name == "operator static/index.html" && runtime.GOOS == "linux" && baseline.rawPadding == 236 {
			baseline.rawPadding = 237
		}
		checkStyleRatchet(t, surface.name, counts, baseline)
	}
}

func TestStyleRatchetTokensCSS(t *testing.T) {
	data, err := os.ReadFile("../static/tokens.css")
	if err != nil {
		t.Fatalf("reading tokens.css: %v", err)
	}
	css := string(data)
	if n := len(styleAttributeStartRE.FindAllStringIndex(css, -1)); n != 0 {
		t.Fatalf("tokens.css contains %d style= attributes; token stylesheets must not emit inline style attributes", n)
	}

	defs := map[string]bool{}
	for _, match := range tokenDefinitionRE.FindAllStringSubmatch(css, -1) {
		defs[match[1]] = true
	}
	refs := map[string]bool{}
	for _, match := range tokenReferenceRE.FindAllStringSubmatch(css, -1) {
		refs[match[1]] = true
	}
	var missing []string
	for ref := range refs {
		if !defs[ref] {
			missing = append(missing, ref)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("tokens.css references undefined custom properties via var(): %s", strings.Join(missing, ", "))
	}
	t.Logf("tokens.css: %d custom properties defined, %d var() references checked", len(defs), len(refs))
}

func TestStyleRatchetComponentsCSS(t *testing.T) {
	tokenData, err := os.ReadFile("../static/tokens.css")
	if err != nil {
		t.Fatalf("reading tokens.css: %v", err)
	}
	componentData, err := os.ReadFile("../static/components.css")
	if err != nil {
		t.Fatalf("reading components.css: %v", err)
	}
	css := string(componentData)
	if n := len(styleAttributeStartRE.FindAllStringIndex(css, -1)); n != 0 {
		t.Fatalf("components.css contains %d style= attributes; component stylesheets must not emit inline style attributes", n)
	}
	if n := countRawColors(css); n != 0 {
		t.Fatalf("components.css contains %d raw color literals/functions; component recipes must use tokens", n)
	}
	if n := countRawDeclarations(css, fontSizeRE, false); n != 0 {
		t.Fatalf("components.css contains %d raw font-size declarations; component recipes must use tokens", n)
	}
	if n := countRawDeclarations(css, paddingRE, true); n != 0 {
		t.Fatalf("components.css contains %d raw padding declarations; component recipes must use tokens", n)
	}
	if n := countRawDeclarations(css, borderRadiusRE, false); n != 0 {
		t.Fatalf("components.css contains %d raw border-radius declarations; component recipes must use tokens", n)
	}
	if matches := pxOrRemRE.FindAllString(cssCommentRE.ReplaceAllString(css, ""), -1); len(matches) != 0 {
		t.Fatalf("components.css contains raw px/rem values outside tokens: %s", strings.Join(matches, ", "))
	}

	defs := map[string]bool{}
	for _, match := range tokenDefinitionRE.FindAllStringSubmatch(string(tokenData)+"\n"+css, -1) {
		defs[match[1]] = true
	}
	refs := map[string]bool{}
	for _, match := range tokenReferenceRE.FindAllStringSubmatch(css, -1) {
		refs[match[1]] = true
	}
	var missing []string
	for ref := range refs {
		if !defs[ref] {
			missing = append(missing, ref)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("components.css references undefined custom properties via var(): %s", strings.Join(missing, ", "))
	}
	t.Logf("components.css: %d var() references checked", len(refs))
}

type styleRatchetSurface struct {
	name     string
	contents string
}

// The rules and the individual cutoffs are separate ratchets. One comma-joined
// @media can have several max-width arms. Lower both baselines in the PR that
// removes raw widths. Use --bp-phone, --bp-tablet and --bp-desktop for viewport
// bands (#21298 Q2), or data-ff for device-specific styling (#22969 S-18).
const rawMaxWidthMediaBaseline = 65

// Each width has its own ceiling so even replacing one legacy cutoff with
// another already in use cannot increase the latter's count. The first token
// migration (#21298) retired 1000px and nine uses of 640px.
var rawMaxWidthValuesAllowed = map[string]int{
	"360px": 1, "480px": 9, "500px": 1, "600px": 7, "620px": 3, "640px": 12,
	"720px": 5, "760px": 2, "768px": 5, "48rem": 1, "800px": 2, "820px": 13,
	"899px": 2, "900px": 4, "1024px": 10, "1100px": 1, "1399px": 2, "1400px": 1, "1799px": 1,
}

var rawMaxWidthValueRE = regexp.MustCompile("(?i)\\bmax-width\\s*:\\s*([^)]*)")

// Count the sources before token expansion. A declaration or a container
// query can constrain a component without introducing a viewport breakpoint.
func countRawBreakpoints(css []byte) (int, map[string]int) {
	rules := 0
	values := map[string]int{}
	for _, prelude := range mediaPreludeRE.FindAll(stripCSSComments(css), -1) {
		matches := rawMaxWidthValueRE.FindAllSubmatch(prelude, -1)
		if len(matches) != 0 {
			rules++
		}
		for _, match := range matches {
			value := strings.ToLower(strings.TrimSpace(string(match[1])))
			values[value]++
		}
	}
	return rules, values
}

func TestStyleRatchetRawBreakpoints(t *testing.T) {
	files, err := filepath.Glob("../static-src/css/*.css")
	if err != nil {
		t.Fatalf("globbing static-src/css: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no css sources found under static-src/css")
	}
	total := 0
	seen := map[string]int{}
	for _, path := range files {
		rules, values := countRawBreakpoints([]byte(readStyleRatchetFile(t, path)))
		total += rules
		for value, count := range values {
			seen[value] += count
		}
	}
	const guidance = "Use @media (--bp-phone) below 640px, (--bp-tablet) from 640px to below 1024px, or (--bp-desktop) from 1024px. For device-specific rules use data-ff."
	if total > rawMaxWidthMediaBaseline {
		t.Errorf("static-src/css has %d raw max-width media rules, above the baseline of %d. %s", total, rawMaxWidthMediaBaseline, guidance)
	} else if total < rawMaxWidthMediaBaseline {
		t.Logf("lower rawMaxWidthMediaBaseline to %d in this PR", total)
	}
	for value, count := range seen {
		if limit := rawMaxWidthValuesAllowed[value]; count > limit {
			t.Errorf("static-src/css has %d raw max-width occurrences of %q, above the baseline of %d. %s", count, value, limit, guidance)
		}
	}
	for value, limit := range rawMaxWidthValuesAllowed {
		if seen[value] < limit {
			t.Logf("lower rawMaxWidthValuesAllowed[%q] to %d in this PR, removing the entry at zero", value, seen[value])
		}
	}
}

func TestStyleRatchetRawBreakpointValues(t *testing.T) {
	const css = "/* @media (max-width: 123px) {} */\n" +
		"@media (--bp-phone) { .card { max-width: 640px; } }\n" +
		"@container (max-width: 500px) { .card { display: block; } }\n" +
		"@media (max-width: 640px), ((pointer: coarse) and (max-width: 820px)) { .a {} }\n" +
		"@media (--bp-desktop) and (MAX-WIDTH : 640PX) { .b {} }"
	rules, values := countRawBreakpoints([]byte(css))
	if rules != 2 || len(values) != 2 || values["640px"] != 2 || values["820px"] != 1 {
		t.Fatalf("want two rules and three raw cutoffs, got %d rules with %v", rules, values)
	}
}

func loadStyleRatchetSurfaces(t *testing.T) []styleRatchetSurface {
	t.Helper()
	return []styleRatchetSurface{
		{
			name:     "operator static/index.html",
			contents: readStyleRatchetFile(t, "../static/index.html"),
		},
		{
			name:     "contributor landing",
			contents: readStyleRatchetFile(t, "../contribute_landing.go"),
		},
		{
			name:     "hub static pages",
			contents: readStyleRatchetGlob(t, "../../hub/static/*.html", "../../hub/assets/*.html"),
		},
		{
			name:     "design system preview",
			contents: readStyleRatchetFile(t, "../static/design-system.html"),
		},
	}
}

func readStyleRatchetFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

func readStyleRatchetGlob(t *testing.T, patterns ...string) string {
	t.Helper()
	var paths []string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("globbing %s: %v", pattern, err)
		}
		paths = append(paths, matches...)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		t.Fatalf("no hub HTML files matched %v", patterns)
	}
	var b strings.Builder
	for _, path := range paths {
		b.WriteString(readStyleRatchetFile(t, path))
		b.WriteByte('\n')
	}
	return b.String()
}

func countStyleRatchet(contents string) styleRatchetCounts {
	css := styleContexts(contents)
	return styleRatchetCounts{
		inlineStyles:   len(styleAttributeStartRE.FindAllStringIndex(contents, -1)),
		rawColors:      countRawColors(css),
		rawFontSizes:   countRawDeclarations(css, fontSizeRE, false),
		rawPadding:     countRawDeclarations(css, paddingRE, true),
		rawBorderRadii: countRawDeclarations(css, borderRadiusRE, false),
	}
}

func styleContexts(contents string) string {
	var contexts []string
	for _, match := range styleBlockRE.FindAllStringSubmatch(contents, -1) {
		contexts = append(contexts, match[1])
	}
	for _, re := range []*regexp.Regexp{doubleStyleAttributeRE, singleStyleAttributeRE} {
		for _, match := range re.FindAllStringSubmatch(contents, -1) {
			contexts = append(contexts, match[1])
		}
	}
	return strings.Join(contexts, "\n")
}

func countRawColors(css string) int {
	css = cssCommentRE.ReplaceAllString(css, "")
	total := 0
	for _, line := range strings.Split(css, "\n") {
		if customPropertyLineRE.MatchString(line) {
			continue
		}
		line = urlFragmentRE.ReplaceAllString(line, "")
		line = hrefFragmentRE.ReplaceAllString(line, "")
		total += len(hexColorRE.FindAllStringIndex(line, -1))
		total += len(colorFunctionRE.FindAllStringIndex(line, -1))
	}
	return total
}

func countRawDeclarations(css string, re *regexp.Regexp, requirePxOrRem bool) int {
	css = cssCommentRE.ReplaceAllString(css, "")
	total := 0
	for _, match := range re.FindAllStringSubmatch(css, -1) {
		value := strings.TrimSpace(strings.ToLower(match[2]))
		if strings.HasPrefix(value, "var(") {
			continue
		}
		if requirePxOrRem && !pxOrRemRE.MatchString(value) {
			continue
		}
		total++
	}
	return total
}

func checkStyleRatchet(t *testing.T, surface string, got, baseline styleRatchetCounts) {
	t.Helper()
	for _, counter := range []struct {
		name     string
		got      int
		baseline int
	}{
		{"style= attributes", got.inlineStyles, baseline.inlineStyles},
		{"raw color literals/functions", got.rawColors, baseline.rawColors},
		{"raw font-size declarations", got.rawFontSizes, baseline.rawFontSizes},
		{"raw padding declarations", got.rawPadding, baseline.rawPadding},
		{"raw border-radius declarations", got.rawBorderRadii, baseline.rawBorderRadii},
	} {
		switch {
		case counter.got > counter.baseline:
			t.Errorf("%s has %d %s, above the baseline of %d.\n"+
				"Dashboard styling debt may only go down: remove the new inline/raw styling or convert existing styling to tokens so the count stays at or below the baseline. "+
				"When cleanup makes this count lower, edit styleRatchetBaselines in pkg/dashboard/webstatic/style_ratchet_test.go to the new value in the same PR.",
				surface, counter.got, counter.name, counter.baseline)
		case counter.got < counter.baseline:
			t.Logf("%s has %d %s, below the baseline of %d — lower styleRatchetBaselines[%q].%s to %d so the ratchet keeps biting",
				surface, counter.got, counter.name, counter.baseline, surface, counterFieldName(counter.name), counter.got)
		}
	}
}

func counterFieldName(counter string) string {
	switch counter {
	case "style= attributes":
		return "inlineStyles"
	case "raw color literals/functions":
		return "rawColors"
	case "raw font-size declarations":
		return "rawFontSizes"
	case "raw padding declarations":
		return "rawPadding"
	case "raw border-radius declarations":
		return "rawBorderRadii"
	default:
		return fmt.Sprintf("%q", counter)
	}
}
