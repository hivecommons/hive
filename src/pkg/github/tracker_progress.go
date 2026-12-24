package github

import "strings"

// RendersAsTracker reports whether a row is a tracker: a list of work that no
// agent is handed as one task. The definition, which every surface shares:
//
//   - IsTrackerIssue says so: a tracker label (`meta-tracker`, `tracker`,
//     `tracking`, `epic`), a title that names the issue a tracker, a task list
//     of trackerTaskListMin or more issue links, or the Spek umbrella marker; or
//   - it has child issues: GitHub sub-issues, recorded children or that same
//     task list (progress).
//
// A merged pull request that covered part of an issue
// (hive/partially-addressed) does not make it one: what is left is ordinary
// work (hivecommons/hive#26711). It is not a parent-close signal.
func RendersAsTracker(isTracker bool, progress *IssueChildren) bool {
	return isTracker || progress != nil
}

// TrackerTaskProgress counts issue-delegating checklist entries, not ordinary
// implementation tasks. Like isTracker, it requires trackerTaskListMin references.
// Checked boxes are the body's recorded completion state;
// a populated Issue.Children (from the child ledger) takes precedence.
func TrackerTaskProgress(body string) *IssueChildren {
	entries := trackerTaskListRe.FindAllString(body, -1)
	if len(entries) < trackerTaskListMin {
		return nil
	}
	progress := &IssueChildren{Total: len(entries)}
	for _, entry := range entries {
		if strings.Contains(strings.ToLower(entry), "[x]") {
			progress.Completed++
		}
	}
	return progress
}
