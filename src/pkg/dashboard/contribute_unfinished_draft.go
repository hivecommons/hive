package dashboard

import (
	"time"

	gh "github.com/google/go-github/v72/github"
)

// unfinishedDraftFacts is what the hub reads from GitHub about the draft
// pull request that covers an issue (hivecommons/hive#26549).
type unfinishedDraftFacts struct {
	Open      bool
	Draft     bool
	HeadRepo  string
	BaseRepo  string
	HeadRef   string
	Body      string
	Labels    []string
	URL       string
	UpdatedAt time.Time
}

// isUnfinishedTaskDraft is a stub: the real rule is added with the fix.
func isUnfinishedTaskDraft(repoFull string, f unfinishedDraftFacts) bool {
	return false
}

// unfinishedDraftFactsFromPR is a stub: the real conversion is added with the fix.
func unfinishedDraftFactsFromPR(pr *gh.PullRequest) unfinishedDraftFacts {
	return unfinishedDraftFacts{}
}
