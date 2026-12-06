package github

import (
	"regexp"
	"strings"
)

// summaryNeedLabel is the Summary block line a hive agent uses to say what
// it needs from a person before the work can go on.
const summaryNeedLabel = "what i need from you"

// summaryDecisionAsk matches a "What I need from you" answer that asks a
// maintainer or owner to decide, confirm or accept something. It is kept
// narrow on purpose: lines such as "nothing" or "review the PR" do not match.
var summaryDecisionAsk = regexp.MustCompile(`(?i)\b(?:maintainers?|owners?)\s+(?:(?:to|must|should|needs? to|has to|have to)\s+)?(?:decides?|confirms?|accepts?)\b`)

// summaryAsksMaintainerDecision reports whether the Summary block of a
// hive-filed issue body (everything before the first "---" rule) has a
// "What I need from you" line asking a maintainer or owner to decide,
// confirm or accept something (hivecommons/hive#21747). Such an issue is
// filed as if the agent had passed --needs-decision, so it starts parked
// instead of in the contributor queue.
func summaryAsksMaintainerDecision(body string) bool {
	lines := strings.Split(body, "\n")
	for i := 0; i < len(lines); i++ {
		raw := strings.TrimSpace(lines[i])
		if raw == "---" || raw == "***" || raw == "___" {
			return false
		}
		line := strings.TrimSpace(strings.Trim(raw, "*#>-_ "))
		if !strings.HasPrefix(strings.ToLower(line), summaryNeedLabel) {
			continue
		}
		rest := strings.TrimSpace(strings.Trim(line[len(summaryNeedLabel):], "*_ "))
		rest = strings.TrimSpace(strings.Trim(strings.TrimPrefix(rest, ":"), "*_ "))
		if rest == "" {
			// Label on its own line: the answer is the next non-empty line.
			for j := i + 1; j < len(lines); j++ {
				if next := strings.TrimSpace(lines[j]); next != "" {
					rest = next
					break
				}
			}
		}
		return summaryDecisionAsk.MatchString(rest)
	}
	return false
}
