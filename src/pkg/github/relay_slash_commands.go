package github

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Agent-authored text the relays post is written under the hive's own
// account, so a line shaped like a bot slash command (`/lgtm`, `/approve`,
// `/hold`, `/retest`, `/ok-to-test`, ...) would be obeyed as the hive: Prow
// takes it as a maintainer command, and the hive's own dashboard-approval
// parser (ParsePRApprovalCommandComment) trusts any hive-authored comment that
// leads with `/lgtm` or `/approve`. Agents have no business issuing those
// (their policies say they cannot re-run CI or approve), so every relayed body
// has such lines escaped with a backslash before the slash. Outside code
// blocks Markdown renders it as the plain slash; inside a code block the
// backslash shows. Either way no command parser matches it any more.

// NeutralizeSlashCommands escapes every command-shaped line in an
// agent-authored body so no bot treats it as a command from the hive's
// account. A line is command-shaped when, after any leading whitespace (any
// Unicode space, the same set strings.TrimSpace strips, so a parser that
// trims cannot be fooled by a non-breaking or vertical space), it starts with
// a slash, a letter, then letters, digits or dashes, ending at whitespace or
// end of line. Paths such as /var/run/x are left alone. Other lines are
// returned unchanged.
func NeutralizeSlashCommands(body string) string {
	if !strings.Contains(body, "/") {
		return body
	}
	lines := strings.Split(body, "\n")
	changed := false
	for i, line := range lines {
		if at, ok := slashCommandAt(line); ok {
			lines[i] = line[:at] + `\` + line[at:]
			changed = true
		}
	}
	if !changed {
		return body
	}
	return strings.Join(lines, "\n")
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
