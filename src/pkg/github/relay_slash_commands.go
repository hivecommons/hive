package github

import (
	"regexp"
	"strings"
)

// Agent-authored text the relays post is written under the hive's own
// account, so a line shaped like a bot slash command (`/lgtm`, `/approve`,
// `/hold`, `/retest`, `/ok-to-test`, ...) would be obeyed as the hive: Prow
// takes it as a maintainer command, and the hive's own dashboard-approval
// parser (ParsePRApprovalCommandComment) trusts any hive-authored comment that
// leads with `/lgtm` or `/approve`. Agents have no business issuing those
// (their policies say they cannot re-run CI or approve), so every relayed body
// has such lines escaped: a leading backslash renders the same in Markdown but
// no longer matches a command parser, which anchors the slash at line start.

// slashCommandLine matches a line whose first non-blank text is a slash
// command word: a slash, a letter, then letters, digits or dashes, ending at
// whitespace or end of line. A path such as /var/run/x does not match, since
// the word is followed by another slash.
var slashCommandLine = regexp.MustCompile(`^([ \t]*)(/[A-Za-z][A-Za-z0-9-]*)([ \t\r]|$)`)

// NeutralizeSlashCommands escapes every command-shaped line in an
// agent-authored body so no bot treats it as a command from the hive's
// account. Other lines are returned unchanged.
func NeutralizeSlashCommands(body string) string {
	if !strings.Contains(body, "/") {
		return body
	}
	lines := strings.Split(body, "\n")
	changed := false
	for i, line := range lines {
		if m := slashCommandLine.FindStringSubmatchIndex(line); m != nil {
			indentEnd := m[3]
			lines[i] = line[:indentEnd] + `\` + line[indentEnd:]
			changed = true
		}
	}
	if !changed {
		return body
	}
	return strings.Join(lines, "\n")
}
