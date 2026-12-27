package advisory

import (
	"regexp"
	"strings"
)

// mentionPattern matches a GitHub @mention at a mention-valid position. The @
// must be preceded by start-of-text or a non-alphanumeric character so email
// addresses (user@example.com) are never touched. A preceding backtick is
// excluded so already-neutralized text stays stable (idempotency). A preceding
// slash is not: GitHub can read "/@user" as a mention too.
// The username part follows GitHub's rules: alphanumeric with interior
// hyphens, never starting or ending with a hyphen.
//
// A chain (@a@b, @@a) is one match: rewriting only its first mention would
// expose the next one.
var mentionPattern = regexp.MustCompile("(^|[^A-Za-z0-9`])((?:@+[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)+)")

// urlTail is a URL from its "://" to the next space, and urlPathMention an @
// that starts a path segment in it (https://example.com/@user).
var (
	urlTail        = regexp.MustCompile(`://\S+`)
	urlPathMention = regexp.MustCompile(`/@+([A-Za-z0-9])`)
)

const codeFenceMarker = "```"

// NeutralizeMentions rewrites every GitHub @mention in text so it can never
// notify anyone. Advisory output is posted to GitHub and the digest comment is
// REWRITTEN on every update cycle — a raw "@username" anywhere in it re-pings
// that human on every refresh, which reads as notification spam from the hive
// (see llm-d-incubation/llm-d-fast-model-actuation#580).
//
// Outside code, "@username" becomes "`username`": it renders cleanly, stays
// greppable, and never triggers a notification. The names of a chain such as
// "@a@b" are separated by spaces. Inside inline code spans and
// fenced code blocks only the "@" is dropped (backtick-wrapping there would
// corrupt the span), which still guarantees the invariant that the final body
// contains no mention-position "@username" anywhere.
//
// The function is idempotent: running it on already-neutralized text returns
// it unchanged. Email addresses and bare issue/PR refs (#123) are left
// untouched. In a URL path "/@username" becomes "/%40username", the same
// address: whether GitHub will link a URL, and so not notify, depends on the
// text around it, so no URL is trusted to hide a mention.
func NeutralizeMentions(text string) string {
	if !strings.Contains(text, "@") {
		return text
	}
	lines := strings.Split(text, "\n")
	inFence := false
	for i, line := range lines {
		if isCodeFence(line) {
			// The line itself is rewritten too: indented under a paragraph it
			// is ordinary text to GitHub, and a mention on it would notify.
			inFence = !inFence
			lines[i] = dropMentionSigns(line)
			continue
		}
		if inFence {
			// Fenced code block: dropping the @ is the only safe rewrite.
			lines[i] = dropMentionSigns(line)
			continue
		}
		lines[i] = neutralizeLine(line)
	}
	return strings.Join(lines, "\n")
}

// isCodeFence reports whether line opens or closes a backtick code fence. A
// backtick after the leading run makes it an inline code span instead
// (CommonMark: a backtick fence's info string cannot contain backticks), and
// text after that span is live.
func isCodeFence(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, codeFenceMarker) && !strings.Contains(strings.TrimLeft(trimmed, "`"), "`")
}

// dropMentionSigns drops the @ of every mention in line and adds no
// backticks. It splits on backticks so that a mention directly after one,
// which mentionPattern skips, is caught as well.
func dropMentionSigns(line string) string {
	segs := strings.Split(line, "`")
	for i, seg := range segs {
		segs[i] = rewriteMentions(seg, "")
	}
	return strings.Join(segs, "`")
}

// rewriteMentions replaces every mention in seg with its bare name between two
// copies of quote, or percent-encodes its @ in a URL path.
func rewriteMentions(seg, quote string) string {
	seg = urlTail.ReplaceAllStringFunc(seg, func(url string) string {
		return urlPathMention.ReplaceAllString(url, "/%40${1}")
	})
	return mentionPattern.ReplaceAllStringFunc(seg, func(match string) string {
		// Up to the first @ is the character before the mention. When that is
		// itself an @ (x@@a), it goes too.
		at := strings.Index(match, "@")
		names := strings.FieldsFunc(match[at:], func(r rune) bool { return r == '@' })
		return match[:at] + quote + strings.Join(names, quote+" "+quote) + quote
	})
}

// neutralizeLine applies the mention rewrite to a single non-fence line,
// treating inline code spans separately: splitting on backticks alternates
// between text outside spans (even indices — wrap the username in backticks)
// and text inside spans (odd indices — drop the @ only, so the span is not
// double-wrapped).
func neutralizeLine(line string) string {
	if !strings.Contains(line, "@") {
		return line
	}
	segs := strings.Split(line, "`")
	for i, seg := range segs {
		if i%2 == 0 {
			segs[i] = rewriteMentions(seg, "`")
		} else {
			segs[i] = rewriteMentions(seg, "")
		}
	}
	return strings.Join(segs, "`")
}
