package dashboard

import (
	"math"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Issue-quality buckets and indirect-standardization adjustment for the
// effective-models rows (hivecommons/hive#24046). Mirrors the difficulty
// bucket design in effective_models_difficulty.go.

const effectiveModelsSortIssueQualityAdjusted = "issue_quality_adjusted"

var effectiveIssueQualityBuckets = []string{
	ghpkg.IssueSpecSpecified,
	ghpkg.IssueSpecPartial,
	ghpkg.IssueSpecBare,
}

// effectiveIssueQualityMix counts a row's merged PRs per issue-specification
// grade. The four counts sum to the row's merged PRs.
type effectiveIssueQualityMix struct {
	Specified int `json:"specified"`
	Partial   int `json:"partial"`
	Bare      int `json:"bare"`
	Unknown   int `json:"unknown"`
}

func (m *effectiveIssueQualityMix) add(grade string) {
	switch grade {
	case ghpkg.IssueSpecSpecified:
		m.Specified++
	case ghpkg.IssueSpecPartial:
		m.Partial++
	case ghpkg.IssueSpecBare:
		m.Bare++
	default:
		m.Unknown++
	}
}

func prIssueQualityBucket(pr ghpkg.PullRequest) string {
	if g := ghpkg.NormalizeIssueSpecification(pr.IssueQuality); g != "" {
		return g
	}
	return ghpkg.IssueSpecUnknown
}

// effectiveModelsIssueQualityBaseline pools every row's merged PRs of known
// issue-specification grade to compute per-grade and overall first-pass rates.
func effectiveModelsIssueQualityBaseline(evidence map[string]*effectiveModelEvidence) effectiveModelsBaseline {
	merged, first := map[string]int{}, map[string]int{}
	totalMerged, totalFirst := 0, 0
	for _, ev := range evidence {
		for _, b := range effectiveIssueQualityBuckets {
			merged[b] += ev.issueMerged[b]
			first[b] += ev.issueFirstPass[b]
			totalMerged += ev.issueMerged[b]
			totalFirst += ev.issueFirstPass[b]
		}
	}
	base := effectiveModelsBaseline{rate: map[string]float64{}}
	if totalMerged == 0 {
		return base
	}
	for _, b := range effectiveIssueQualityBuckets {
		if merged[b] > 0 {
			base.rate[b] = float64(first[b]) / float64(merged[b])
		}
	}
	base.overall = float64(totalFirst) / float64(totalMerged)
	base.ok = true
	return base
}

// issueQualityFactor is the indirect-standardization factor for one row's
// issue-specification mix: above 1 means the row took more bare/partial issues
// than average (harder baseline), below 1 means more specified issues.
func (base effectiveModelsBaseline) issueQualityFactor(ev *effectiveModelEvidence) (float64, bool) {
	if !base.ok || ev == nil || base.overall <= 0 {
		return 1, false
	}
	n, expected := 0, 0.0
	for _, b := range effectiveIssueQualityBuckets {
		n += ev.issueMerged[b]
		expected += float64(ev.issueMerged[b]) * base.rate[b]
	}
	if n == 0 || expected <= 0 {
		return 1, false
	}
	f := base.overall / (expected / float64(n))
	return math.Max(effectiveModelsAdjustMinFactor, math.Min(effectiveModelsAdjustMaxFactor, f)), true
}
