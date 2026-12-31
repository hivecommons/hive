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

// rawMaxWidthMediaRE matches an @media prelude gated on max-width — a raw
// breakpoint, the styling debt the form-factor system (RFC #22969 S-18)
// replaces: <html data-ff="…"> classes keyed by js/form-factors.js instead
// of per-sheet width cutoffs.
var rawMaxWidthMediaRE = regexp.MustCompile(`(?s)@media[^{]*max-width[^{]*`)

// rawMaxWidthMediaBaseline is the count of raw max-width @media rules across
// static-src/css/ after the dashboard shell moved its cutoffs to the agreed
// breakpoints (#28376, ruling in #21298 Q2: phone below 640px, tablet below
// 1024px, desktop above), which also merged the topbar's two identical
// tablet-band rules into one. Earlier history: the form-factor wave (RFC
// #22969 S-22) and the skins.css rules that merged alongside it (#23085).
// A ratchet, not a target: the count may go DOWN freely — lower the constant
// in the same PR that removes raw breakpoints — but never up. New per-device
// styling belongs in css/form-factors.css keyed on data-ff.
const rawMaxWidthMediaBaseline = 76

// rawMaxWidthValueRE extracts each raw max-width cutoff literal from an
// @media prelude, so the ratchet below can track WHICH widths are in play:
// swapping one odd width for another keeps the rule count but not this set.
var rawMaxWidthValueRE = regexp.MustCompile(`(?i)max-width:\s*([0-9.]+)\s*(px|rem|em)?`)

// rawMaxWidthValuesAllowed is the set of raw max-width cutoffs allowed in
// static-src/css @media preludes after the shell moved to the agreed
// breakpoints (#28376): phone below 640px, tablet below 1024px, desktop
// above (#21298 Q2). Values not on this list are new breakpoint debt and
// fail the ratchet; the agreed cutoffs (640px, 1024px) and the documented
// very-narrow-phone refinements in the shell sheets (360px, 480px, and the
// coarse-pointer 820px phone-tier edge from js/form-factors.js) are the
// widths new rules should use. A ratchet, not a target: a value may come
// OFF this list freely — remove it in the same PR that retires it — but the
// list may never gain an entry.
var rawMaxWidthValuesAllowed = []string{
	"360px", "480px", "500px", "600px", "620px", "640px", "720px", "760px", "768px",
	"48rem", "800px", "820px", "899px", "900px", "1000px", "1024px", "1100px",
	"1399px", "1400px", "1799px",
}

// TestStyleRatchetRawBreakpoints fails when a new raw max-width breakpoint
// appears outside the form-factor system. The count is per @media rule
// (a comma-joined media list counts once), comments stripped so a
// commented-out rule is not debt.
func TestStyleRatchetRawBreakpoints(t *testing.T) {
	files, err := filepath.Glob("../static-src/css/*.css")
	if err != nil {
		t.Fatalf("globbing static-src/css: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no css sources found under static-src/css")
	}
	total := 0
	for _, path := range files {
		css := cssCommentRE.ReplaceAllString(readStyleRatchetFile(t, path), "")
		total += len(rawMaxWidthMediaRE.FindAllString(css, -1))
	}
	switch {
	case total > rawMaxWidthMediaBaseline:
		t.Errorf("static-src/css has %d raw @media max-width rules, above the baseline of %d.\n"+
			"Breakpoint debt may only go down: key the new rule on <html data-ff=\"…\"> in css/form-factors.css (written by js/form-factors.js) instead of a width cutoff, or remove an existing raw breakpoint so the count stays at or below the baseline. "+
			"When cleanup makes this count lower, lower rawMaxWidthMediaBaseline in pkg/dashboard/webstatic/style_ratchet_test.go to the new value in the same PR.",
			total, rawMaxWidthMediaBaseline)
	case total < rawMaxWidthMediaBaseline:
		t.Logf("static-src/css has %d raw @media max-width rules, below the baseline of %d — lower rawMaxWidthMediaBaseline to %d so the ratchet keeps biting",
			total, rawMaxWidthMediaBaseline, total)
	}
}

// TestStyleRatchetRawBreakpointValues fails when a raw max-width cutoff
// appears that is not on the allowed list. The rule-count ratchet above
// cannot catch a new odd width replacing an old one; this one can. Like the
// count ratchet it reads every static-src/css/*.css file with comments
// stripped, and it collects the value of every max-width token in each raw
// @media prelude (a comma-joined media list contributes one token per arm).
func TestStyleRatchetRawBreakpointValues(t *testing.T) {
	files, err := filepath.Glob("../static-src/css/*.css")
	if err != nil {
		t.Fatalf("globbing static-src/css: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no css sources found under static-src/css")
	}
	allowed := map[string]bool{}
	for _, value := range rawMaxWidthValuesAllowed {
		allowed[value] = true
	}
	seen := map[string]bool{}
	for _, path := range files {
		css := cssCommentRE.ReplaceAllString(readStyleRatchetFile(t, path), "")
		for _, prelude := range rawMaxWidthMediaRE.FindAllString(css, -1) {
			for _, match := range rawMaxWidthValueRE.FindAllStringSubmatch(prelude, -1) {
				seen[match[1]+match[2]] = true
			}
		}
	}
	var unexpected []string
	for value := range seen {
		if !allowed[value] {
			unexpected = append(unexpected, value)
		}
	}
	sort.Strings(unexpected)
	if len(unexpected) > 0 {
		t.Errorf("static-src/css uses raw max-width value(s) %s, which are not on the allowed list.\n"+
			"Breakpoint debt may only go down: use the agreed breakpoints (phone below 640px, tablet below 1024px, desktop above, #21298 Q2) or key the rule on <html data-ff=\"…\"> in css/form-factors.css (written by js/form-factors.js) instead of a width cutoff. "+
			"Retiring a raw width for good? Remove it from rawMaxWidthValuesAllowed in pkg/dashboard/webstatic/style_ratchet_test.go in the same PR.",
			strings.Join(unexpected, ", "))
	}
	var stale []string
	for value := range allowed {
		if !seen[value] {
			stale = append(stale, value)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Logf("allowed raw max-width value(s) %s are no longer used — remove them from rawMaxWidthValuesAllowed so the ratchet keeps biting",
			strings.Join(stale, ", "))
	}
	t.Logf("static-src/css uses %d different raw max-width values (allowed list: %d)", len(seen), len(rawMaxWidthValuesAllowed))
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
