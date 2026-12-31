package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Security tab's help text is written in short plain sentences (#28843): a
// reader who has never used Hive should not meet a sentence of more than 20
// words. This pins that rule for the Security tab's own copy, all of which
// lives in static-src/js/config-watchdog-security.js (the file is shared with
// the Health, Sensing, Logging and Features tabs, so the check is scoped to
// the functions that render the Security tab): the settingHelpMark tooltips of
// renderGovSecurity (literal or variable label, backtick or single-quoted
// tip), the help literals of its intentListField calls and the suffix
// intentListField appends to them, the help texts of SUBSTRATE_SANDBOX_FIELDS
// (the Substrate block the Isolation section renders through
// substrateSandboxFields), the prose single-quoted literals of the tab's
// async panels and helpers (the write-surface editor, the prompt-source and
// backup-key cards, the coherence warnings and the capability gaps — literals
// with no uppercase letter are CSS or example strings, not prose), and the
// tab's template-literal paragraphs, notes and qa labels. The Access section
// the tab renders comes from config-tabs.js and the Job scheduling block from
// config-sandbox-source.js; both belong to those files' own passes. YAML-key
// enumerations inside <code> spans are replaced by a single space before
// counting, and ${...} interpolations are replaced by a single word.
var securityTabFuncs = []string{
	"renderGovSecurity",
	"intentListField",
	"securityPostureStripHtml",
	"securityWarningsHtml",
	"securityCapabilitiesHtml",
	"capabilityGapsText",
	"renderIoscanClassifierOutcomes",
	"renderWriteSurfacePanel",
	"setPromptSourceRepo",
	"renderPromptSourcesPanel",
	"renderBackupKeyPanel",
	"openBackupKeyDialog",
	"clearBackupKey",
}

// securityLiteralFuncs are the functions whose single-quoted literals are
// prose (UI text) rather than markup fragments.
var securityLiteralFuncs = []string{
	"securityPostureStripHtml",
	"securityWarningsHtml",
	"securityCapabilitiesHtml",
	"capabilityGapsText",
	"renderIoscanClassifierOutcomes",
	"renderWriteSurfacePanel",
	"setPromptSourceRepo",
	"renderPromptSourcesPanel",
	"renderBackupKeyPanel",
	"openBackupKeyDialog",
	"clearBackupKey",
	"intentListField",
}

// securityExtractFunc returns the body of name in src (brace matched from its
// `function name(` header), so edits elsewhere in the file cannot silently
// drop the tab's copy out of the check.
func securityExtractFunc(t *testing.T, src, name string) string {
	t.Helper()
	header := "function " + name
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("function %s not found in config-watchdog-security.js", name)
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

// securityExtractConst returns the bracket-matched body of a top-level `const
// name = [...]` declaration.
func securityExtractConst(t *testing.T, src, name string) string {
	t.Helper()
	i := strings.Index(src, "const "+name)
	if i < 0 {
		t.Fatalf("const %s not found in config-watchdog-security.js", name)
	}
	j := strings.IndexByte(src[i:], '[')
	if j < 0 {
		t.Fatalf("const %s has no body", name)
	}
	j += i
	depth := 0
	for k := j; k < len(src); k++ {
		switch src[k] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return src[i : k+1]
			}
		}
	}
	t.Fatalf("const %s body is unterminated", name)
	return ""
}

var securityTooltipRe = regexp.MustCompile("settingHelpMark\\('([^']*)', '([^']*)', ('[^']*'|[^,]+), (`[^`]*`|'(?:[^'\\\\]|\\\\.)*)")

// securityIntentListRe matches the help literal of every intentListField call
// in renderGovSecurity.
var securityIntentListRe = regexp.MustCompile(`intentListField\('[^']*', '[^']*', '[^']*', '[^']*', '((?:[^'\\]|\\.)*)'`)

// securitySubstrateHelpRe matches the help text of every SUBSTRATE_SANDBOX_FIELDS entry.
var securitySubstrateHelpRe = regexp.MustCompile("help: `([^`]*)`")

var securityLiteralRe = regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`)

// securityUpperRe tells prose literals from CSS and example strings.
var securityUpperRe = regexp.MustCompile(`[A-Z]`)

var securityParaRe = regexp.MustCompile(`(?s)<p (?:class|style)="[^"]*">(.*?)</p>`)

var securityClassRe = regexp.MustCompile(`(?s)class="(qa-note|qa-schedule-label|muted-xs)[^"]*"[^>]*>(.*?)</(?:p|div|span)>`)

// securityBackupPanelRe captures the Backup card's innerHTML template, whose
// explanatory paragraph is template-literal prose.
var securityBackupPanelRe = regexp.MustCompile("(?s)host\\.innerHTML = `((?:[^`\\\\]|\\\\.)*)`")

var securityBackupParaRe = regexp.MustCompile(`(?s)<div class="muted-xs"[^>]*>(.*?)</div>`)

var securityWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var securityInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var securityTagRe = regexp.MustCompile(`<[^>]*>`)
var securityCodeRe = regexp.MustCompile(`(?s)<code>.*?</code>`)
var securityEntityRe = regexp.MustCompile(`&[a-z]+;`)

// securityTabSentences splits help text into sentences the way a reader does:
// a ., ! or ? followed by whitespace and a capital letter (or an opening
// quote, backtick or bracket) ends a sentence. It mirrors
// featuresTooltipSentences, labelsTabSentences and hubTabSentences for the
// Security tab's own pass. <code> spans (YAML keys, paths) are dropped before
// splitting: the issue keeps them as-is.
func securityTabSentences(tip string) []string {
	clean := securityInterpRe.ReplaceAllString(tip, " X ")
	clean = securityCodeRe.ReplaceAllString(clean, " ")
	clean = securityTagRe.ReplaceAllString(clean, " ")
	clean = securityEntityRe.ReplaceAllString(clean, " ")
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

func TestSecurityTabSentencesAreShort(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-watchdog-security.js")
	if err != nil {
		t.Fatalf("reading config-watchdog-security.js: %v", err)
	}
	file := string(src)

	bodies := make(map[string]string, len(securityTabFuncs)+1)
	for _, name := range securityTabFuncs {
		bodies[name] = securityExtractFunc(t, file, name)
	}
	bodies["SUBSTRATE_SANDBOX_FIELDS"] = securityExtractConst(t, file, "SUBSTRATE_SANDBOX_FIELDS")

	check := func(kind, name, text string) {
		for _, s := range securityTabSentences(text) {
			if n := len(securityWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %q has a %d-word sentence: %s", kind, name, n, s)
			}
		}
	}

	marks := 0
	for _, body := range bodies {
		for _, m := range securityTooltipRe.FindAllStringSubmatch(body, -1) {
			marks++
			tip := m[4]
			check("tooltip for", m[3], tip[1:len(tip)-1])
		}
	}
	if marks < 35 {
		t.Fatalf("found %d settingHelpMark calls in the Security tab's functions, want at least 35 — the tooltip regex drifted", marks)
	}

	intents := securityIntentListRe.FindAllStringSubmatch(bodies["renderGovSecurity"], -1)
	if len(intents) < 4 {
		t.Fatalf("found %d intentListField helps in renderGovSecurity, want at least 4 — the intent-list regex drifted", len(intents))
	}
	for _, m := range intents {
		check("intent list", "", m[1])
	}

	substrate := securitySubstrateHelpRe.FindAllStringSubmatch(bodies["SUBSTRATE_SANDBOX_FIELDS"], -1)
	if len(substrate) < 15 {
		t.Fatalf("found %d SUBSTRATE_SANDBOX_FIELDS helps, want at least 15 — the substrate regex drifted", len(substrate))
	}
	for _, m := range substrate {
		check("substrate field", "", m[1])
	}

	literals := 0
	for _, name := range securityLiteralFuncs {
		for _, m := range securityLiteralRe.FindAllStringSubmatch(bodies[name], -1) {
			lit := m[1]
			if len(lit) < 20 || !securityUpperRe.MatchString(lit) {
				continue // CSS, selectors and example strings are not prose
			}
			literals++
			check("literal in", name, lit)
		}
	}
	if literals < 40 {
		t.Fatalf("checked %d prose literals in the Security tab's panels, want at least 40 — the literal regex drifted", literals)
	}

	gov := bodies["renderGovSecurity"]
	paras := 0
	for _, m := range securityParaRe.FindAllStringSubmatch(gov, -1) {
		paras++
		check("paragraph in", "renderGovSecurity", m[1])
	}
	for _, m := range securityClassRe.FindAllStringSubmatch(gov, -1) {
		paras++
		check(m[1]+" in", "renderGovSecurity", m[2])
	}
	backup := securityBackupPanelRe.FindStringSubmatch(bodies["renderBackupKeyPanel"])
	if backup == nil {
		t.Fatalf("the Backup card's innerHTML template was not found in renderBackupKeyPanel")
	}
	for _, m := range securityBackupParaRe.FindAllStringSubmatch(backup[1], -1) {
		paras++
		check("paragraph in", "renderBackupKeyPanel", m[1])
	}
	if paras < 15 {
		t.Fatalf("checked %d prose paragraphs in the Security tab, want at least 15 — the paragraph regex drifted", paras)
	}
}
