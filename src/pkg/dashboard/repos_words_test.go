package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Repos tab's help text is written in short plain sentences (#28843): a
// reader who has never used Hive should not meet a sentence of more than 20
// words. This pins that rule for the Repos tab's own copy, which is spread
// over five static-src files plus one Go file: the tab body and the reference
// repos, ignore-paths and clanker-backlog helpers of config-governor.js (the
// file is shared with the Labels tab, whose own pass is
// labels_words_test.go), the parent auto-close panel of
// config-parent-autoclose.js, the per-repo workflow rows of
// config-workflows.js and config-workflows-handoff.js (they render inside the
// Repos tab's repo rows), the open-PRs select of repos.js, and the option
// descriptions the parent auto-close panel renders from
// api_config_parent_autoclose.go. Checked categories: settingHelpMark
// tooltips, literal title attributes, const-assigned prose tips, prose
// single-quoted literals (at least 20 characters with an uppercase letter —
// the rest is CSS, selectors and example strings), intro paragraphs, and the
// toggle-label, rt-sub and config-help spans. Markup templates assigned to a
// const are skipped in the const pass (their text is covered by the title,
// paragraph and span passes); YAML-key enumerations inside <code> spans are
// dropped before counting, and ${...} interpolations are replaced by a single
// word.
var reposTabFuncs = map[string][]string{
	"static-src/js/config-governor.js": {
		"renderGovRepos",
		"repoIgnorePathsEditorHtml",
		"renderWriteIdentityPanel",
		"renderOwnerIdentityPanel",
		"renderReferenceReposPanel",
		"referenceRepoIdentityLine",
		"referenceRepoCredentialChip",
		"referenceRepoDerivedLink",
		"clankerBacklogButtonHtml",
		"openClankerBacklogDialog",
	},
	"static-src/js/config-parent-autoclose.js": {
		"renderParentAutoClosePanel",
	},
	"static-src/js/config-workflows.js": {
		"renderRepoWorkflowRow",
		"renderWorkflowStickyLabelRow",
		"renderWorkflowHandoffRetryRow",
		"renderRepoWorkflowProfileRows",
		"workflowDispatchProfileView",
	},
	"static-src/js/config-workflows-handoff.js": {
		"workflowHandoffNote",
	},
	"static-src/js/repos.js": {
		"repoOpenPRsSelectHtml",
	},
}

// reposExtractFunc returns the body of name in src (brace matched from its
// `function name(` header), so edits elsewhere in a shared file cannot
// silently drop the tab's copy out of the check.
func reposExtractFunc(t *testing.T, src, name, file string) string {
	t.Helper()
	header := "function " + name
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("function %s not found in %s", name, file)
	}
	depth, start := 0, strings.IndexByte(src[i:], '{')
	if start < 0 {
		t.Fatalf("function %s has no body in %s", name, file)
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
	t.Fatalf("function %s body is unterminated in %s", name, file)
	return ""
}

var reposTooltipRe = regexp.MustCompile("settingHelpMark\\('([^']*)', '([^']*)', ('[^']*'|[^,]+), (`[^`]*`|'(?:[^'\\\\]|\\\\.)*)")

var reposTitleRe = regexp.MustCompile(`title="([^"]*)"`)

var reposConstSingleRe = regexp.MustCompile("const (\\w+) = '((?:[^'\\\\\n]|\\\\.)*)'")

var reposConstTemplateRe = regexp.MustCompile("const (\\w+) = `([^`]*)`")

var reposLiteralRe = regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`)

// reposUpperRe tells prose literals from CSS and example strings.
var reposUpperRe = regexp.MustCompile(`[A-Z]`)

var reposParaRe = regexp.MustCompile(`(?s)<p (?:class|style)="[^"]*">(.*?)</p>`)

var reposSpanRe = regexp.MustCompile(`(?s)class="(config-toggle-label|rt-sub|config-help|settings-subsection-title|fs-sm text-muted|rt-inherit)[^"]*"[^>]*>(.*?)</(?:span|div|p)>`)

// reposAutoCloseDescRe matches the option descriptions of
// parentAutoCloseOptions in api_config_parent_autoclose.go, which the parent
// auto-close panel renders as the per-repo note.
var reposAutoCloseDescRe = regexp.MustCompile(`(?s)\{config\.(ParentAutoClose\w+), "[^"]*",\s*"((?:[^"\\]|\\.)*)"`)

var reposWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var reposInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var reposTagRe = regexp.MustCompile(`<[^>]*>`)
var reposCodeRe = regexp.MustCompile(`(?s)<code>.*?</code>`)
var reposEntityRe = regexp.MustCompile(`&[a-z]+;`)

// reposTabSentences splits help text into sentences the way a reader does: a
// ., ! or ? followed by whitespace and a capital letter (or an opening quote,
// backtick or bracket) ends a sentence. It mirrors featuresTooltipSentences,
// labelsTabSentences, hubTabSentences, securityTabSentences and
// agentGeneralTabSentences for the Repos tab's own pass. <code> spans (YAML
// keys, paths) are dropped before splitting: the issue keeps them as-is.
func reposTabSentences(tip string) []string {
	clean := reposInterpRe.ReplaceAllString(tip, " X ")
	clean = reposCodeRe.ReplaceAllString(clean, " ")
	clean = reposTagRe.ReplaceAllString(clean, " ")
	clean = reposEntityRe.ReplaceAllString(clean, " ")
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

func TestReposTabSentencesAreShort(t *testing.T) {
	type body struct {
		file, fn, text string
	}
	var bodies []body
	for file, names := range reposTabFuncs {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		for _, name := range names {
			bodies = append(bodies, body{file, name, reposExtractFunc(t, string(src), name, file)})
		}
	}

	check := func(kind, name, text string) {
		for _, s := range reposTabSentences(text) {
			if n := len(reposWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %q has a %d-word sentence: %s", kind, name, n, s)
			}
		}
	}

	marks := 0
	for _, b := range bodies {
		for _, m := range reposTooltipRe.FindAllStringSubmatch(b.text, -1) {
			marks++
			tip := m[4]
			check("tooltip for", m[3], tip[1:len(tip)-1])
		}
	}
	if marks < 9 {
		t.Fatalf("found %d settingHelpMark calls in the Repos tab's functions, want at least 9 — the tooltip regex drifted", marks)
	}

	titles := 0
	for _, b := range bodies {
		for _, m := range reposTitleRe.FindAllStringSubmatch(b.text, -1) {
			titles++
			check("title in "+b.fn, b.file, m[1])
		}
	}
	if titles < 25 {
		t.Fatalf("checked %d title attributes in the Repos tab's functions, want at least 25 — the title regex drifted", titles)
	}

	consts := 0
	for _, b := range bodies {
		for _, m := range reposConstSingleRe.FindAllStringSubmatch(b.text, -1) {
			consts++
			check("const "+m[1]+" in "+b.fn, b.file, m[2])
		}
		for _, m := range reposConstTemplateRe.FindAllStringSubmatch(b.text, -1) {
			if strings.Contains(m[2], "<") {
				continue // markup template; its text is covered by the title, paragraph and span passes
			}
			consts++
			check("const "+m[1]+" in "+b.fn, b.file, m[2])
		}
	}
	if consts < 5 {
		t.Fatalf("checked %d const tips in the Repos tab's functions, want at least 5 — the const regex drifted", consts)
	}

	literals := 0
	for _, b := range bodies {
		for _, m := range reposLiteralRe.FindAllStringSubmatch(b.text, -1) {
			lit := m[1]
			if len(lit) < 20 || !reposUpperRe.MatchString(lit) {
				continue // CSS, selectors and example strings are not prose
			}
			literals++
			check("literal in "+b.fn, b.file, lit)
		}
	}
	if literals < 100 {
		t.Fatalf("checked %d prose literals in the Repos tab's functions, want at least 100 — the literal regex drifted", literals)
	}

	paras := 0
	for _, b := range bodies {
		for _, m := range reposParaRe.FindAllStringSubmatch(b.text, -1) {
			paras++
			check("paragraph in "+b.fn, b.file, m[1])
		}
		for _, m := range reposSpanRe.FindAllStringSubmatch(b.text, -1) {
			paras++
			check(m[1]+" in "+b.fn, b.file, m[2])
		}
	}
	if paras < 30 {
		t.Fatalf("checked %d prose paragraphs and spans in the Repos tab's functions, want at least 30 — the paragraph regex drifted", paras)
	}

	goSrc, err := os.ReadFile("api_config_parent_autoclose.go")
	if err != nil {
		t.Fatalf("reading api_config_parent_autoclose.go: %v", err)
	}
	options := reposAutoCloseDescRe.FindAllStringSubmatch(string(goSrc), -1)
	if len(options) < 4 {
		t.Fatalf("found %d parent auto-close option descriptions, want at least 4 — the description regex drifted", len(options))
	}
	for _, m := range options {
		check("auto-close option", m[1], m[2])
	}
}
