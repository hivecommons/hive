package dashboard

import (
	"slices"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// PR quality and timing columns for Most effective models and the governor's
// PRs-by-model view (hivecommons/hive#22347). Every rate here excludes PRs
// whose measurement is unknown from its denominator and reports the sample
// it rests on, so "no data" never reads as 0% or as a pass.

// governorPRModelQuality is a bucket's first-push CI, maintainer-edit and
// 14-day revert figures. First-push CI counts every PR whose first head
// commit has a CI verdict; maintainer edits count decided (merged or closed)
// PRs whose commit authorship could be read; the revert rate counts merged
// PRs at least 14 days old (#22348).
type governorPRModelQuality struct {
	FirstPushCISamples    int     `json:"first_push_ci_samples"`
	FirstPushCIPassed     int     `json:"first_push_ci_passed"`
	FirstPushCIPassRate   float64 `json:"first_push_ci_pass_rate"`
	MaintainerEditSamples int     `json:"maintainer_edit_samples"`
	MaintainerEditedPRs   int     `json:"maintainer_edited_prs"`
	MaintainerEditRate    float64 `json:"maintainer_edit_rate"`
	// HiveFixerSamples / HiveFixerPRs / HiveFixerShare track decided PRs
	// where the hive's own fixer agent pushed fix commits (#24046).
	HiveFixerSamples int     `json:"hive_fixer_samples"`
	HiveFixerPRs     int     `json:"hive_fixer_prs"`
	HiveFixerShare   float64 `json:"hive_fixer_share"`
	// RevertEligible14d is how many merged PRs were at least 14 days old at
	// now, the denominator behind RevertRate14d; Reverted14d is how many of
	// them were reverted within 14 days of their merge (#22348).
	RevertEligible14d int     `json:"revert_eligible_14d"`
	Reverted14d       int     `json:"reverted_14d"`
	RevertRate14d     float64 `json:"revert_rate_14d"`
}

type prQualityAccumulator struct {
	firstPushSamples, firstPushPassed int
	maintainerSamples, maintainerEdit int
	hiveFixerSamples, hiveFixerPRs    int
	revertEligible, reverted          int
}

func (a *prQualityAccumulator) add(outcome string, r ghpkg.PRReworkStats) {
	if r.FirstPushCIPassed != nil {
		a.firstPushSamples++
		if *r.FirstPushCIPassed {
			a.firstPushPassed++
		}
	}
	if outcome != "open" && r.MaintainerCommitsKnown {
		a.maintainerSamples++
		if r.MaintainerCommits > 0 {
			a.maintainerEdit++
		}
	}
	if outcome != "open" && r.HiveFixerCommitsKnown {
		a.hiveFixerSamples++
		if r.HiveFixerCommits > 0 || slices.Contains(r.FixCommitAuthors, ghpkg.FixCommitAuthorHiveFixer) {
			a.hiveFixerPRs++
		}
	}
}

// addRevert counts one merged PR against the 14-day revert rate (#22348):
// eligible when its merge is at least 14 days old (a younger PR's revert
// window has not closed, so it stays out of the denominator rather than read
// as clean), reverted when a revert merged within 14 days of the merge.
func (a *prQualityAccumulator) addRevert(pr ghpkg.PullRequest, revertAt time.Time, now time.Time) {
	if pr.MergedAt.IsZero() || now.Sub(pr.MergedAt) < effectiveModelsRevertWindow {
		return
	}
	a.revertEligible++
	if !revertAt.IsZero() && !revertAt.Before(pr.MergedAt) && revertAt.Sub(pr.MergedAt) <= effectiveModelsRevertWindow {
		a.reverted++
	}
}

func (a prQualityAccumulator) finish() governorPRModelQuality {
	out := governorPRModelQuality{
		FirstPushCISamples:    a.firstPushSamples,
		FirstPushCIPassed:     a.firstPushPassed,
		MaintainerEditSamples: a.maintainerSamples,
		MaintainerEditedPRs:   a.maintainerEdit,
		HiveFixerSamples:      a.hiveFixerSamples,
		HiveFixerPRs:          a.hiveFixerPRs,
		RevertEligible14d:     a.revertEligible,
		Reverted14d:           a.reverted,
	}
	if a.firstPushSamples > 0 {
		out.FirstPushCIPassRate = float64(a.firstPushPassed) / float64(a.firstPushSamples)
	}
	if a.maintainerSamples > 0 {
		out.MaintainerEditRate = float64(a.maintainerEdit) / float64(a.maintainerSamples)
	}
	if a.hiveFixerSamples > 0 {
		out.HiveFixerShare = float64(a.hiveFixerPRs) / float64(a.hiveFixerSamples)
	}
	if a.revertEligible > 0 {
		out.RevertRate14d = float64(a.reverted) / float64(a.revertEligible)
	}
	return out
}

// effectiveModelQualityColumns are the quality and timing columns shared by
// an effective-models row and the governor's effectiveness block, so both
// endpoints serialize the same values under the same names.
//
// ClosedUnmergedRate is closed-unmerged over decided (merged + closed) PRs;
// open PRs are not in the denominator. ClosedUnmergedReasons is the bucket's
// existing split (#18719), copied, not recomputed. MedianClaimToPRMinutes is
// the median time from a verified-PR run's claim (run TS minus DurationS) to
// its PR's creation; MedianPRToMergeMinutes is the existing median time to
// merge of merged PRs. A median with zero samples is 0 and means "unknown".
type effectiveModelQualityColumns struct {
	governorPRModelQuality
	ClosedUnmerged          int                         `json:"closed_unmerged"`
	ClosedUnmergedRate      float64                     `json:"closed_unmerged_rate"`
	ClosedUnmergedReasons   governorPRModelCloseReasons `json:"closed_unmerged_reasons"`
	ClaimToPRSamples        int                         `json:"claim_to_pr_samples"`
	MedianClaimToPRMinutes  int                         `json:"median_claim_to_pr_minutes"`
	PRToMergeSamples        int                         `json:"pr_to_merge_samples"`
	MedianPRToMergeMinutes  int                         `json:"median_pr_to_merge_minutes"`
	ReviewerPauseDelayedPRs int                         `json:"reviewer_pause_delayed_prs,omitempty"`
}

// setBucketQuality copies a PR bucket's quality and timing figures.
func (q *effectiveModelQualityColumns) setBucketQuality(b governorPRModelBucket) {
	q.governorPRModelQuality = b.Quality
	q.ClosedUnmerged = b.ClosedUnmerged
	q.ClosedUnmergedReasons = b.ClosedUnmergedReasons
	if decided := b.Merged + b.ClosedUnmerged; decided > 0 {
		q.ClosedUnmergedRate = float64(b.ClosedUnmerged) / float64(decided)
	}
	q.PRToMergeSamples = b.Rework.TimeToMergeSamples
	q.MedianPRToMergeMinutes = b.Rework.MedianTimeToMergeMin
	q.ReviewerPauseDelayedPRs = b.Rework.ReviewerPauseDelayedPRs
}

// setClaimToPR copies the run log's claim-to-PR figures.
func (q *effectiveModelQualityColumns) setClaimToPR(minutes []int) {
	q.ClaimToPRSamples = len(minutes)
	q.MedianClaimToPRMinutes = medianInt(minutes)
}

// runClaimTime is when a run claimed its task: the record's TS (written at
// the end of the run) minus its duration. ok is false when either is missing.
func runClaimTime(rec TaskRunRecord) (time.Time, bool) {
	if rec.DurationS <= 0 {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339, strings.TrimSpace(rec.TS))
	if err != nil {
		return time.Time{}, false
	}
	return ts.Add(-time.Duration(rec.DurationS * float64(time.Second))), true
}

// addEffectiveClaimToPR records, per run-stats key, the minutes from each
// verified-PR run's claim to the creation of the PR it opened. PRs are
// matched by URL against prs; a run whose PR is not listed, whose claim time
// is unknown, or whose PR predates the claim (a reworked existing PR) adds
// nothing. Environment failures are skipped as in the run counts.
func addEffectiveClaimToPR(runStats map[string]*effectiveRunStats, runs []TaskRunRecord, prs []ghpkg.PullRequest, key func(TaskRunRecord, string) string) {
	if len(runStats) == 0 || len(prs) == 0 {
		return
	}
	created := make(map[string]time.Time, len(prs))
	for _, pr := range prs {
		if pr.CreatedAt.IsZero() {
			continue
		}
		created[effectivePRKey(effectivePRRepo(pr), pr.Number)] = pr.CreatedAt
	}
	for _, rec := range runs {
		if !rec.PRVerified || taskRunEnvironmentFailure(rec) {
			continue
		}
		st := runStats[key(rec, modelfamily.Canonical(rec.Model))]
		if st == nil {
			continue
		}
		repo, number := parsePRURL(rec.PRURL)
		at, ok := created[effectivePRKey(repo, number)]
		if repo == "" || !ok {
			continue
		}
		claim, ok := runClaimTime(rec)
		if !ok || at.Before(claim) {
			continue
		}
		st.claimToPRMinutes = append(st.claimToPRMinutes, int(at.Sub(claim).Minutes()))
	}
}
