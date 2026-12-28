package scheduler

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// SetIssueChurnLookup installs the claim ledger's churn history
// (github.ClaimLedger.Churn). nil, the default, withholds nothing.
func (s *Scheduler) SetIssueChurnLookup(fn func(repo string, number int) (github.IssueChurn, bool)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issueChurn = fn
}

// churnTriagedLabel is the label a maintainer adds once they have said what
// is left on a churning issue. Same text as the dashboard's churnTriagedMarker.
const churnTriagedLabel = "hive: churn-triaged"

// withoutChurnedIssues drops the issues the contributor queue withholds for
// issue_churn (#7995): 2 merged or 2 closed-unmerged PRs and no
// "hive: churn-triaged" label. The hive's own agents get the same rule (#25707),
// including its owner-direction exemption.
func (s *Scheduler) withoutChurnedIssues(agentName string, issues []github.Issue) []github.Issue {
	if s == nil || len(issues) == 0 {
		return issues
	}
	s.mu.RLock()
	lookup := s.issueChurn
	s.mu.RUnlock()
	if lookup == nil {
		return issues
	}
	kept := make([]github.Issue, 0, len(issues))
	for _, issue := range issues {
		churn, ok := lookup(issue.Repo, issue.Number)
		// A standing owner direction answers the churn question for every
		// pull request opened before it, as on the contributor queue
		// (hivecommons/hive#25980, #26608): only later ones count.
		if ok {
			churn = churn.Since(issue.UnparkDecisionAt)
			if s.cfg != nil && s.cfg.HubView().SimpleWorkflow() {
				churn = churn.WithoutPartialMerges(issue.Labels)
			}
		}
		if ok && churn.NeedsHumanTriage() && !hasLabelFold(issue.Labels, churnTriagedLabel) {
			if s.logger != nil {
				s.logger.Info("kick: issue withheld, churn needs maintainer triage",
					"agent", agentName, "repo", issue.Repo, "issue", issue.Number,
					"merged_prs", len(churn.Merged), "closed_prs", len(churn.ClosedUnmerged))
			}
			continue
		}
		kept = append(kept, issue)
	}
	return kept
}

func hasLabelFold(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}
