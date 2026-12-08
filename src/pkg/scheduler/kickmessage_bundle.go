package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// issueBundle is a set of ready issues in one repository whose predicted
// primary file is the same: one work package, one PR (hivecommons/hive#22364).
type issueBundle struct {
	Repo   string
	File   string
	Issues []github.Issue
}

// bundleSameFileIssues groups issues by repository and predicted primary file
// (github.IssuePrimaryFile). Only groups of two or more are returned, in the
// order their first member appears; issues with no predicted file, no number,
// or a file no other issue shares stay out of every bundle.
func bundleSameFileIssues(issues []github.Issue) []issueBundle {
	index := make(map[string]int)
	var groups []issueBundle
	for _, issue := range issues {
		if issue.Number <= 0 {
			continue
		}
		file := github.IssuePrimaryFile(issue.Title, issue.Body)
		if file == "" {
			continue
		}
		key := issue.Repo + "\x00" + file
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, issueBundle{Repo: issue.Repo, File: file})
		}
		groups[i].Issues = append(groups[i].Issues, issue)
	}
	var out []issueBundle
	for _, g := range groups {
		if len(g.Issues) >= 2 {
			out = append(out, g)
		}
	}
	return out
}

// bundleIssueRefs renders a bundle's members as display refs.
func bundleIssueRefs(g issueBundle) []string {
	refs := make([]string, 0, len(g.Issues))
	for _, issue := range g.Issues {
		refs = append(refs, issueDisplayRef(issue))
	}
	return refs
}

// formatIssueBundlesNote renders the same-file bundles among the offered
// issues and logs each bundle decision (which issues, which shared file) so
// the grouping is visible in the lane log. Empty when bundling is disabled
// (governor.bundle_same_file_issues: false) or no two issues share a file.
func (s *Scheduler) formatIssueBundlesNote(issues []github.Issue) string {
	if s == nil || s.cfg == nil || !s.cfg.Governor.BundleSameFileIssuesEnabled() {
		return ""
	}
	bundles := bundleSameFileIssues(issues)
	if len(bundles) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nSame-file bundles (each bundle is ONE work package: open ONE PR that fixes every issue in it, with a separate `Closes #<n>` line for each, instead of one PR per issue that would serialize on the shared file):\n")
	for _, g := range bundles {
		refs := bundleIssueRefs(g)
		b.WriteString(fmt.Sprintf("  bundle: %s - shared file %s\n", strings.Join(refs, " "), g.File))
		if s.logger != nil {
			s.logger.Info("dispatch bundle: same-file issues grouped into one work package",
				"repo", g.Repo,
				"file", g.File,
				"issues", strings.Join(refs, ","),
				"reason", "shared predicted primary file")
		}
	}
	return b.String()
}
