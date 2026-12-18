package github

import "strings"

// rerouteDecision accepts `/hive decision reroute`, optionally naming the
// clanker to hand the work to: `/hive decision reroute @login` or
// `/hive decision reroute to @login` (hivecommons/hive#23077). to is the
// login without its @, "" for any online clanker. Any other decision text
// is not a reroute.
func rerouteDecision(command unparkCommand) (to string, ok bool) {
	if command.Kind != unparkCommandDecision {
		return "", false
	}
	words := strings.Fields(firstNonEmptyLine(command.DecisionText()))
	if len(words) == 0 || !strings.EqualFold(strings.TrimRight(words[0], decisionApprovalWordPunct), "reroute") {
		return "", false
	}
	rest := words[1:]
	if len(rest) > 0 && strings.EqualFold(rest[0], "to") {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return "", true
	}
	to = strings.TrimPrefix(strings.TrimRight(rest[0], decisionApprovalWordPunct), "@")
	if strings.EqualFold(to, "any") {
		to = ""
	}
	return to, true
}
