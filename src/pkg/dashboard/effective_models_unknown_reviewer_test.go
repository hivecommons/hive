package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// An outside review that named no model is recorded as "unknown"
// (hivecommons/hive#29378). That is not a reviewer model to rank PRs under.
func TestEnrichEffectiveModelPRsIgnoresUnknownReviewModel(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{{Repo: "org/repo", Number: 1}, {Repo: "org/repo", Number: 2}}
	artifact := &review.Artifact{Items: []review.Aggregate{
		{Repo: "org/repo", Number: 1, ReviewModel: "unknown"},
		{Repo: "org/repo", Number: 2, ReviewModel: "claude-sonnet-5.5"},
	}}
	got := enrichEffectiveModelPRs(prs, nil, artifact, nil, now)
	if got[0].ReviewModel != "" {
		t.Errorf("PR #1 review model = %q, want none", got[0].ReviewModel)
	}
	if got[1].ReviewModel != "claude-sonnet-5.5" {
		t.Errorf("PR #2 review model = %q, want claude-sonnet-5.5", got[1].ReviewModel)
	}
}
