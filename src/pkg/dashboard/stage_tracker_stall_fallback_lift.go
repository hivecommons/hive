package dashboard

import (
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func stallFallbackLiftCandidate(it StageTrackerItem, rec stagelabels.Record) bool { return false }

func adjudicatorClearedHead(reviews []ghpkg.AdjudicationReview, appLogin, head string, since time.Time) bool {
	return false
}

func needsHumanRelabeledSince(events []ghpkg.IssueEvent, since time.Time) bool { return false }
