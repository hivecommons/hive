package github

import (
	"regexp"
	"strings"
)

// checkSummaryMaxLines and checkSummaryLineMax bound what checkSummaryLines
// takes from one check run.
const (
	checkSummaryMaxLines = 3
	checkSummaryLineMax  = 300
)

// markdownLinkTarget matches a markdown link so only its text is kept.
var markdownLinkTarget = regexp.MustCompile(`\[([^\]]+)\]\([^)\s]+\)`)

// checkSummaryLines returns the first lines of a check run's summary that say
// something. An app such as DCO reports its reason there and leaves no
// annotations (hivecommons/hive#25690). When the text has its own
// "Summary" heading, the reason is below it and general advice is above.
func checkSummaryLines(summary string) []string {
	lines := strings.Split(strings.ReplaceAll(summary, "\r\n", "\n"), "\n")
	start := 0
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") && strings.EqualFold(strings.TrimSpace(strings.TrimLeft(line, "#")), "summary") {
			start = i + 1
		}
	}
	var out []string
	for _, line := range lines[start:] {
		line = markdownLinkTarget.ReplaceAllString(strings.TrimSpace(line), "$1")
		if line == "" || line == "---" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") {
			continue
		}
		if len(line) > checkSummaryLineMax {
			line = strings.ToValidUTF8(line[:checkSummaryLineMax], "")
		}
		out = append(out, line)
		if len(out) == checkSummaryMaxLines {
			break
		}
	}
	return out
}
