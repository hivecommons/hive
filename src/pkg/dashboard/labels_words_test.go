package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Labels tab's help text is written in short plain sentences (#28843): a
// reader who has never used Hive should not meet a sentence of more than 20
// words. This pins that rule for the Labels tab's own copy, which lives in
// five functions of static-src/js/config-governor.js: renderGovLabels (the
// tab body), renderOutsideBucketsPanel, renderLabelPriorityTable,
// renderReporterTrustBlock and renderHardSuppressEditor. The same file also
// renders the other Governor tabs, so a whole-file check would fail on tabs
// that have not had their plain-words pass yet; the function-scoped check
// keeps this test about the Labels tab only. Setting tooltips
// (settingHelpMark), the config-help line under each control and the tab's
// intro paragraphs are checked. YAML-key enumerations inside yamlHint
// interpolations are replaced by a single word before counting, and stage
// name lists are reference lists, so they are split into their own short
// sentences rather than exempted.

// labelsTabFuncs are the functions whose rendered HTML makes up the Labels
// tab; labelsExtractFunc returns the body of name in src (brace matched from
// its `function name(` header), so edits elsewhere in the shared file cannot
// silently drop the tab's copy out of the check.
var labelsTabFuncs = []string{
	"renderGovLabels",
	"renderOutsideBucketsPanel",
	"renderLabelPriorityTable",
	"renderReporterTrustBlock",
	"renderHardSuppressEditor",
}

func labelsExtractFunc(t *testing.T, src, name string) string {
	t.Helper()
	header := "function " + name
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("function %s not found in config-governor.js", name)
	}
	depth, start := 0, strings.IndexByte(src[i:], '{')
	if start < 0 {
		t.Fatalf("function %s has no body", name)
	}
	start += i
	for j := start; j < len(src); j++ {
		switch src[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[i : j+1]
			}
		}
	}
	t.Fatalf("function %s body is unterminated", name)
	return ""
}

// labelsTooltipRe matches the Labels tab's settingHelpMark calls: a literal
// or variable label, then a tip in a backtick or single-quoted string. The
// single-quoted form covers the clanker-requested notice fields.
var labelsTooltipRe = regexp.MustCompile("settingHelpMark\\('([^']*)',\\s*'([^']*)',\\s*(?:'((?:[^'\\\\]|\\\\.)*)'|([^,]+)),\\s*(`[^`]*`|'(?:[^'\\\\]|\\\\.)*')")

var labelsHelpRe = regexp.MustCompile(`config-help">(.*?)</div>`)

var labelsParaRe = regexp.MustCompile(`<p (?:class|style)="[^"]*">(.*?)</p>`)

var labelsWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var labelsInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var labelsTagRe = regexp.MustCompile(`<[^>]*>`)
var labelsEntityRe = regexp.MustCompile(`&[a-z]+;`)

// labelsTabSentences splits help text into sentences the way a reader does:
// a ., ! or ? followed by whitespace and a capital letter (or an opening
// quote, backtick or bracket) ends a sentence. It mirrors
// featuresTooltipSentences for the Features tab's own pass.
func labelsTabSentences(tip string) []string {
	clean := labelsInterpRe.ReplaceAllString(tip, " X ")
	clean = labelsTagRe.ReplaceAllString(clean, " ")
	clean = labelsEntityRe.ReplaceAllString(clean, " ")
	var out []string
	runes := []rune(clean)
	start := 0
	for i := 0; i < len(runes); i++ {
		if runes[i] != '.' && runes[i] != '!' && runes[i] != '?' {
			continue
		}
		j := i + 1
		for j < len(runes) && unicode.IsSpace(runes[j]) {
			j++
		}
		if j >= len(runes) || j == i+1 {
			continue // no boundary: end of text, or no whitespace after
		}
		if strings.ContainsRune("\"(`", runes[j]) || unicode.IsUpper(runes[j]) {
			out = append(out, strings.TrimSpace(string(runes[start:i])))
			start = j
		}
	}
	out = append(out, strings.TrimSpace(string(runes[start:])))
	return out
}

func TestLabelsTabSentencesAreShort(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-governor.js")
	if err != nil {
		t.Fatalf("reading config-governor.js: %v", err)
	}
	file := string(src)
	var blob strings.Builder
	for _, name := range labelsTabFuncs {
		blob.WriteString(labelsExtractFunc(t, file, name))
		blob.WriteString("\n")
	}
	tab := blob.String()

	marks := labelsTooltipRe.FindAllStringSubmatch(tab, -1)
	if len(marks) < 16 {
		t.Fatalf("found %d settingHelpMark calls in the Labels tab functions, want at least 16 — the tooltip regex drifted", len(marks))
	}
	helps := labelsHelpRe.FindAllStringSubmatch(tab, -1)
	if len(helps) < 15 {
		t.Fatalf("found %d config-help lines in the Labels tab functions, want at least 15 — the help regex drifted", len(helps))
	}
	paras := labelsParaRe.FindAllStringSubmatch(tab, -1)
	if len(paras) < 10 {
		t.Fatalf("found %d intro paragraphs in the Labels tab functions, want at least 10 — the paragraph regex drifted", len(paras))
	}

	check := func(kind, name, text string) {
		for _, s := range labelsTabSentences(text) {
			if n := len(labelsWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %q has a %d-word sentence: %s", kind, name, n, s)
			}
		}
	}
	for _, m := range marks {
		tip := m[5]
		check("tooltip for", m[3]+m[4], tip[1:len(tip)-1])
	}
	for _, m := range helps {
		check("config-help near", "", m[1])
	}
	for _, m := range paras {
		check("paragraph near", "", m[1])
	}
}
