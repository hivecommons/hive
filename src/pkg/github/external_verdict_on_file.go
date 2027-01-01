package github

import (
	"strings"

	"github.com/hivecommons/hive/pkg/review"
)

// ExternalVerdictsOnFile returns a test for "every configured perspective has a
// report on file for this head". The verdict route refuses each of them as a
// duplicate from that moment, while the aggregate the review queue reads is
// written only when the evaluation cycle collects the files. A review started
// in between can record nothing (hivecommons/hive#28079).
//
// The report directory is listed once, on the first call, so one test serves
// one page of the reviewer lane.
func (c *Client) ExternalVerdictsOnFile() func(repo string, number int, head string) bool {
	dir := review.ReportDir("")
	var all []string
	listed := false
	return func(repo string, number int, head string) bool {
		if strings.TrimSpace(head) == "" {
			return false
		}
		perspectives := c.perspectivesForRepo(repo).List()
		if !listed {
			all, listed = externalVerdictDirNames(dir), true
		}
		names := externalVerdictReportNames(all, repo, number)
		if len(names) < len(perspectives) {
			return false
		}
		for _, p := range perspectives {
			if !externalVerdictStoredIn(dir, names, p, head) {
				return false
			}
		}
		return true
	}
}
