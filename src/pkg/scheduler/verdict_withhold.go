package scheduler

import (
	"github.com/hivecommons/hive/pkg/github"
)

// IssueVerdictGate is the one verdict's answer for one kick build
// (hivecommons/hive#28659, decisions.worker_verdict): whether the issue is
// left out of an implementing kick, and why. The gate itself logs what
// report mode compares.
type IssueVerdictGate func(issue github.Issue) (reason string, withhold bool)

// SetIssueVerdictGate installs the source of the one verdict's answer for
// the hive's implementing kicks: called once per kick build, it returns that
// build's gate (nil: nothing is withheld). nil, the default, withholds
// nothing, which is also what decisions.worker_verdict legacy answers.
func (s *Scheduler) SetIssueVerdictGate(fn func() IssueVerdictGate) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issueVerdict = fn
}

// withoutVerdictWithheldIssues drops, for an implementing kick (one that may
// open pull requests), the issues the one verdict hands to someone other
// than a contributor — a bound workflow's own agent profile, the closer — or
// to nobody, as the contributor lanes withhold them (worker_verdict). Kicks
// that do not implement are not the verdict's contributor and keep every
// issue.
func (s *Scheduler) withoutVerdictWithheldIssues(agentName string, issues []github.Issue) []github.Issue {
	if s == nil || len(issues) == 0 || agentName == "" || !s.kickWriteMode(agentName).CanCreatePRs() {
		return issues
	}
	s.mu.RLock()
	source := s.issueVerdict
	s.mu.RUnlock()
	if source == nil {
		return issues
	}
	gate := source()
	if gate == nil {
		return issues
	}
	kept := make([]github.Issue, 0, len(issues))
	for _, issue := range issues {
		if reason, withhold := gate(issue); withhold {
			if s.logger != nil {
				s.logger.Info("kick: issue withheld, the workflow's verdict does not hand it to a contributor",
					"agent", agentName, "repo", issue.Repo, "issue", issue.Number, "reason", reason)
			}
			continue
		}
		kept = append(kept, issue)
	}
	return kept
}
