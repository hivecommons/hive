package main

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/tokens"
)

// markConfiguredReposStale flags every configured repo the result does not
// already cover as stale, with a zero count entry so the repo still appears.
func markConfiguredReposStale(actionable *github.ActionableResult, repos []string) {
	if actionable == nil {
		return
	}
	if actionable.TotalByRepo == nil {
		actionable.TotalByRepo = map[string]github.RepoCounts{}
	}
	for _, repo := range repos {
		if _, ok := actionable.TotalByRepo[repo]; !ok {
			actionable.TotalByRepo[repo] = github.RepoCounts{}
		}
	}
	actionable.MarkAllStale()
}

func tokensForBackend(summary *tokens.AggregateSummary, backend string) int64 {
	if summary == nil {
		return 0
	}
	var total int64
	for _, sess := range summary.Sessions {
		if strings.EqualFold(sess.Backend, backend) {
			total += sess.TotalTokens
		}
	}
	return total
}
