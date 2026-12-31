package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Forge App tab's help text is written in short plain sentences (#28843):
// a reader who has never used Hive should not meet a sentence of more than 20
// words. This pins that rule for the Forge App tab's own copy, which lives in
// two shared files, so the check is scoped to the functions that render the
// tab. From static-src/js/config-tabs.js: renderGovForgeApp (the tab intro),
// renderForgeApps, renderForgeGitHubSettings (the quota, scan and authorship
// fields), forgeAppActions, forgeAppEditForm and the personal-access-token
// panel (githubTokenForbiddenText, renderGitHubTokenPanel). From
// static-src/js/config-webhooks.js: renderGovWebhooksSection (the GitHub
// webhooks section the tab carries), webhookStatusChip, renderWebhookSetup,
// renderInstallationAllowlistCard, renderWebhookSecretBlock and
// renderWebhookCreateBlock. The settingHelpMark tooltips of
// renderForgeGitHubSettings, the single-quoted prose literals of every listed
// function (the num()/toggle() help lines, the webhook notes and steps, the
// PAT panel's help), the tab's intro paragraph, the webhooks intro and the
// interpolation-free template literals of the webhooks functions are checked.
// Literals with no uppercase letter are CSS or example strings, not prose.
// YAML keys inside ${...} interpolations are replaced by a single word before
// counting; <code> spans keep their text, as the issue keeps the YAML keys.

// forgeAppTabFuncs are the config-tabs.js functions whose rendered HTML makes
// up the Forge App tab; forgeAppHookFuncs are the config-webhooks.js ones.
var forgeAppTabFuncs = []string{
	"renderGovForgeApp",
	"renderForgeApps",
	"renderForgeGitHubSettings",
	"forgeAppActions",
	"forgeAppEditForm",
	"githubTokenForbiddenText",
	"renderGitHubTokenPanel",
}

var forgeAppHookFuncs = []string{
	"renderGovWebhooksSection",
	"webhookStatusChip",
	"renderWebhookSetup",
	"renderInstallationAllowlistCard",
	"renderWebhookSecretBlock",
	"renderWebhookCreateBlock",
}

// forgeAppExtractFunc returns the body of name in src (brace matched from its
// `function name(` header), so edits elsewhere in the shared files cannot
// silently drop the tab's copy out of the check.
func forgeAppExtractFunc(t *testing.T, src, name string) string {
	t.Helper()
	header := "function " + name
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("function %s not found", name)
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

var forgeAppTooltipRe = regexp.MustCompile("settingHelpMark\\('([^']*)', '([^']*)', ('[^']*'|[^,]+), (`[^`]*`|'(?:[^'\\\\]|\\\\.)*)")

var forgeAppLiteralRe = regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`)

// forgeAppTmplRe matches the webhooks functions' backtick templates; only the
// ones with no ${...} interpolation are checked, so rows rendered through
// helper calls cannot merge into one false sentence.
var forgeAppTmplRe = regexp.MustCompile("`((?:[^`\\\\]|\\\\.)*)`")

var forgeAppIntroRe = regexp.MustCompile(`(?s)class="wh-intro">(.*?)<a `)

var forgeAppTabIntroRe = regexp.MustCompile(`(?s)margin-bottom:14px">(.*?)</div>`)

// forgeAppUpperRe tells prose literals from CSS and example strings.
var forgeAppUpperRe = regexp.MustCompile(`[A-Z]`)

var forgeAppWordRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)

var forgeAppInterpRe = regexp.MustCompile(`\$\{[^}]*\}`)
var forgeAppTagRe = regexp.MustCompile(`<[^>]*>`)
var forgeAppEntityRe = regexp.MustCompile(`&[a-z]+;`)

// forgeAppTabSentences splits help text into sentences the way a reader does:
// a ., ! or ? followed by whitespace and a capital letter (or an opening
// quote, backtick or bracket) ends a sentence. It mirrors
// featuresTooltipSentences, labelsTabSentences and hubTabSentences for the
// Forge App tab's own pass.
func forgeAppTabSentences(tip string) []string {
	clean := forgeAppInterpRe.ReplaceAllString(tip, " X ")
	clean = forgeAppTagRe.ReplaceAllString(clean, " ")
	clean = forgeAppEntityRe.ReplaceAllString(clean, " ")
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

func TestForgeAppTabSentencesAreShort(t *testing.T) {
	tabsSrc, err := os.ReadFile("static-src/js/config-tabs.js")
	if err != nil {
		t.Fatalf("reading config-tabs.js: %v", err)
	}
	hooksSrc, err := os.ReadFile("static-src/js/config-webhooks.js")
	if err != nil {
		t.Fatalf("reading config-webhooks.js: %v", err)
	}
	tabs, hooks := string(tabsSrc), string(hooksSrc)

	check := func(kind, name, text string) {
		for _, s := range forgeAppTabSentences(text) {
			if n := len(forgeAppWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %q has a %d-word sentence: %s", kind, name, n, s)
			}
		}
	}

	// The quota, scan and authorship fields carry the tab's tooltips.
	settings := forgeAppExtractFunc(t, tabs, "renderForgeGitHubSettings")
	marks := forgeAppTooltipRe.FindAllStringSubmatch(settings, -1)
	if len(marks) < 10 {
		t.Fatalf("found %d settingHelpMark calls in renderForgeGitHubSettings, want at least 10 — the tooltip regex drifted", len(marks))
	}
	for _, m := range marks {
		tip := m[4]
		check("tooltip for", m[3], tip[1:len(tip)-1])
	}

	// The tab's intro paragraph.
	intros := forgeAppTabIntroRe.FindAllStringSubmatch(forgeAppExtractFunc(t, tabs, "renderGovForgeApp"), -1)
	if len(intros) < 1 {
		t.Fatalf("the Forge App tab's intro paragraph was not found in renderGovForgeApp")
	}
	for _, m := range intros {
		check("tab intro in", "renderGovForgeApp", m[1])
	}

	// The webhooks section's intro, up to its owner-guide link.
	whIntros := forgeAppIntroRe.FindAllStringSubmatch(forgeAppExtractFunc(t, hooks, "renderGovWebhooksSection"), -1)
	if len(whIntros) < 1 {
		t.Fatalf("the webhooks intro was not found in renderGovWebhooksSection")
	}
	for _, m := range whIntros {
		check("webhooks intro in", "renderGovWebhooksSection", m[1])
	}

	for _, tc := range []struct {
		path  string
		file  string
		funcs []string
	}{
		{"config-tabs.js", tabs, forgeAppTabFuncs},
		{"config-webhooks.js", hooks, forgeAppHookFuncs},
	} {
		literals := 0
		for _, name := range tc.funcs {
			body := forgeAppExtractFunc(t, tc.file, name)
			for _, m := range forgeAppLiteralRe.FindAllStringSubmatch(body, -1) {
				lit := m[1]
				if len(lit) < 20 || !forgeAppUpperRe.MatchString(lit) {
					continue // CSS, selectors and example strings are not prose
				}
				literals++
				check("literal in "+tc.path, name, lit)
			}
		}
		want := 50
		if tc.path == "config-webhooks.js" {
			want = 12
		}
		if literals < want {
			t.Fatalf("checked %d prose literals in the Forge App tab's %s functions, want at least %d — the literal regex drifted", literals, tc.path, want)
		}
	}

	// The webhooks functions' interpolation-free templates carry the
	// create-hook hint; interpolated ones render through helper calls whose
	// rows would merge into false sentences, so they stay out.
	tmpls := 0
	for _, name := range forgeAppHookFuncs {
		body := forgeAppExtractFunc(t, hooks, name)
		for _, m := range forgeAppTmplRe.FindAllStringSubmatch(body, -1) {
			tmpl := m[1]
			if strings.Contains(tmpl, "${") || len(tmpl) < 20 || !forgeAppUpperRe.MatchString(tmpl) {
				continue
			}
			tmpls++
			check("template in config-webhooks.js", name, tmpl)
		}
	}
	if tmpls < 1 {
		t.Fatalf("found %d interpolation-free prose templates in the webhooks functions, want at least 1 — the template regex drifted", tmpls)
	}
}
