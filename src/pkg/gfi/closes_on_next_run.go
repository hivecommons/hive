package gfi

import (
	"regexp"
	"strings"
)

// Self-closing workflow issues (hivecommons/hive#21670).
//
// Many repositories run a workflow that opens an issue when a scheduled run
// fails, comments on it while the failure lasts, and closes it again itself
// once a later run passes. Before a fix merges such an issue is real work.
// After the fix merges its only remaining step is the workflow's next run,
// which may be days away, and nothing the owner or an agent does moves it.
//
// The workflow opts in by writing ClosesOnNextRunMarker into the issue body
// on a line of its own. The marker counts only outside fenced code blocks,
// indented code and inline code spans, and only on an issue a bot or GitHub
// App account opened, so a person cannot use it to hide an issue.
//
// Unlike TrackingMarker the issue stays work: the marker only says who
// closes it once a merged fix has landed. A comment from the issue's author
// after that merge (the workflow's "failed again") makes it work again.
const (
	// ClosesOnNextRunMarker is the body marker a self-closing workflow
	// writes.
	ClosesOnNextRunMarker = "<!-- hive:closes-on-next-run -->"
)

// closesOnNextRunLineRE matches a line that is the marker alone, tolerating
// whitespace inside the comment and up to three spaces of indentation (four
// make it an indented code block).
var closesOnNextRunLineRE = regexp.MustCompile(`^ {0,3}<!--\s*hive:closes-on-next-run\s*-->\s*$`)

// HasClosesOnNextRunMarker reports whether body carries
// ClosesOnNextRunMarker on a line of its own, outside code.
func HasClosesOnNextRunMarker(body string) bool {
	if !strings.Contains(body, "hive:closes-on-next-run") {
		return false
	}
	for _, line := range strings.Split(blankCodeSpans(dropFencedLines(body)), "\n") {
		if closesOnNextRunLineRE.MatchString(strings.TrimRight(line, "\r")) {
			return true
		}
	}
	return false
}

// ClosesOnNextRun reports whether an issue opened by author with body is a
// self-closing workflow issue: a bot or GitHub App account (a login ending
// in "[bot]") opened it and the body carries the marker.
func ClosesOnNextRun(author, body string) bool {
	return isBotAccountLogin(author) && HasClosesOnNextRunMarker(body)
}

// isBotAccountLogin reports whether login is a bot or GitHub App account as GitHub
// names them in the REST API ("github-actions[bot]", "my-app[bot]").
func isBotAccountLogin(login string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

// dropFencedLines blanks every line inside a ``` or ~~~ fenced code block,
// fence lines included, keeping the line count.
func dropFencedLines(body string) string {
	lines := strings.Split(body, "\n")
	fence := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case fence != "":
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			lines[i] = ""
		case strings.HasPrefix(trimmed, "```"):
			fence = "```"
			lines[i] = ""
		case strings.HasPrefix(trimmed, "~~~"):
			fence = "~~~"
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n")
}

// blankCodeSpans replaces the content of every inline code span (a run of
// backticks up to the next run of the same length, which may span lines)
// with spaces, keeping newlines so line structure is unchanged. A backtick
// run with no closing run is literal text.
func blankCodeSpans(text string) string {
	b := []byte(text)
	for i := 0; i < len(b); {
		if b[i] != '`' {
			i++
			continue
		}
		n := backtickRun(b, i)
		end := -1
		for j := i + n; j < len(b); {
			if b[j] != '`' {
				j++
				continue
			}
			m := backtickRun(b, j)
			if m == n {
				end = j
				break
			}
			j += m
		}
		if end < 0 {
			i += n
			continue
		}
		for k := i; k < end+n; k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
		i = end + n
	}
	return string(b)
}

// backtickRun is the length of the run of backticks starting at b[i].
func backtickRun(b []byte, i int) int {
	n := 0
	for i+n < len(b) && b[i+n] == '`' {
		n++
	}
	return n
}
