package scheduler

import "github.com/hivecommons/hive/pkg/github"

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

func (s *Scheduler) withoutChurnedIssues(agentName string, issues []github.Issue) []github.Issue {
	return issues
}
