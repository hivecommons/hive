package gfi

import (
	"regexp"
	"strings"
)

var (
	// fenceLineRE splits a line into its blockquote prefix, a fence run of
	// three or more backticks or tildes (optionally opening a list item),
	// and whatever follows the run.
	fenceLineRE = regexp.MustCompile("^((?:[ \t]*>)*)[ \t]*(?:(?:[-*+]|[0-9]+[.)])[ \t]+)?(`{3,}|~{3,})(.*)$")
	// blockStartRE matches a line that ends the paragraph before it, so no
	// inline code span can reach across it: blank, list item or heading.
	blockStartRE = regexp.MustCompile(`^(?:[ \t]*>)*[ \t]*(?:$|(?:[-*+]|[0-9]+[.)])[ \t]|#{1,6}[ \t])`)
)

// withoutCode returns Markdown text with its fenced code blocks and inline
// code spans blanked, leaving real HTML comments intact.
func withoutCode(text string) string {
	var out, block strings.Builder
	flush := func() {
		out.WriteString(withoutCodeSpans(block.String()))
		block.Reset()
	}
	fence, depth := "", 0 // the open fence run and its blockquote depth
	for _, line := range strings.SplitAfter(text, "\n") {
		bare := strings.TrimRight(line, "\r\n")
		m := fenceLineRE.FindStringSubmatch(bare)
		if fence != "" {
			// A fence also ends where the blockquote holding it ends.
			quoted := strings.TrimLeft(bare, " \t")
			if depth == 0 || strings.HasPrefix(quoted, ">") {
				if m != nil && strings.Count(m[1], ">") == depth &&
					strings.HasPrefix(m[2], fence) && strings.TrimSpace(m[3]) == "" {
					fence = ""
				}
				out.WriteString("\n")
				continue
			}
			fence = ""
		}
		// A backtick fence's info string holds no backtick; one that does
		// is an inline span such as ```x```.
		if m != nil && (m[2][0] == '~' || !strings.Contains(m[3], "`")) {
			flush()
			fence, depth = m[2], strings.Count(m[1], ">")
			out.WriteString("\n")
			continue
		}
		if blockStartRE.MatchString(bare) {
			flush()
		}
		block.WriteString(line)
	}
	flush()
	return out.String()
}

// withoutCodeSpans blanks the inline code spans of one block. A span opens
// with a run of backticks and closes at the next run of the same length.
func withoutCodeSpans(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		n := 1
		switch {
		case strings.HasPrefix(s[i:], "<!--"):
			// Backticks inside a real comment open nothing.
			if end := strings.Index(s[i+4:], "-->"); end >= 0 {
				n = 4 + end + 3
			}
		case s[i] == '\\' && i+1 < len(s):
			n = 2 // an escaped backtick opens nothing
		case s[i] == '`':
			n = leadingBacktickRun(s[i:])
			if end := closingRun(s[i+n:], n); end >= 0 {
				out.WriteByte(' ')
				i += n + end
				continue
			}
		}
		out.WriteString(s[i : i+n])
		i += n
	}
	return out.String()
}

// leadingBacktickRun counts the backticks s starts with.
func leadingBacktickRun(s string) int {
	return len(s) - len(strings.TrimLeft(s, "`"))
}

// closingRun returns the offset just past the first run of exactly n
// backticks in s, or -1.
func closingRun(s string, n int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		run := leadingBacktickRun(s[i:])
		i += run
		if run == n {
			return i
		}
	}
	return -1
}
