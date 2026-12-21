package dashboard

import "github.com/hivecommons/hive/pkg/github"

// prMergeGateReasonFor: stub for the test-only commit; the fix replaces
// this file (hivecommons/hive#25791).
func prMergeGateReasonFor(org string) func(pr github.PullRequest) string {
	return func(github.PullRequest) string { return "" }
}
