package dashboard

import (
	"regexp"
	"strings"
)

// activityItemURLRE matches an https link to an issue or a pull request.
// Group 1 is owner/repo and group 2 is the number. A tail that starts with
// "/", "?" or "#" (a "/files" tab, a comment anchor) is part of the match, so
// the whole link is replaced.
var activityItemURLRE = regexp.MustCompile(`https://[^/\s<>"']+/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(?:pull|issues)/(\d+)(?:[/?#][^\s<>"']*)?`)

// activityItemRefRE matches an "owner/repo#N" reference. Group 1 is
// owner/repo and group 2 is the number.
var activityItemRefRE = regexp.MustCompile(`([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)`)

// activityFeedReason is the reason text of a Live activity entry. A link or an
// "owner/repo#N" reference to an issue or pull request in the task's own
// repository becomes "#N" first, because the entry's task text already names
// that repository. The result then goes through activityFailureReason, so
// links and references to any other repository are still hidden.
func activityFeedReason(reason, task string) string {
	if t, ok := parseBattleLogTask(task); ok {
		for _, re := range []*regexp.Regexp{activityItemURLRE, activityItemRefRE} {
			reason = re.ReplaceAllStringFunc(reason, func(match string) string {
				m := re.FindStringSubmatch(match)
				if !strings.EqualFold(m[1], t.Repo) {
					return match
				}
				return "#" + m[2]
			})
		}
	}
	return activityFailureReason(reason)
}
