// Package pathignore implements the per-repo path ignore list
// (hivecommons/hive#21574): gitignore-style globs an owner declares
// out of scope for one repository, and the matching every lane uses to
// skip those paths.
//
// It is deliberately a small, dependency-free matcher rather than a
// full .gitignore implementation. The supported syntax is the subset an
// operator actually writes for a GitOps monorepo:
//
//   - a pattern with no slash matches that name at any depth
//     ("personal-*" matches "apps/personal-shop/manifest.yaml");
//   - a pattern with a slash is anchored at the repository root
//     ("apps/sandbox/**");
//   - a leading slash anchors a slashless pattern ("/vendor");
//   - a trailing slash marks a directory and everything below it;
//   - "*" and "?" never cross a "/", "**" does;
//   - a pattern that names a directory ignores everything below it.
//
// Negation ("!pattern") is not supported and is rejected at validation:
// an ignore list is a scope statement, and a re-include rule makes the
// effective scope depend on pattern order in a way that is hard to
// explain on the dashboard and easy to get backwards.
//
// Two safeguards are enforced here, not only in the caller:
//
//  1. Protected paths are never ignored, even if a pattern matches them.
//     These are the repository's root metadata and everything under
//     ".github/" - a hive that cannot read the workflows or the security
//     policy cannot safely review or open a PR in that repo.
//  2. Overbroad patterns that would match the whole tree are rejected by
//     Compile, and a pattern that matches a protected path is rejected too,
//     so an operator gets an error instead of a silently inert list.
package pathignore

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Matcher is a compiled ignore list. A nil or empty Matcher matches
// nothing, so "no patterns configured" is a no-op at every call site.
type Matcher struct {
	rules []rule
}

type rule struct {
	pattern string
	re      *regexp.Regexp
}

// Compile parses and validates patterns. It returns an error naming the
// offending entry; callers persist nothing when it fails.
func Compile(patterns []string) (*Matcher, error) {
	if len(patterns) == 0 {
		return &Matcher{}, nil
	}
	m := &Matcher{rules: make([]rule, 0, len(patterns))}
	for i, raw := range patterns {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("ignore_paths[%d]: entry must not be empty", i)
		}
		re, err := compileOne(trimmed)
		if err != nil {
			return nil, fmt.Errorf("ignore_paths[%d] %q: %w", i, trimmed, err)
		}
		m.rules = append(m.rules, rule{pattern: trimmed, re: re})
	}
	return m, nil
}

func compileOne(raw string) (*regexp.Regexp, error) {
	if strings.HasPrefix(raw, "!") {
		return nil, fmt.Errorf("negation is not supported; list only the paths to skip")
	}
	if strings.ContainsAny(raw, "\x00\n\r") {
		return nil, fmt.Errorf("must be a single path pattern")
	}
	p := strings.ReplaceAll(raw, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	dirOnly := strings.HasSuffix(p, "/")
	p = strings.TrimSuffix(p, "/")
	anchored := strings.HasPrefix(p, "/")
	p = strings.TrimPrefix(p, "/")
	if p == "" || p == "." {
		return nil, ErrOverbroad
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" {
			return nil, fmt.Errorf("empty path segment")
		}
		if seg == ".." {
			return nil, fmt.Errorf("must not escape the repository root")
		}
	}
	if allWildcardSegments(p) {
		return nil, ErrOverbroad
	}
	body, err := globToRegexp(p)
	if err != nil {
		return nil, err
	}
	prefix := `^(?:.*/)?`
	if anchored || strings.Contains(p, "/") {
		prefix = `^`
	}
	// A pattern that names a directory ignores its contents. A pattern that
	// names a file matches exactly; allowing the descendant suffix for every
	// pattern costs nothing on a file path and is what makes directory
	// ignores work without a tree walk to classify each entry.
	re, err := regexp.Compile(prefix + body + `(?:/.*)?$`)
	if err != nil {
		return nil, fmt.Errorf("invalid pattern: %w", err)
	}
	_ = dirOnly // the descendant suffix already covers directory semantics
	for _, sentinel := range protectedSentinels {
		if re.MatchString(sentinel) {
			return nil, fmt.Errorf("would match the protected path %q; .github/** and root metadata are never ignored", sentinel)
		}
	}
	return re, nil
}

// ErrOverbroad is returned for a pattern that would ignore the whole tree.
var ErrOverbroad = fmt.Errorf("pattern is too broad: it would match every path")

// allWildcardSegments reports whether every segment is "*" or "**".
func allWildcardSegments(p string) bool {
	segs := strings.Split(p, "/")
	if len(segs) == 0 {
		return true
	}
	for _, seg := range segs {
		if seg != "*" && seg != "**" {
			return false
		}
	}
	return true
}

// globToRegexp converts the supported glob subset to an anchored-body regex.
func globToRegexp(glob string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(glob); {
		c := glob[i]
		// Decode non-ASCII by rune so a UTF-8 path pattern is quoted as the
		// character it is, not as its individual bytes.
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(glob[i:])
			b.WriteString(regexp.QuoteMeta(string(r)))
			i += size
			continue
		}
		switch c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				i++
				if i+1 < len(glob) && glob[i+1] == '/' {
					i += 2 // consume the slash as well
					b.WriteString(`(?:[^/]+/)*`)
					continue
				}
				i++ // consume the second '*' too
				b.WriteString(`.*`)
				continue
			}
			b.WriteString(`[^/]*`)
		case '?':
			b.WriteString(`[^/]`)
		case '[':
			end := strings.IndexByte(glob[i:], ']')
			if end < 0 {
				b.WriteString(`\[`)
				i++
				continue
			}
			b.WriteString(classToRegexp(glob[i : i+end+1]))
			i += end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
		i++
	}
	return b.String(), nil
}

// classToRegexp translates one closed glob character class ("[...]") to a
// regex class that never matches "/", like "*" and "?". gitignore spells a
// negated class "[!a]" and regex "[^a]"; both are accepted. A backslash
// reaching here is literal (compileOne has already turned it into "/").
// The class is parsed so that the separator is removed from every range it
// falls in ("[x/]", "[.-0]") and added to every negation ("[^0-9]"),
// whichever way the class was written. A class the regex parser rejects (a
// reversed range) is returned as written, so regexp.Compile reports it.
func classToRegexp(class string) string {
	if strings.HasPrefix(class, "[!") {
		class = "[^" + class[2:]
	}
	class = strings.ReplaceAll(class, `\`, `\\`)
	re, err := syntax.Parse(class, syntax.Perl)
	if err != nil {
		return class
	}
	var ranges []rune
	switch re.Op {
	case syntax.OpCharClass:
		ranges = re.Rune
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			ranges = append(ranges, r, r)
		}
	case syntax.OpAnyChar:
		ranges = []rune{0, unicode.MaxRune}
	case syntax.OpAnyCharNotNL:
		ranges = []rune{0, '\n' - 1, '\n' + 1, unicode.MaxRune}
	case syntax.OpNoMatch:
	default:
		return class
	}
	var b strings.Builder
	b.WriteByte('[')
	n := 0
	writeRange := func(lo, hi rune) {
		if lo > hi {
			return
		}
		n++
		if lo == hi {
			fmt.Fprintf(&b, `\x{%x}`, lo)
			return
		}
		fmt.Fprintf(&b, `\x{%x}-\x{%x}`, lo, hi)
	}
	for k := 0; k+1 < len(ranges); k += 2 {
		lo, hi := ranges[k], ranges[k+1]
		if lo <= '/' && '/' <= hi {
			writeRange(lo, '/'-1)
			writeRange('/'+1, hi)
			continue
		}
		writeRange(lo, hi)
	}
	if n == 0 {
		// Only "/" was in the class: nothing can match.
		return `[^\x00-\x{10ffff}]`
	}
	b.WriteByte(']')
	return b.String()
}

// Empty reports whether the Matcher has no patterns.
func (m *Matcher) Empty() bool { return m == nil || len(m.rules) == 0 }

// Patterns returns the compiled patterns in configuration order.
func (m *Matcher) Patterns() []string {
	if m == nil {
		return nil
	}
	out := make([]string, 0, len(m.rules))
	for _, r := range m.rules {
		out = append(out, r.pattern)
	}
	return out
}

// Match reports whether path is ignored. Protected paths always answer
// false, whatever the patterns say.
func (m *Matcher) Match(path string) bool {
	_, ok := m.MatchPattern(path)
	return ok
}

// MatchPattern is Match that also returns the first configured pattern that
// ignored path, so a caller can report which entry skipped it. It answers
// ("", false) exactly when Match answers false.
func (m *Matcher) MatchPattern(path string) (string, bool) {
	if m.Empty() {
		return "", false
	}
	p := normalizePath(path)
	if p == "" || Protected(p) {
		return "", false
	}
	for _, r := range m.rules {
		if r.re.MatchString(p) {
			return r.pattern, true
		}
	}
	return "", false
}

// Filter returns the paths that are not ignored, preserving order. With no
// patterns it returns paths itself, so the default-off case allocates
// nothing and behaves byte-identically to the pre-feature code.
func (m *Matcher) Filter(paths []string) []string {
	if m.Empty() {
		return paths
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if !m.Match(p) {
			out = append(out, p)
		}
	}
	return out
}

// Ignored returns the ignored subset, preserving order.
func (m *Matcher) Ignored(paths []string) []string {
	if m.Empty() {
		return nil
	}
	var out []string
	for _, p := range paths {
		if m.Match(p) {
			out = append(out, p)
		}
	}
	return out
}

// normalizePath strips the forms a caller may hand us ("/a/b", "./a/b",
// "a\\b") and refuses a path that climbs out of the repository.
func normalizePath(path string) string {
	p := strings.ReplaceAll(strings.TrimSpace(path), "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return ""
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return ""
		}
	}
	return p
}

// protectedRootNames are the root-level files a hive must always see: the
// repository's identity, contribution and security policy. Matching is
// case-insensitive on the bare root name.
var protectedRootNames = map[string]bool{
	"readme":          true,
	"readme.md":       true,
	"readme.rst":      true,
	"readme.txt":      true,
	"license":         true,
	"license.md":      true,
	"license.txt":     true,
	"copying":         true,
	"codeowners":      true,
	"security":        true,
	"security.md":     true,
	"contributing":    true,
	"contributing.md": true,
	"governance":      true,
	"governance.md":   true,
	"owners":          true,
	"adopters.md":     true,
	".gitignore":      true,
	".gitattributes":  true,
	".mailmap":        true,
	"renovate.json":   true,
	"dependabot.yml":  true,
	".editorconfig":   true,
	// The committed ignore file itself (#22189): a pattern that hid it would
	// take later changes to the ignore list out of review scope.
	".hiveignore": true,
}

// protectedSentinels are concrete paths every ignore list is checked
// against at Compile time, so an overbroad pattern is an error rather than
// a silent no-op on the protected file.
var protectedSentinels = []string{
	".github/workflows/ci.yml",
	".github/CODEOWNERS",
	".github/dependabot.yml",
	"README.md",
	"LICENSE",
	"SECURITY.md",
	"CODEOWNERS",
	"CONTRIBUTING.md",
	"GOVERNANCE.md",
	"OWNERS",
	".gitignore",
	".gitattributes",
	".hiveignore",
}

// Protected reports whether path is never ignorable: anything under
// ".github/", and the repository's root metadata files.
func Protected(path string) bool {
	p := normalizePath(path)
	if p == "" {
		return true
	}
	lower := strings.ToLower(p)
	if lower == ".github" || strings.HasPrefix(lower, ".github/") {
		return true
	}
	if lower == ".git" || strings.HasPrefix(lower, ".git/") {
		return true
	}
	if !strings.Contains(p, "/") {
		return protectedRootNames[lower]
	}
	return false
}

// Sorted returns the patterns sorted, for logging and dashboard payloads.
func Sorted(patterns []string) []string {
	out := append([]string(nil), patterns...)
	sort.Strings(out)
	return out
}

// InvalidLine is one line of a committed ignore file that Compile refused.
type InvalidLine struct {
	Line int // 1-based line number in the file
	Text string
	Err  error
}

// ParseFile reads the body of a committed .hiveignore file
// (hivecommons/hive#22189): one gitignore-style pattern per line, blank
// lines and "#" comments skipped. Each remaining line is checked with the
// same Compile the operator's ignore_paths list goes through; a line it
// refuses is returned in invalid and left out of patterns, so one bad line
// never disables the rest of the file. patterns is de-duplicated in file
// order, and nil when the file declares nothing usable.
func ParseFile(content string) (patterns []string, invalid []InvalidLine) {
	seen := map[string]bool{}
	for i, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, err := Compile([]string{line}); err != nil {
			invalid = append(invalid, InvalidLine{Line: i + 1, Text: line, Err: err})
			continue
		}
		if seen[line] {
			continue
		}
		seen[line] = true
		patterns = append(patterns, line)
	}
	return patterns, invalid
}
