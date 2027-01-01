package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Getting started checklist's help text is written in short plain
// sentences (#28843): a reader who has never used Hive should not meet a
// sentence of more than 20 words. A longer one is a warning in the test log
// and never fails CI: the limit is advice for the writer. This checks
// static-src/js/welcome.js and the welcome modal in static-src/html/dialogs.html.

var (
	gettingStartedLiteralRe = regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`)
	gettingStartedTitleRe   = regexp.MustCompile(`title="([^"]*)"`)
	gettingStartedUpperRe   = regexp.MustCompile(`[A-Z]`)
	gettingStartedWordRe    = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)
	gettingStartedInterpRe  = regexp.MustCompile(`\$\{[^}]*\}`)
	gettingStartedTagRe     = regexp.MustCompile(`<[^>]*>`)
	gettingStartedEntityRe  = regexp.MustCompile(`&[a-z]+;`)
)

func gettingStartedSentences(text string) []string {
	clean := gettingStartedInterpRe.ReplaceAllString(text, " X ")
	clean = gettingStartedTagRe.ReplaceAllString(clean, " ")
	clean = gettingStartedEntityRe.ReplaceAllString(clean, " ")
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
			continue
		}
		if strings.ContainsRune("\"(`", runes[j]) || unicode.IsUpper(runes[j]) {
			out = append(out, strings.TrimSpace(string(runes[start:i])))
			start = j
		}
	}
	out = append(out, strings.TrimSpace(string(runes[start:])))
	return out
}

func TestGettingStartedSentencesAreShort(t *testing.T) {
	welcomeSrc, err := os.ReadFile("static-src/js/welcome.js")
	if err != nil {
		t.Fatalf("reading welcome.js: %v", err)
	}
	dialogsSrc, err := os.ReadFile("static-src/html/dialogs.html")
	if err != nil {
		t.Fatalf("reading dialogs.html: %v", err)
	}

	check := func(kind, text string) {
		for _, s := range gettingStartedSentences(text) {
			if n := len(gettingStartedWordRe.FindAllString(s, -1)); n > 20 {
				t.Logf("warning: %s has a %d-word sentence: %s", kind, n, s)
			}
		}
	}

	literals := 0
	for _, m := range gettingStartedLiteralRe.FindAllStringSubmatch(string(welcomeSrc), -1) {
		lit := m[1]
		if len(lit) < 20 || !gettingStartedUpperRe.MatchString(lit) {
			continue
		}
		literals++
		check("welcome.js literal", lit)
	}
	if literals < 15 {
		t.Fatalf("found %d prose literals in welcome.js, want at least 15", literals)
	}

	dialogs := string(dialogsSrc)
	start := strings.Index(dialogs, `id="welcome-overlay"`)
	if start < 0 {
		t.Fatal("welcome-overlay not found in dialogs.html")
	}
	tagEnd := strings.IndexByte(dialogs[start:], '>')
	if tagEnd < 0 {
		t.Fatal("welcome-overlay opening tag is unclosed in dialogs.html")
	}
	end := len(dialogs) - start
	// Scope to the welcome-overlay block (up to the next top-level overlay).
	if next := strings.Index(dialogs[start+tagEnd+1:], `class="config-overlay`); next >= 0 {
		end = tagEnd + 1 + next
	}
	welcomeHTML := dialogs[start : start+end]
	titles := gettingStartedTitleRe.FindAllStringSubmatch(welcomeHTML, -1)
	if len(titles) == 0 {
		t.Fatal("no title attributes found in welcome-overlay")
	}
	for _, m := range titles {
		check("dialogs.html welcome title", m[1])
	}
}
