package skin

import (
	"regexp"
	"strings"
)

var cssCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)

// groupAtRules hold nested style rules; any other block at-rule (font-face,
// keyframes, page, ...) holds declarations or keyframe steps, not selectors.
var groupAtRules = map[string]bool{
	"media": true, "supports": true, "container": true, "layer": true,
	"document": true, "-moz-document": true, "scope": true, "starting-style": true,
}

type deepSelector struct {
	selector string
	depth    int
}

const (
	frameRules = iota // children are style rules
	frameStyle        // a style rule; children are declarations or nested rules
	frameOther        // children are not selectors
)

type cssFrame struct {
	kind  int
	depth int
}

// deepSelectors returns every selector in css deeper than limit, in source
// order. Depth counts compound selectors joined by combinators, so
// "body .a > .b" is 3; nested rules add their parent's depth.
func deepSelectors(css string, limit int) []deepSelector {
	css = cssCommentRe.ReplaceAllString(css, "")
	var out []deepSelector
	stack := []cssFrame{{kind: frameRules}}
	var buf strings.Builder
	var quote rune
	escaped := false
	for _, r := range css {
		if quote != 0 {
			buf.WriteRune(r)
			switch {
			case escaped:
				escaped = false
			case r == '\\':
				escaped = true
			case r == quote:
				quote = 0
			}
			continue
		}
		switch r {
		case '"', '\'':
			quote = r
			buf.WriteRune(r)
		case '{':
			prelude := strings.TrimSpace(buf.String())
			buf.Reset()
			parent := stack[len(stack)-1]
			switch {
			case parent.kind == frameOther:
				stack = append(stack, cssFrame{kind: frameOther})
			case strings.HasPrefix(prelude, "@"):
				if groupAtRules[atRuleName(prelude)] {
					stack = append(stack, cssFrame{kind: frameRules, depth: parent.depth})
				} else {
					stack = append(stack, cssFrame{kind: frameOther})
				}
			default:
				nested := parent.kind == frameStyle || parent.depth > 0
				deepest := parent.depth
				for _, sel := range splitTopLevel(prelude, ',') {
					sel = strings.TrimSpace(sel)
					if sel == "" {
						continue
					}
					d := parent.depth + compoundCount(sel, nested)
					if d > deepest {
						deepest = d
					}
					if d > limit {
						out = append(out, deepSelector{selector: sel, depth: d})
					}
				}
				stack = append(stack, cssFrame{kind: frameStyle, depth: deepest})
			}
		case '}':
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			buf.Reset()
		case ';':
			buf.Reset()
		default:
			buf.WriteRune(r)
		}
	}
	return out
}

// splitTopLevel splits s on sep outside parentheses and brackets.
func splitTopLevel(s string, sep rune) []string {
	var parts []string
	level, start := 0, 0
	for i, r := range s {
		switch r {
		case '(', '[':
			level++
		case ')', ']':
			if level > 0 {
				level--
			}
		case sep:
			if level == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// compoundCount counts the compound selectors in one complex selector. In a
// nested rule a leading compound that starts with & refers to the parent
// and adds no depth.
func compoundCount(sel string, nested bool) int {
	var compounds []string
	var cur strings.Builder
	level := 0
	flush := func() {
		if cur.Len() > 0 {
			compounds = append(compounds, cur.String())
			cur.Reset()
		}
	}
	for _, r := range sel {
		switch {
		case r == '(' || r == '[':
			level++
			cur.WriteRune(r)
		case r == ')' || r == ']':
			if level > 0 {
				level--
			}
			cur.WriteRune(r)
		case level == 0 && (r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '>' || r == '+' || r == '~'):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	n := len(compounds)
	if nested && n > 0 && strings.HasPrefix(compounds[0], "&") {
		n--
	}
	return n
}

// atRuleName returns the lowercased name of an at-rule prelude such as
// "@media (max-width: 600px)".
func atRuleName(prelude string) string {
	name := strings.TrimPrefix(prelude, "@")
	if i := strings.IndexAny(name, " \t\n\r("); i >= 0 {
		name = name[:i]
	}
	return strings.ToLower(name)
}
