package prosefilter

import (
	"regexp"
	"strings"
)

// PR signature placement. Every PR body the hive writes for an agent ends
// with one signature line, `-- hive: agent=<name> backend=<b> model=<m> …`,
// that people, the repos' agent audit and the PR-models count read to tell
// which agent and model wrote the PR. Leaving it to the agent lost it: a
// body rewrite dropped it, a backend footer ("Generated with Claude Code")
// landed below it, or a stale line from an earlier run stayed. The hive's
// write points (the PR relays and the egress proxy) all run the body
// through EnsurePRSignature instead.

const (
	// SignaturePrefix opens the signature line. Plain ASCII: hive never
	// writes em-dashes.
	SignaturePrefix = "-- hive:"
	// LegacySignaturePrefix is the em-dash spelling older PRs carry. It is
	// recognised and replaced, never written.
	LegacySignaturePrefix = "\u2014 hive:"
)

// signatureLineRe is a signature line: either prefix followed by key=value
// fields. Prose that only names the prefix ("-- hive: lines are what the
// audit reads") is not one.
var signatureLineRe = regexp.MustCompile(`^(?:-- |\x{2014} )hive:[ \t]+[A-Za-z_][A-Za-z0-9_]*=`)

// legacyFiledByRe is the "Filed by <lane> agent (…)" footer agent prompts
// used to end PRs with, after its Markdown emphasis is removed.
var legacyFiledByRe = regexp.MustCompile(`(?i)^filed by (?:the )?(?:[\w.-]+ )?agent(?:\s*\([^)\n]*\))?\.?$`)

// thematicBreakRe is the `---` rule such a footer sat under.
var thematicBreakRe = regexp.MustCompile(`^(?:-[ \t]*){3,}$|^(?:\*[ \t]*){3,}$|^(?:_[ \t]*){3,}$`)

// IsPRSignatureLine reports whether line, trimmed, is a signature line.
func IsPRSignatureLine(line string) bool {
	return signatureLineRe.MatchString(strings.TrimSpace(line))
}

func isLegacyFiledByFooter(trimmed string) bool {
	return legacyFiledByRe.MatchString(strings.TrimSpace(strings.Trim(trimmed, "*_")))
}

// fencedLines marks the lines inside closed fenced code blocks (fence lines
// included). A fence that never closes is not a code block, so it cannot
// hide a stale signature after it.
func fencedLines(lines []string) []bool {
	fenced := make([]bool, len(lines))
	open := -1
	var fenceChar byte
	var fenceLen int
	for i, line := range lines {
		if open >= 0 {
			if closesFence(line, fenceChar, fenceLen) {
				for j := open; j <= i; j++ {
					fenced[j] = true
				}
				open = -1
			}
			continue
		}
		if c, n := opensFence(line); c != 0 {
			open, fenceChar, fenceLen = i, c, n
		}
	}
	return fenced
}

// EnsurePRSignature returns body ending with signature as its last line,
// blank-line separated, and no other signature line: a missing one is
// added, stale and duplicate ones (either spelling) are removed, and a
// legacy "Filed by … agent" footer (with the rule above it) is dropped.
// Everything else keeps its place above the signature: hidden HTML markers,
// closing lines (`Closes #N`), backend attribution footers, the hive
// identity footer, and anything in a fenced code block. Line endings become
// "\n". An empty signature returns body unchanged. Idempotent.
func EnsurePRSignature(body, signature string) string {
	sig := strings.TrimSpace(signature)
	if sig == "" {
		return body
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	fenced := fencedLines(lines)
	keep := make([]string, 0, len(lines))
	// After a removal, blank lines that would double the gap are dropped.
	skipBlank := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !fenced[i] {
			if signatureLineRe.MatchString(trimmed) {
				skipBlank = len(keep) == 0 || strings.TrimSpace(keep[len(keep)-1]) == ""
				continue
			}
			if isLegacyFiledByFooter(trimmed) {
				j := len(keep) - 1
				for j >= 0 && strings.TrimSpace(keep[j]) == "" {
					j--
				}
				if j >= 0 && thematicBreakRe.MatchString(strings.TrimSpace(keep[j])) {
					keep = keep[:j]
				}
				skipBlank = len(keep) == 0 || strings.TrimSpace(keep[len(keep)-1]) == ""
				continue
			}
			if skipBlank && trimmed == "" {
				continue
			}
		}
		skipBlank = false
		keep = append(keep, line)
	}
	out := strings.TrimRight(strings.Join(keep, "\n"), " \t\n")
	if out == "" {
		return sig
	}
	return out + "\n\n" + sig
}

// lastPRSignatureLine is the index of body's last signature line outside
// closed fenced code, the lines EnsurePRSignature removes, or -1.
func lastPRSignatureLine(lines []string) int {
	fenced := fencedLines(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if !fenced[i] && IsPRSignatureLine(lines[i]) {
			return i
		}
	}
	return -1
}

// HasPRSignatureLine reports whether body carries a signature line by the
// rule EnsurePRSignature removes by: outside closed fenced code, the
// trimmed line opens with either prefix followed by a key=value field.
func HasPRSignatureLine(body string) bool {
	return lastPRSignatureLine(strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")) >= 0
}

// KeepPRSignatureLast re-places body's own signature (its last signature
// line, as HasPRSignatureLine reads it) at the end, for a hive edit that
// appended a line below it. A body with no signature line is returned
// byte-identical.
func KeepPRSignatureLast(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if i := lastPRSignatureLine(lines); i >= 0 {
		return EnsurePRSignature(body, lines[i])
	}
	return body
}
