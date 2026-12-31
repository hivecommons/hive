package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Features tab's setting tooltips are written in short plain sentences
// (#28843): a reader who has never used Hive should not meet a sentence of
// more than 20 words. This pins that rule for every settingHelpMark tooltip
// in static-src/js/config-features.js, the file that defines the Features
// tab's own settings: calls with a literal title, calls with a variable
// title (b.login, r, label — a variable title does not shorten the
// tooltip), and the tooltips routed through the train-pull-request
// subsection's local help(label, tip) wrapper. The tab also renders a few
// sections from shared files (config-sentinel.js and siblings); their
// tooltips belong to those files' own per-tab passes and are not checked
// here. YAML-key and skip-reason enumerations in config-help paragraphs
// are reference lists rather than prose, so only tooltips are checked.

var featuresTooltipRe = regexp.MustCompile("settingHelpMark\\('([^']*)', '([^']*)', ('[^']*'|[^,]+), `([^`]*)`")

// featuresTrainHelpRe matches the help() wrapper's call sites; the wrapper
// itself just forwards to settingHelpMark with a fixed page and anchor.
var featuresTrainHelpRe = regexp.MustCompile("\\$\\{help\\('([^']*)', `([^`]*)`\\)\\}")

var featuresWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var featuresInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var featuresTagRe = regexp.MustCompile(`<[^>]*>`)
var featuresEntityRe = regexp.MustCompile(`&[a-z]+;`)

// featuresTooltipSentences splits a tooltip into sentences the way a reader
// does: a ., ! or ? followed by whitespace and a capital letter (or an
// opening quote, backtick or bracket) ends a sentence.
func featuresTooltipSentences(tip string) []string {
	clean := featuresInterpRe.ReplaceAllString(tip, " X ")
	clean = featuresTagRe.ReplaceAllString(clean, " ")
	clean = featuresEntityRe.ReplaceAllString(clean, " ")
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

func TestFeaturesTooltipSentencesAreShort(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-features.js")
	if err != nil {
		t.Fatalf("reading config-features.js: %v", err)
	}
	marks := featuresTooltipRe.FindAllStringSubmatch(string(src), -1)
	if len(marks) < 360 {
		t.Fatalf("found %d settingHelpMark calls in config-features.js, want at least 360 — the tooltip regex drifted", len(marks))
	}
	helps := featuresTrainHelpRe.FindAllStringSubmatch(string(src), -1)
	if len(helps) < 4 {
		t.Fatalf("found %d help() wrapper calls in config-features.js, want at least 4 — the tooltip regex drifted", len(helps))
	}
	for _, m := range marks {
		for _, s := range featuresTooltipSentences(m[4]) {
			if n := len(featuresWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("tooltip for %q has a %d-word sentence: %s", m[3], n, s)
			}
		}
	}
	for _, m := range helps {
		for _, s := range featuresTooltipSentences(m[2]) {
			if n := len(featuresWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("tooltip for %q has a %d-word sentence: %s", m[1], n, s)
			}
		}
	}
}
