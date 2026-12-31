package hivenews

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Themes, in the order the page shows them.
const (
	ThemeBreaking = "breaking"
	ThemeSecurity = "security"
	ThemeFeature  = "feature"
	ThemeFix      = "fix"
	ThemeDocs     = "docs"
	ThemeChecks   = "checks"
	ThemeUpkeep   = "upkeep"
	ThemeRelease  = "release"
	ThemeOther    = "other"
)

// themeWords is how one kind of work is written about. The sentences say what
// this kind of work is for. They never say a project got better, faster or
// safer: a comparison needs a measurement the page can show, and nothing here
// measured one (hivecommons/hive#28901).
type themeWords struct {
	theme string
	title string
	// one and many name a finished change: "1 new feature", "3 new features".
	one, many string
	// why is "Why it matters"; %s stands for the project or projects.
	why string
	// weight ranks stories for the front page.
	weight float64
}

var themes = []themeWords{
	{ThemeBreaking, "Changes you may need to act on", "change to act on", "changes to act on",
		"Something in %s works in a new way. People who use it may have to change how they use it.", 4},
	{ThemeSecurity, "Safety", "safety change", "safety changes",
		"This work is about keeping %s safe from attack and misuse.", 3},
	{ThemeFeature, "New features", "new feature", "new features",
		"New features are there so people who use %s can do something new.", 3},
	{ThemeFix, "Problems and fixes", "problem fixed", "problems fixed",
		"Each fix is for something that went wrong in %s.", 2},
	{ThemeDocs, "Guides and docs", "change to the guides", "changes to the guides",
		"Guides help people start using %s and solve problems on their own.", 1},
	{ThemeChecks, "Tests and checks", "change to the tests", "changes to the tests",
		"Tests are there to catch mistakes in %s before they reach anyone.", 1},
	{ThemeUpkeep, "Upkeep", "upkeep change", "upkeep changes",
		"Upkeep is the routine work behind %s: updates, clean-up and small repairs.", 0.5},
	{ThemeRelease, "New versions", "new version", "new versions",
		"A new version is how finished work reaches the people who use %s.", 1},
	{ThemeOther, "Other work", "other change", "other changes",
		"The title does not say what kind of work this is. Open the item to read more.", 0.5},
}

func themeOf(key string) themeWords {
	for _, t := range themes {
		if t.theme == key {
			return t
		}
	}
	return themes[len(themes)-1]
}

const (
	// maxTitleRunes bounds a stored title.
	maxTitleRunes = 200
	// minTermRunes is the shortest word that can name what a group is about.
	minTermRunes = 4
)

var (
	// conventionalRE matches "fix(ci): " and "feat!: " at the start of a title.
	conventionalRE = regexp.MustCompile(`^([A-Za-z]+)(\([^)]*\))?(!)?:\s+`)
	// bracketTagRE matches a leading "[v6] " tag.
	bracketTagRE = regexp.MustCompile(`^\[[^\]]{1,40}\]\s*:?\s*`)
	// trailingRefRE matches a trailing "(#123)".
	trailingRefRE = regexp.MustCompile(`\s*\((?:[\w./-]*#\d+(?:,\s*)?)+\)\s*$`)
	versionRE     = regexp.MustCompile(`^(?i:release|bump version|version)?:?\s*v?\d+\.\d+(\.\d+)?\S*$`)
	bareVersionRE = regexp.MustCompile(`^[vV]?(\d+\.\d+\S*)$`)
	wordRE        = regexp.MustCompile(`[\p{L}][\p{L}\p{N}'’-]*`)
)

// emojiThemes is read in order and the first match counts, so a mark that
// begins with another one goes before it.
var emojiThemes = []struct{ mark, theme string }{
	{"✨", ThemeFeature}, {"🚀", ThemeFeature}, {"🐛", ThemeFix}, {"🚑", ThemeFix}, {"📖", ThemeDocs}, {"📝", ThemeDocs},
	{"🌱", ThemeUpkeep}, {"⚠", ThemeBreaking}, {"💥", ThemeBreaking}, {"🔒", ThemeSecurity}, {"🔐", ThemeSecurity},
}

var conventionalThemes = map[string]string{
	"feat": ThemeFeature, "feature": ThemeFeature, "fix": ThemeFix, "bugfix": ThemeFix, "hotfix": ThemeFix, "perf": ThemeFix,
	"docs": ThemeDocs, "doc": ThemeDocs, "ci": ThemeChecks, "test": ThemeChecks, "tests": ThemeChecks,
	"chore": ThemeUpkeep, "build": ThemeUpkeep, "refactor": ThemeUpkeep, "style": ThemeUpkeep, "deps": ThemeUpkeep, "revert": ThemeUpkeep,
	"security": ThemeSecurity, "sec": ThemeSecurity, "release": ThemeRelease,
}

var labelThemes = map[string]string{
	"security": ThemeSecurity, "kind/security": ThemeSecurity,
	"bug": ThemeFix, "kind/bug": ThemeFix, "type/bug": ThemeFix,
	"enhancement": ThemeFeature, "feature": ThemeFeature, "kind/feature": ThemeFeature, "kind/enhancement": ThemeFeature,
	"documentation": ThemeDocs, "docs": ThemeDocs, "kind/documentation": ThemeDocs,
	"dependencies": ThemeUpkeep, "kind/cleanup": ThemeUpkeep, "kind/chore": ThemeUpkeep,
	"kind/test": ThemeChecks, "kind/flake": ThemeChecks,
}

var firstWordThemes = map[string]string{
	"fix": ThemeFix, "fixes": ThemeFix, "fixed": ThemeFix, "add": ThemeFeature, "support": ThemeFeature,
	"document": ThemeDocs, "bump": ThemeUpkeep, "update": ThemeUpkeep, "refactor": ThemeUpkeep, "release": ThemeRelease,
}

// stopWords never name what a group of titles is about.
var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`about above adding answer answers decide gate page pages repository repositories tracking after again against agent agents also always another anything appear
because been before being below between both build bump cannot change changes code could does doing done down during each else
error every exactly fail failed failing fails feat feature first follow from give gives given have hive hold holds however inside instead into issue issues item items
just keep keeps know last later leave less like list longer look made make makes making many match missing more most much must name names need needs never next
nothing now once only onto open opened other over part pass people pull read reads release request requests right same save says seen send sent
shown shows show side since some something stay step still stop stops such take takes than that their them then there they
this those through time under until update updated updates used user using uses value version very wait want were what
when where whether which while with within without word words work worker workers works would write your
allow allows ask asks called check checked checks clear correct count create default don't drop drops each ends ensure exact existing file files find finish fixed fixes full handle hide land left move name own person place point pr prs
record records refuse remove removed replace report reports reported restore return row rows run running runs start state support test tests tell text title track true turn two way won't`) {
		m[w] = true
	}
	return m
}()

// clean is a title without its marks: control characters, a leading emoji,
// "fix(ci):", "[v6]" and a trailing "(#123)" are dropped, and the first
// letter is a capital. What is left is the author's own words.
func clean(title string) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, title)
	s = strings.Join(strings.Fields(s), " ")
	for {
		before := s
		s = strings.TrimSpace(trimSymbols(s))
		s = bracketTagRE.ReplaceAllString(s, "")
		if m := conventionalRE.FindStringSubmatch(s); m != nil && conventionalThemes[strings.ToLower(m[1])] != "" {
			s = s[len(m[0]):]
		}
		if s == before {
			break
		}
	}
	s = strings.TrimSpace(trailingRefRE.ReplaceAllString(s, ""))
	if m := bareVersionRE.FindStringSubmatch(s); m != nil {
		return "Version " + m[1]
	}
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > maxTitleRunes {
		s = strings.TrimSpace(string([]rune(s)[:maxTitleRunes-1])) + "…"
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// trimSymbols drops the emoji and other symbols a title starts with.
func trimSymbols(s string) string {
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '\ufe0f' || unicode.In(r, unicode.So, unicode.Sk, unicode.Mn)
	})
}

// classify is the kind of work an item is: what its title is marked with
// first, then its labels, then its first word.
func classify(title string, labels []string) string {
	s := strings.TrimSpace(title)
	mark := ""
	for _, e := range emojiThemes {
		if strings.HasPrefix(s, e.mark) {
			mark = e.theme
			break
		}
	}
	rest := strings.TrimSpace(trimSymbols(s))
	rest = bracketTagRE.ReplaceAllString(rest, "")
	if m := conventionalRE.FindStringSubmatch(rest); m != nil {
		if m[3] == "!" {
			return ThemeBreaking
		}
		theme := conventionalThemes[strings.ToLower(m[1])]
		// "🌱 ci: …" says more than its upkeep mark.
		if theme != "" && (mark == "" || mark == ThemeUpkeep) {
			mark = theme
		}
	}
	if versionRE.MatchString(rest) {
		return ThemeRelease
	}
	if mark != "" {
		return mark
	}
	best := len(themes)
	for _, l := range labels {
		if theme := labelThemes[strings.ToLower(strings.TrimSpace(l))]; theme != "" {
			for i, t := range themes {
				if t.theme == theme && i < best {
					best = i
				}
			}
		}
	}
	if best < len(themes) {
		return themes[best].theme
	}
	if w := wordRE.FindString(rest); w != "" {
		if theme := firstWordThemes[strings.ToLower(w)]; theme != "" {
			return theme
		}
	}
	return ThemeOther
}

// term is one candidate for what a title is about.
type term struct{ key, shown string }

// terms lists the words and pairs of words that can name what a title is
// about, without repeats. skip holds words that are the repository's name.
func terms(title string, skip map[string]bool) []term {
	var out []term
	seen := map[string]bool{}
	add := func(key, shown string) {
		if !seen[key] {
			seen[key] = true
			out = append(out, term{key, shown})
		}
	}
	prev := term{}
	at := 0
	for _, loc := range wordRE.FindAllStringIndex(title, -1) {
		w := strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(strings.ReplaceAll(title[loc[0]:loc[1]], "’", "'"), "'s"), "'"))
		key := singular(w)
		good := utf8.RuneCountInString(w) >= minTermRunes && !stopWords[w] && !stopWords[key] && !skip[w] && !skip[key]
		if !good {
			prev = term{}
			continue
		}
		add(key, w)
		if prev.key != "" && strings.TrimSpace(title[at:loc[0]]) == "" {
			add(prev.key+" "+key, prev.shown+" "+w)
		}
		prev, at = term{key, w}, loc[1]
	}
	return out
}

func singular(w string) string {
	if len(w) > minTermRunes && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is") {
		return strings.TrimSuffix(w, "s")
	}
	return w
}
