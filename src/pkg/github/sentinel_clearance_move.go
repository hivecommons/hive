package github

import (
	"context"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/sentinel"
)

// sentinelMovedPrefix starts the marker comment's second digest line: what the
// alert flagged, without the line numbers it sits at (sentinelMovedDigest).
const sentinelMovedPrefix = "<!-- hive-sentinel-content-moved "

var (
	sentinelMovedRE       = regexp.MustCompile(`<!-- hive-sentinel-content-moved ([0-9a-f]{64}) -->`)
	sentinelHunkNumbersRE = regexp.MustCompile(`(?m)^@@ -\d+(,\d+)? \+\d+(,\d+)? @@`)
)

// sentinelMovedDigest is sentinelFlaggedDigest with the start line numbers of
// every hunk left out. Rules, paths, statuses, hunk lengths, context lines and
// whitespace all still count. "" when sentinelFlaggedDigest is "".
func sentinelMovedDigest(findings []sentinel.Finding, files []sentinel.File) string {
	moved := append([]sentinel.File(nil), files...)
	for i := range moved {
		moved[i].Patch = sentinelHunkNumbersRE.ReplaceAllString(moved[i].Patch, "@@ -${1} +${2} @@")
	}
	return sentinelFlaggedDigest(findings, moved)
}

// sentinelWithMovedDigest appends the second digest line to a marker comment
// body; an empty digest leaves the body as it was.
func sentinelWithMovedDigest(body string, findings []sentinel.Finding, files []sentinel.File) string {
	digest := sentinelMovedDigest(findings, files)
	if digest == "" {
		return body
	}
	return body + sentinelMovedPrefix + digest + " -->\n"
}

// sentinelMovedByCleanBaseMerge reports whether head shows a reviewer the same
// flagged changes as the head body was written for, at other line numbers.
// Both must hold: the flagged changes are equal apart from line numbers, and
// every commit head adds is a clean merge of the base branch
// (ReviewCarriedAcrossCleanBaseMerge). The first alone would accept a push
// that moves a change inside its file; the second alone ignores whitespace.
// Anything missing or unreadable is false, so the alert comes back.
func (c *Client) sentinelMovedByCleanBaseMerge(ctx context.Context, owner, repo string, number int, body, head string, findings []sentinel.Finding, files []sentinel.File) bool {
	m := sentinelMovedRE.FindStringSubmatch(body)
	digest := sentinelMovedDigest(findings, files)
	if m == nil || digest == "" || m[1] != digest {
		return false
	}
	from := strings.TrimSpace(sentinelMarkerHead(body))
	return from != "" && ReviewCarriedAcrossCleanBaseMerge(ctx, c.client, owner, repo, number, from, head)
}
