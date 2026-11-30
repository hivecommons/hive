package prosefilter

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Agent-authored text that reaches GitHub under the hive's own account (a
// relayed issue, PR or review body, or an agent's own `gh` write through the
// egress proxy) must not carry a line shaped like a bot slash command
// (`/lgtm`, `/approve`, `/hold`, `/retest`, `/ok-to-test`, `/hive decision`,
// ...): Prow takes it as a maintainer command, and the hive's own
// dashboard-approval parser (ParsePRApprovalCommandComment) trusts any
// hive-authored comment that leads with `/lgtm` or `/approve`. Agents have no
// business issuing those (their policies say they cannot re-run CI or
// approve), so such lines are escaped with a backslash before the slash.
// Outside code blocks Markdown renders it as the plain slash; inside a code
// block the backslash shows. Either way no command parser matches it any
// more (hivecommons/hive#20580, #20584).

// NeutralizeSlashCommands escapes every command-shaped line in an
// agent-authored body so no bot treats it as a command from the hive's
// account. A line is command-shaped when, after any leading whitespace (any
// Unicode space, the same set strings.TrimSpace strips, so a parser that
// trims cannot be fooled by a non-breaking or vertical space), it starts with
// a slash, a letter, then letters, digits or dashes, ending at whitespace or
// end of line. Paths such as /var/run/x are left alone. Other lines are
// returned unchanged.
//
// A line starts at the beginning of the body and after every line feed or
// carriage return, so a lone "\r" separator cannot hide a command from a
// parser that treats it as a line break.
func NeutralizeSlashCommands(body string) string {
	out, _ := NeutralizeSlashCommandsCounted(body)
	return out
}

// NeutralizeSlashCommandsCounted is NeutralizeSlashCommands that also reports
// how many lines it escaped.
func NeutralizeSlashCommandsCounted(body string) (string, int) {
	if !strings.Contains(body, "/") {
		return body, 0
	}
	var b strings.Builder
	n := 0
	start := 0
	for start <= len(body) {
		end := strings.IndexAny(body[start:], "\r\n")
		line := body[start:]
		if end >= 0 {
			line = body[start : start+end]
		}
		if at, ok := slashCommandAt(line); ok {
			if n == 0 {
				b.Grow(len(body) + 1)
				b.WriteString(body[:start])
			}
			b.WriteString(line[:at])
			b.WriteByte('\\')
			b.WriteString(line[at:])
			n++
		} else if n > 0 {
			b.WriteString(line)
		}
		if end < 0 {
			break
		}
		if n > 0 {
			b.WriteByte(body[start+end])
		}
		start += end + 1
	}
	if n == 0 {
		return body, 0
	}
	return b.String(), n
}

// slashCommandAt reports the byte offset of the slash when line is
// command-shaped (see NeutralizeSlashCommands).
func slashCommandAt(line string) (int, bool) {
	at := len(line) - len(strings.TrimLeftFunc(line, unicode.IsSpace))
	rest := line[at:]
	if len(rest) < 2 || rest[0] != '/' || !isASCIILetter(rest[1]) {
		return 0, false
	}
	j := 2
	for j < len(rest) && (isASCIILetter(rest[j]) || (rest[j] >= '0' && rest[j] <= '9') || rest[j] == '-') {
		j++
	}
	if j == len(rest) {
		return at, true
	}
	r, _ := utf8.DecodeRuneInString(rest[j:])
	return at, unicode.IsSpace(r)
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// mayHoldSlashJSON reports whether a JSON document could hold a slash in a
// string: raw, as `\/`, or as a \u escape (`\u002f`).
func mayHoldSlashJSON(body []byte) bool {
	return bytes.Contains(body, []byte("/")) || bytes.Contains(body, []byte(`\u`))
}

// NeutralizeSlashCommandsJSON applies NeutralizeSlashCommands, at any depth
// of a JSON document, to the string values stored under a Prose key in keys
// (Title keys are skipped: a title is never read as a command). Every other
// value is preserved. A body that is not JSON, or has nothing to escape, is
// returned unchanged with zero Stats; only a changed body is re-encoded (keys
// sorted, no HTML escaping). Stats.Fields counts the strings changed and
// Stats.SlashCommands the lines escaped.
func NeutralizeSlashCommandsJSON(body []byte, keys Keys) ([]byte, Stats) {
	if len(keys) == 0 {
		return body, Stats{}
	}
	return neutralizeJSON(body, func(doc any, fn func(string) string) any {
		return rewriteTree(doc, keys, func(s string, kind Kind) string {
			if kind != Prose {
				return s
			}
			return fn(s)
		})
	})
}

// NeutralizeSlashCommandsJSONAll applies NeutralizeSlashCommands to every
// string value at any depth of a JSON document, whatever its key. It is for a
// GraphQL mutation's variables, whose names the caller picks: `body: $b`
// carries a comment as well as `body: $body` does.
func NeutralizeSlashCommandsJSONAll(body []byte) ([]byte, Stats) {
	return neutralizeJSON(body, rewriteAllStrings)
}

// neutralizeJSON decodes body, lets walk apply the escape to the strings it
// picks, and re-encodes the document only when a string changed.
func neutralizeJSON(body []byte, walk func(doc any, fn func(string) string) any) ([]byte, Stats) {
	if !mayHoldSlashJSON(body) {
		return body, Stats{}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil || dec.More() {
		return body, Stats{}
	}
	var st Stats
	doc = walk(doc, func(s string) string {
		clean, n := NeutralizeSlashCommandsCounted(s)
		if n > 0 {
			st.Fields++
			st.SlashCommands += n
		}
		return clean
	})
	if st.Fields == 0 {
		return body, Stats{}
	}
	out, err := marshalNoEscape(doc)
	if err != nil {
		return body, Stats{}
	}
	return out, st
}

// rewriteAllStrings applies fn to every string value at any depth of doc.
func rewriteAllStrings(v any, fn func(string) string) any {
	switch t := v.(type) {
	case string:
		return fn(t)
	case map[string]any:
		for k, child := range t {
			t[k] = rewriteAllStrings(child, fn)
		}
		return t
	case []any:
		for i, child := range t {
			t[i] = rewriteAllStrings(child, fn)
		}
		return t
	default:
		return v
	}
}
