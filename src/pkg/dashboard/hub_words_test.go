package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Hub tab's help text is written in short plain sentences (#28843): a
// reader who has never used Hive should not meet a sentence of more than 20
// words. This pins that rule for the Hub tab's own copy, all of which lives
// in static-src/js/config-hub.js: the settingHelpMark tooltips of renderGovHub
// and renderFilterWithMode (literal or variable label, backtick or
// single-quoted tip), the tips and help lines renderHubSettingsParity passes
// to its local toggle/text/num/select/secret/list/mark helpers (each tip is
// the last single-quoted argument before the closing ")}", each help line is
// a literal concatenated with live or restart), the tab's config-help and
// config-hint lines, and the option-label literals of renderGovHub's ternary
// expressions (the work-lane notes next to the ClankeR-run role list). The
// Dashboard URL field the tab renders comes from config-tabs.js and belongs
// to that shared file, not this check. YAML-key enumerations inside ${...}
// interpolations are replaced by a single word before counting.

var hubTooltipRe = regexp.MustCompile("settingHelpMark\\('([^']*)', '([^']*)', ('[^']*'|[^,]+), (`[^`]*`|'(?:[^'\\\\]|\\\\.)*)")

// hubParityTipRe matches the last single-quoted argument of the parity
// helpers' call sites: every tip ends the call as ', 'tip')}'.
var hubParityTipRe = regexp.MustCompile(`,\s*'((?:[^'\\]|\\.)*)'\s*\)\}`)

// hubParityHelpRe matches the parity section's help lines, which are always
// a literal joined to the shared live/restart suffix.
var hubParityHelpRe = regexp.MustCompile(`'((?:[^'\\]|\\.)*)'\s*\+\s*(?:live|restart)`)

var hubHelpRe = regexp.MustCompile(`class="config-help[^"]*">(.*?)</div>`)

var hubHintRe = regexp.MustCompile(`class="config-hint[^"]*">(.*?)</div>`)

// hubTernaryRe matches the single-quoted literal of every ternary in
// renderGovHub, which is where the work-lane option labels live.
var hubTernaryRe = regexp.MustCompile(`\?\s*'((?:[^'\\\n]|\\.)*)'`)

// hubExtractFunc returns the body of name in src (brace matched from its
// `function name(` header), so edits elsewhere in the file cannot silently
// drop the tab's copy out of the check.
func hubExtractFunc(t *testing.T, src, name string) string {
	t.Helper()
	header := "function " + name
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("function %s not found in config-hub.js", name)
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

var hubWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var hubInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var hubTagRe = regexp.MustCompile(`<[^>]*>`)
var hubEntityRe = regexp.MustCompile(`&[a-z]+;`)

// hubTabSentences splits help text into sentences the way a reader does: a
// ., ! or ? followed by whitespace and a capital letter (or an opening quote,
// backtick or bracket) ends a sentence. It mirrors featuresTooltipSentences
// and labelsTabSentences for the Hub tab's own pass.
func hubTabSentences(tip string) []string {
	clean := hubInterpRe.ReplaceAllString(tip, " X ")
	clean = hubTagRe.ReplaceAllString(clean, " ")
	clean = hubEntityRe.ReplaceAllString(clean, " ")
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

func TestHubTabSentencesAreShort(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-hub.js")
	if err != nil {
		t.Fatalf("reading config-hub.js: %v", err)
	}
	file := string(src)

	check := func(kind, name, text string) {
		for _, s := range hubTabSentences(text) {
			if n := len(hubWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %q has a %d-word sentence: %s", kind, name, n, s)
			}
		}
	}

	marks := hubTooltipRe.FindAllStringSubmatch(file, -1)
	if len(marks) < 30 {
		t.Fatalf("found %d settingHelpMark calls in config-hub.js, want at least 30 — the tooltip regex drifted", len(marks))
	}
	for _, m := range marks {
		tip := m[4]
		check("tooltip for", m[3], tip[1:len(tip)-1])
	}

	parity := hubExtractFunc(t, file, "renderHubSettingsParity")
	tips := hubParityTipRe.FindAllStringSubmatch(parity, -1)
	if len(tips) < 25 {
		t.Fatalf("found %d parity helper tips in renderHubSettingsParity, want at least 25 — the tip regex drifted", len(tips))
	}
	for _, m := range tips {
		check("parity tip near", "", m[1])
	}
	helps := hubParityHelpRe.FindAllStringSubmatch(parity, -1)
	if len(helps) < 15 {
		t.Fatalf("found %d parity help lines in renderHubSettingsParity, want at least 15 — the help regex drifted", len(helps))
	}
	for _, m := range helps {
		check("parity help near", "", m[1])
	}

	gov := hubExtractFunc(t, file, "renderGovHub")
	terns := hubTernaryRe.FindAllStringSubmatch(gov, -1)
	if len(terns) < 40 {
		t.Fatalf("found %d ternary literals in renderGovHub, want at least 40 — the ternary regex drifted", len(terns))
	}
	for _, m := range terns {
		check("option label near", "", m[1])
	}

	helpDivs := hubHelpRe.FindAllStringSubmatch(file, -1)
	if len(helpDivs) < 12 {
		t.Fatalf("found %d config-help lines in config-hub.js, want at least 12 — the help regex drifted", len(helpDivs))
	}
	for _, m := range helpDivs {
		check("config-help near", "", m[1])
	}
	hintDivs := hubHintRe.FindAllStringSubmatch(file, -1)
	if len(hintDivs) < 1 {
		t.Fatalf("found %d config-hint lines in config-hub.js, want at least 1 — the hint regex drifted", len(hintDivs))
	}
	for _, m := range hintDivs {
		check("config-hint near", "", m[1])
	}
}
