package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The Hive activity monitor settings modal is written in short plain
// sentences (#28843): a reader who has never used Hive should not meet a
// sentence of more than 20 words, and product terms (lane, head, soak,
// sentinel) are explained in a few words at first use. This pins the sentence
// rule for the modal's copy in static-src/js/tracker-sound.js and
// static-src/js/tracker-row-simple.js.

func activityMonitorSettingsExtractFunc(t *testing.T, src, name string) string {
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

var (
	activityMonitorSettingsBacktickRe = regexp.MustCompile("`[^`]*`")
	activityMonitorSettingsTextNodeRe = regexp.MustCompile(`>([^<]*)<`)
	activityMonitorSettingsTitleRe    = regexp.MustCompile(`title="([^"]*)"`)
	activityMonitorSettingsProseRe    = regexp.MustCompile(`[a-zA-Z] [a-zA-Z]`)
	activityMonitorSettingsWordRe     = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9'/#.\-]*`)
	activityMonitorSettingsInterpRe   = regexp.MustCompile(`\$\{[^}]*\}`)
	activityMonitorSettingsTagRe      = regexp.MustCompile(`<[^>]*>`)
	activityMonitorSettingsEntityRe   = regexp.MustCompile(`&[a-z]+;`)
)

func activityMonitorSettingsSentences(tip string) []string {
	clean := activityMonitorSettingsTagRe.ReplaceAllString(tip, " ")
	clean = activityMonitorSettingsEntityRe.ReplaceAllString(clean, " ")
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

func TestActivityMonitorSettingsSentencesAreShort(t *testing.T) {
	soundSrc, err := os.ReadFile("static-src/js/tracker-sound.js")
	if err != nil {
		t.Fatalf("reading tracker-sound.js: %v", err)
	}
	simpleSrc, err := os.ReadFile("static-src/js/tracker-row-simple.js")
	if err != nil {
		t.Fatalf("reading tracker-row-simple.js: %v", err)
	}

	bodies := []struct {
		file string
		src  string
		fn   string
	}{
		{"tracker-sound.js", string(soundSrc), "stageTrackerSettingsHtml"},
		{"tracker-sound.js", string(soundSrc), "stageTrackerTimingSectionHtml"},
		{"tracker-sound.js", string(soundSrc), "stageTrackerCelebrateSectionHtml"},
		{"tracker-sound.js", string(soundSrc), "stageTrackerNoteTuckSectionHtml"},
		{"tracker-sound.js", string(soundSrc), "stageTrackerConfirmSectionHtml"},
		{"tracker-sound.js", string(soundSrc), "stageTrackerRepoSectionHtml"},
		{"tracker-sound.js", string(soundSrc), "stageTrackerMotionSectionHtml"},
		{"tracker-row-simple.js", string(simpleSrc), "stageTrackerSimpleSettingsHtml"},
	}

	check := func(fn, kind, text string) {
		for _, s := range activityMonitorSettingsSentences(text) {
			if n := len(activityMonitorSettingsWordRe.FindAllString(s, -1)); n > 20 {
				t.Errorf("%s %s %q has a %d-word sentence: %s", fn, kind, text, n, s)
			}
		}
	}

	nodes := 0
	for _, b := range bodies {
		body := activityMonitorSettingsExtractFunc(t, b.src, b.fn)
		for _, tick := range activityMonitorSettingsBacktickRe.FindAllString(body, -1) {
			cleanTick := activityMonitorSettingsInterpRe.ReplaceAllString(tick, " X ")
			for _, m := range activityMonitorSettingsTextNodeRe.FindAllStringSubmatch(cleanTick, -1) {
				if !activityMonitorSettingsProseRe.MatchString(m[1]) && !strings.ContainsFunc(m[1], unicode.IsLetter) {
					continue
				}
				nodes++
				check(b.fn, "text node", m[1])
			}
			for _, m := range activityMonitorSettingsTitleRe.FindAllStringSubmatch(cleanTick, -1) {
				if !activityMonitorSettingsProseRe.MatchString(m[1]) {
					continue
				}
				nodes++
				check(b.fn, "title", m[1])
			}
		}
	}
	if nodes < 20 {
		t.Fatalf("checked %d text nodes and titles in Activity monitor settings, want at least 20", nodes)
	}
}
