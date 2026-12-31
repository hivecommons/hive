package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The agent settings dialog's General tab is written in short plain sentences
// (#28843): a reader who has never used Hive should not meet a sentence of
// more than 20 words. This pins that rule for the General page's own copy,
// which lives in static-src/js/config-agent.js: the settingHelpMark tooltips
// of renderAgentGeneral, the const-assigned tips of its two helpers
// (agentContributorFirstControlsHtml, agentGitHubCapFieldHtml), the tab's
// title attributes and muted/hint lines, and the copy of
// sandboxSourcePickerHTML (the source picker the sandbox toggle opens).
// The Model select's hover tooltip is MODEL_PRECEDENCE_TITLE, a const in
// static-src/js/linear-repos-save.js consumed only by this page, so it is
// checked here too. The Sandbox settings block the page renders comes from
// config-sandbox-source.js and the Substrate block from
// config-watchdog-security.js; both belong to those files' own passes. The
// other agent dialog tabs (Cadences, Pipeline, Hooks, Restrictions,
// Channels, Tools, Connections, Prompt Template) get their own passes.
// YAML-key enumerations inside <code> spans are replaced by a single space
// before counting, and ${...} interpolations are replaced by a single word.
var agentGeneralTabFuncs = []string{
	"agentContributorFirstControlsHtml",
	"agentGitHubCapFieldHtml",
	"renderAgentGeneral",
	"sandboxSourcePickerHTML",
}

// agentGeneralExtractFunc returns the body of name in src (brace matched from
// its `function name(` header), so edits elsewhere in the file cannot
// silently drop the page's copy out of the check.
func agentGeneralExtractFunc(t *testing.T, src, name string) string {
	t.Helper()
	header := "function " + name
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("function %s not found in config-agent.js", name)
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

var agentGeneralTooltipRe = regexp.MustCompile("settingHelpMark\\('([^']*)', '([^']*)', ('[^']*'|[^,]+), (`[^`]*`|'(?:[^'\\\\]|\\\\.)*)")

// agentGeneralConstRe matches the const-assigned template-literal tips of
// the page's helper functions (tip, graceTip, label).
var agentGeneralConstRe = regexp.MustCompile("const (\\w+) = `([^`]*)`")

// agentGeneralTitleRe matches the page's literal title attributes (the Model
// select's title is a variable and is checked via MODEL_PRECEDENCE_TITLE).
var agentGeneralTitleRe = regexp.MustCompile(`title="([^"$]*)"`)

var agentGeneralMutedRes = []*regexp.Regexp{
	regexp.MustCompile(`(?s)class="text-muted"[^>]*>(.*?)</div>`),
	regexp.MustCompile(`(?s)class="muted-xs[^"]*"[^>]*>(.*?)</div>`),
	regexp.MustCompile(`(?s)class="config-field-hint"[^>]*>(.*?)</div>`),
	regexp.MustCompile(`(?s)style="[^"]*var\(--muted\)[^"]*"[^>]*>(.*?)</(?:div|span)>`),
}

// agentGeneralPrecedenceRe matches the Model select's tooltip const in
// linear-repos-save.js.
var agentGeneralPrecedenceRe = regexp.MustCompile(`const MODEL_PRECEDENCE_TITLE = '((?:[^'\\]|\\.)*)'`)

var agentGeneralWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var agentGeneralInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var agentGeneralTagRe = regexp.MustCompile(`<[^>]*>`)
var agentGeneralCodeRe = regexp.MustCompile(`(?s)<code>.*?</code>`)
var agentGeneralEntityRe = regexp.MustCompile(`&[a-z]+;`)

// agentGeneralTabSentences splits help text into sentences the way a reader
// does: a ., ! or ? followed by whitespace and a capital letter (or an
// opening quote, backtick or bracket) ends a sentence. It mirrors
// featuresTooltipSentences, labelsTabSentences, hubTabSentences and
// securityTabSentences for the agent General page's own pass. <code> spans
// (YAML keys, paths) are dropped before splitting: the issue keeps them
// as-is.
func agentGeneralTabSentences(tip string) []string {
	clean := agentGeneralInterpRe.ReplaceAllString(tip, " X ")
	clean = agentGeneralCodeRe.ReplaceAllString(clean, " ")
	clean = agentGeneralTagRe.ReplaceAllString(clean, " ")
	clean = agentGeneralEntityRe.ReplaceAllString(clean, " ")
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

func TestAgentGeneralTabSentencesAreShort(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-agent.js")
	if err != nil {
		t.Fatalf("reading config-agent.js: %v", err)
	}
	file := string(src)

	bodies := make(map[string]string, len(agentGeneralTabFuncs))
	for _, name := range agentGeneralTabFuncs {
		bodies[name] = agentGeneralExtractFunc(t, file, name)
	}

	check := func(kind, name, text string) {
		for _, s := range agentGeneralTabSentences(text) {
			if n := len(agentGeneralWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %q has a %d-word sentence: %s", kind, name, n, s)
			}
		}
	}

	marks := 0
	for _, body := range bodies {
		for _, m := range agentGeneralTooltipRe.FindAllStringSubmatch(body, -1) {
			marks++
			tip := m[4]
			check("tooltip for", m[3], tip[1:len(tip)-1])
		}
	}
	if marks < 30 {
		t.Fatalf("found %d settingHelpMark calls in the agent General page's functions, want at least 30 — the tooltip regex drifted", marks)
	}

	consts := 0
	for _, name := range agentGeneralTabFuncs {
		for _, m := range agentGeneralConstRe.FindAllStringSubmatch(bodies[name], -1) {
			consts++
			check("const", name+"."+m[1], m[2])
		}
	}
	if consts < 3 {
		t.Fatalf("checked %d const tips on the agent General page, want at least 3 — the const regex drifted", consts)
	}

	titles := 0
	for _, name := range agentGeneralTabFuncs {
		for _, m := range agentGeneralTitleRe.FindAllStringSubmatch(bodies[name], -1) {
			titles++
			check("title in", name, m[1])
		}
	}
	if titles < 1 {
		t.Fatalf("checked %d title attributes on the agent General page, want at least 1 — the title regex drifted", titles)
	}

	muted := 0
	for _, name := range agentGeneralTabFuncs {
		for _, re := range agentGeneralMutedRes {
			for _, m := range re.FindAllStringSubmatch(bodies[name], -1) {
				muted++
				check("muted line in", name, m[1])
			}
		}
	}
	if muted < 8 {
		t.Fatalf("checked %d muted/hint lines on the agent General page, want at least 8 — the muted regex drifted", muted)
	}

	linear, err := os.ReadFile("static-src/js/linear-repos-save.js")
	if err != nil {
		t.Fatalf("reading linear-repos-save.js: %v", err)
	}
	prec := agentGeneralPrecedenceRe.FindStringSubmatch(string(linear))
	if prec == nil {
		t.Fatalf("MODEL_PRECEDENCE_TITLE not found in linear-repos-save.js")
	}
	check("const", "MODEL_PRECEDENCE_TITLE", prec[1])
}
