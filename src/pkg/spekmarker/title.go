package spekmarker

import (
	"regexp"
	"strings"
)

// TitleTag is the readable producer tag every issue the hive files from a
// Spek publish leads its title with (hivecommons/hive#23635). A task UUID in
// the title read as if it were the author; the plan and task ids belong in
// the body (the spek:publish marker and the task line), never in the title.
const TitleTag = "spektacular"

var (
	// leadingBracketRE matches one leading `[tag]` of a title.
	leadingBracketRE = regexp.MustCompile(`^\s*\[([^\]\n]+)\]\s*`)
	// uuidRE matches a canonical UUID, the shape of a Spek task id.
	uuidRE = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// IssueTitle returns title as a Spek-published issue carries it: every
// leading `[<task id>]` tag (a UUID, or one of taskIDs) and any earlier
// `[spektacular]` tag dropped, then `[spektacular] ` in front. It is
// idempotent, so the publish route and the RFC release path can both run a
// title through it. A title that is nothing but task-id tags keeps the bare
// tag.
func IssueTitle(title string, taskIDs ...string) string {
	rest := strings.TrimSpace(title)
	for {
		m := leadingBracketRE.FindStringSubmatch(rest)
		if m == nil {
			break
		}
		tag := strings.TrimSpace(m[1])
		if !strings.EqualFold(tag, TitleTag) && !isTaskIDTag(tag, taskIDs) {
			break
		}
		rest = strings.TrimSpace(rest[len(m[0]):])
	}
	if rest == "" {
		return "[" + TitleTag + "]"
	}
	return "[" + TitleTag + "] " + rest
}

func isTaskIDTag(tag string, taskIDs []string) bool {
	if uuidRE.MatchString(tag) {
		return true
	}
	for _, id := range taskIDs {
		if id = strings.TrimSpace(id); id != "" && strings.EqualFold(tag, id) {
			return true
		}
	}
	return false
}
