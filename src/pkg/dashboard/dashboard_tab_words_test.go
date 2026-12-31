package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Settings dialog's Dashboard tab is written in short plain sentences
// (#28843): a reader who has never used Hive should not meet a sentence of
// more than 20 words. This pins that rule for the tab's own copy, which lives
// in static-src/js/config-tabs.js: renderGovDashboard and the helpers it
// calls (sessions, session publishing, model effectiveness rank, GitHub
// sign-in, Forager launch), plus the Experiment Lab notices the tab's toggle
// shows. The tab builds its markup from single-quoted string literals, so
// every prose literal (at least 20 characters with an uppercase letter) is
// checked; that covers the settingHelpMark tooltips, the intro paragraphs and
// the config-help and toggle-label text. <code> spans (YAML keys) and
// attribute values are dropped before counting: the issue keeps keys as-is.
var dashboardTabFuncs = []string{
	"renderGovDashboard",
	"renderGovDashboardSessions",
	"renderGovDashboardSessionsPublish",
	"renderGovDashboardEffectiveModels",
	"renderGovDashboardGitHubSignIn",
	"renderGovDashboardForagerLaunch",
	"experimentLabACMMNotice",
	"noteExperimentLabToggle",
}

// dashboardTabExtractFunc returns the body of name in src (brace matched
// from its `function name(` header), so edits elsewhere in config-tabs.js
// cannot silently drop the tab's copy out of the check.
func dashboardTabExtractFunc(t *testing.T, src, name string) string {
	t.Helper()
	header := "function " + name + "("
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("function %s not found in config-tabs.js", name)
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

var dashboardTabLiteralRe = regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`)

// dashboardTabUpperRe tells prose literals from CSS, ids and markup pieces.
var dashboardTabUpperRe = regexp.MustCompile(`[A-Z]`)

var dashboardTabWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var dashboardTabAttrRe = regexp.MustCompile(`[\w-]+="[^"]*"`)
var dashboardTabTagRe = regexp.MustCompile(`<[^>]*>`)
var dashboardTabCodeRe = regexp.MustCompile(`(?s)<code>.*?</code>`)
var dashboardTabEntityRe = regexp.MustCompile(`&[a-z]+;`)
var dashboardTabEscapeRe = regexp.MustCompile(`\\(.)`)

// dashboardTabSentences splits help text into sentences the way a reader
// does: a ., ! or ? followed by whitespace and a capital letter (or an
// opening quote, backtick or bracket) ends a sentence. It mirrors
// reposTabSentences and the other tab words tests for the Dashboard tab's own
// pass.
func dashboardTabSentences(tip string) []string {
	clean := dashboardTabCodeRe.ReplaceAllString(tip, " ")
	clean = dashboardTabAttrRe.ReplaceAllString(clean, " ")
	clean = dashboardTabTagRe.ReplaceAllString(clean, " ")
	clean = dashboardTabEntityRe.ReplaceAllString(clean, " ")
	clean = dashboardTabEscapeRe.ReplaceAllString(clean, "$1")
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

func TestDashboardTabSentencesAreShort(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-tabs.js")
	if err != nil {
		t.Fatalf("reading config-tabs.js: %v", err)
	}
	literals := 0
	for _, name := range dashboardTabFuncs {
		body := dashboardTabExtractFunc(t, string(src), name)
		for _, m := range dashboardTabLiteralRe.FindAllStringSubmatch(body, -1) {
			lit := m[1]
			if len(lit) < 20 || !dashboardTabUpperRe.MatchString(lit) {
				continue // CSS, ids and markup pieces are not prose
			}
			literals++
			for _, s := range dashboardTabSentences(lit) {
				if n := len(dashboardTabWordRe.FindAllString(s, -1)); n > 20 {
					t.Errorf("%s: literal %q has a %d-word sentence: %s", name, lit, n, s)
				}
			}
		}
	}
	if literals < 50 {
		t.Fatalf("checked %d prose literals in the Dashboard tab's functions, want at least 50 — the literal regex drifted", literals)
	}
}

// The tab explains the hub and the relay in a few words the first time it
// names them (#28843); src/docs/dashboard-glossary.md has the meanings.
func TestDashboardTabExplainsHubAndRelay(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-tabs.js")
	if err != nil {
		t.Fatalf("reading config-tabs.js: %v", err)
	}
	var all strings.Builder
	for _, name := range dashboardTabFuncs {
		all.WriteString(dashboardTabExtractFunc(t, string(src), name))
	}
	for _, want := range []string{
		"the hub, the service that connects hives",
		"The relay is the program that connects a contributor",
		"An issue band is a group of issues",
	} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("the Dashboard tab no longer says %q", want)
		}
	}
}
