package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The agent settings dialog's Prompt Template page is written in short plain
// sentences (#28843): a reader who has never used Hive should not meet a
// sentence of more than 20 words, and the page's one product term (kick) is
// explained in a few words at its first always-visible use. This pins the
// sentence rule for the page's own copy, which lives in
// static-src/js/config-agent.js inside renderAgentPromptTemplate: the text
// nodes and placeholder attributes of the tab's template literal, and the
// single-quoted prose fragments its fetch callback renders into the Source
// files panel (the dangling-template and read-only notes). YAML keys and
// placeholder names inside <code> spans are dropped before counting (the
// issue keeps them as-is) and ${...} interpolations count as one word. The
// Prompts history tab and the other agent dialog tabs get their own passes.
//
// agentPromptTemplateExtractFunc returns the body of name in src (brace
// matched from its `function name(` header), so edits elsewhere in the file
// cannot silently drop the page's copy out of the check.
func agentPromptTemplateExtractFunc(t *testing.T, src, name string) string {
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

// agentPromptTplBacktickRe matches the template literals of the page (the
// returned markup and the fetch URLs); their prose is checked as text nodes
// so attribute values and ${...} interpolations stay out of the count.
var agentPromptTplBacktickRe = regexp.MustCompile("`[^`]*`")

// agentPromptTplTextNodeRe matches literal text between tags inside a
// template literal. Braces are excluded so a text node stops at a ${
// interpolation; the <code>$​{VAR}</code> placeholder the issue keeps
// as-is therefore never reaches the counter.
var agentPromptTplTextNodeRe = regexp.MustCompile(`>([^<>{}]*)<`)

var agentPromptTplPlaceholderRe = regexp.MustCompile(`placeholder="([^"]*)"`)

// agentPromptTplLiteralRe matches the page's single-quoted string literals
// (the fetch callback's Source-files panel copy). It runs on the body with
// template literals removed, so an apostrophe inside backtick prose cannot
// start a false literal.
var agentPromptTplLiteralRe = regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`)

// agentPromptTplProseRe tells prose (a letter, a space, a letter) from ids,
// urls and markup keywords, so only strings a reader can see are counted.
var agentPromptTplProseRe = regexp.MustCompile(`[a-zA-Z] [a-zA-Z]`)

var agentPromptTplWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var agentPromptTplInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var agentPromptTplTagRe = regexp.MustCompile(`<[^>]*>`)
var agentPromptTplCodeRe = regexp.MustCompile(`(?s)<code>.*?</code>`)
var agentPromptTplEntityRe = regexp.MustCompile(`&[a-z]+;`)

// agentPromptTplSentences splits help text into sentences the way a reader
// does: a ., ! or ? followed by whitespace and a capital letter (or an
// opening quote, backtick or bracket) ends a sentence. It mirrors
// agentGeneralTabSentences and the other tab words tests for the Prompt
// Template page's own pass.
func agentPromptTplSentences(tip string) []string {
	clean := agentPromptTplInterpRe.ReplaceAllString(tip, " X ")
	clean = agentPromptTplCodeRe.ReplaceAllString(clean, " ")
	clean = agentPromptTplTagRe.ReplaceAllString(clean, " ")
	clean = agentPromptTplEntityRe.ReplaceAllString(clean, " ")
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

func TestAgentPromptTemplatePageSentencesAreShort(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-agent.js")
	if err != nil {
		t.Fatalf("reading config-agent.js: %v", err)
	}
	body := agentPromptTemplateExtractFunc(t, string(src), "renderAgentPromptTemplate")

	check := func(kind, text string) {
		for _, s := range agentPromptTplSentences(text) {
			if n := len(agentPromptTplWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %q has a %d-word sentence: %s", kind, text, n, s)
			}
		}
	}

	nodes := 0
	for _, tick := range agentPromptTplBacktickRe.FindAllString(body, -1) {
		for _, m := range agentPromptTplTextNodeRe.FindAllStringSubmatch(tick, -1) {
			if !agentPromptTplProseRe.MatchString(m[1]) && !strings.ContainsFunc(m[1], unicode.IsLetter) {
				continue // whitespace or punctuation between tags
			}
			nodes++
			check("text node in", m[1])
		}
		for _, m := range agentPromptTplPlaceholderRe.FindAllStringSubmatch(tick, -1) {
			nodes++
			check("placeholder in", m[1])
		}
	}
	if nodes < 15 {
		t.Fatalf("checked %d text nodes and placeholders on the Prompt Template page, want at least 15 — the node regex drifted", nodes)
	}

	lits := 0
	rest := agentPromptTplBacktickRe.ReplaceAllString(body, "``")
	for _, m := range agentPromptTplLiteralRe.FindAllStringSubmatch(rest, -1) {
		s := m[1]
		if strings.Contains(s, "style=") || strings.Contains(s, "var(--") || strings.Contains(s, "http") {
			continue
		}
		if !agentPromptTplProseRe.MatchString(s) {
			continue
		}
		lits++
		check("literal in", s)
	}
	if lits < 10 {
		t.Fatalf("checked %d prose literals on the Prompt Template page, want at least 10 — the literal regex drifted", lits)
	}
}
