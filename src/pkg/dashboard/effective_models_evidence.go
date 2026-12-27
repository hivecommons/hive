package dashboard

import (
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Evidence breadth, task difficulty, the difficulty-adjusted score and
// confidence tiers for the effective-models rows (hivecommons/hive#22314).
// applyEffectiveModelsEvidence runs after the raw rows are built, so the raw
// score, its sort and every existing field stay exactly as they were.

const (
	effectiveModelsSortRaw      = "raw"
	effectiveModelsSortAdjusted = "adjusted"

	// effectiveModelsConcentrationDefault: a row is concentrated when one
	// contributor or one run configuration produced more than this share of
	// its evidence.
	effectiveModelsConcentrationDefault = 0.8
	effectiveModelsConcentrationEnv     = "HIVE_EFFECTIVE_MODELS_CONCENTRATION"

	// The adjusted score multiplies the raw score by how much harder the
	// row's task mix was than the population's, clamped to this range so a
	// handful of PRs in one bucket cannot swing a row wildly.
	effectiveModelsAdjustMinFactor = 0.5
	effectiveModelsAdjustMaxFactor = 2.0
)

func normalizeEffectiveModelsSort(order string) string {
	switch strings.ToLower(strings.TrimSpace(order)) {
	case effectiveModelsSortAdjusted:
		return effectiveModelsSortAdjusted
	case effectiveModelsSortIssueQualityAdjusted:
		return effectiveModelsSortIssueQualityAdjusted
	default:
		return effectiveModelsSortRaw
	}
}

// effectiveModelsConcentration is the share above which a row is flagged as
// resting on one setup: HIVE_EFFECTIVE_MODELS_CONCENTRATION when it parses to
// (0.5, 1], else 0.8.
func effectiveModelsConcentration() float64 {
	if v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(effectiveModelsConcentrationEnv)), 64); err == nil && v > 0.5 && v <= 1 {
		return v
	}
	return effectiveModelsConcentrationDefault
}

// effectiveModelEvidence is one row's per-PR and per-run detail.
type effectiveModelEvidence struct {
	repos map[string]bool
	// Run-log identities (non-environment runs only, like RunCount).
	runContributors map[string]int
	runConfigs      map[string]int
	runs            int
	// PR identities, used when the row has no runs (hive-agent rows).
	prAuthors map[string]int
	prConfigs map[string]int
	prs       int
	// Merged PRs and first-pass merges per difficulty bucket.
	mix          effectiveDifficultyMix
	firstPassMix effectiveDifficultyMix
	merged       map[string]int
	firstPass    map[string]int
	// Merged PRs and first-pass merges per issue-specification grade (#24046).
	issueMix          effectiveIssueQualityMix
	issueFirstPassMix effectiveIssueQualityMix
	issueMerged       map[string]int
	issueFirstPass    map[string]int
	// Distinct harness versions, reviewer models, and hive versions (#24046).
	harnessVersions map[string]bool
	reviewerModels  map[string]bool
	hiveVersions    map[string]bool
}

func newEffectiveModelEvidence() *effectiveModelEvidence {
	return &effectiveModelEvidence{
		repos:           map[string]bool{},
		runContributors: map[string]int{},
		runConfigs:      map[string]int{},
		prAuthors:       map[string]int{},
		prConfigs:       map[string]int{},
		merged:          map[string]int{},
		firstPass:       map[string]int{},
		issueMerged:     map[string]int{},
		issueFirstPass:  map[string]int{},
		harnessVersions: map[string]bool{},
		reviewerModels:  map[string]bool{},
		hiveVersions:    map[string]bool{},
	}
}

// collectEffectiveModelEvidence walks the same PRs (window cutoff, attributed
// only, canonical model key) aggregateGovernorPRModels counts and the same runs
// aggregateEffectiveRunStats counts, keyed by canonical model.
func collectEffectiveModelEvidence(prs []ghpkg.PullRequest, runs []TaskRunRecord, window, filter string, now time.Time) map[string]*effectiveModelEvidence {
	out := map[string]*effectiveModelEvidence{}
	get := func(model string) *effectiveModelEvidence {
		ev := out[model]
		if ev == nil {
			ev = newEffectiveModelEvidence()
			out[model] = ev
		}
		return ev
	}
	cutoff := governorPRModelsCutoff(window, now)
	byPR := runConfigsByPR(runs)
	for _, pr := range prs {
		if !pr.HiveAttributed || (!cutoff.IsZero() && pr.CreatedAt.Before(cutoff)) {
			continue
		}
		ev := get(modelfamily.Canonical(pr.HiveModel))
		if repo := strings.ToLower(strings.TrimSpace(effectivePRRepo(pr))); repo != "" {
			ev.repos[repo] = true
		}
		ev.prs++
		if author := strings.ToLower(strings.TrimSpace(pr.Author)); author != "" {
			ev.prAuthors[author]++
		}
		ev.prConfigs[prRunConfig(pr, byPR).ID]++
		if hv := formatHarnessVersionTag(prHarnessName(pr), pr.HiveToolVersion); hv != "" {
			ev.harnessVersions[hv] = true
		}
		if rm := strings.TrimSpace(pr.ReviewModel); rm != "" {
			ev.reviewerModels[modelfamily.Canonical(rm)] = true
		}
		if v := strings.TrimSpace(pr.HiveVersion); v != "" {
			ev.hiveVersions[v] = true
		}
		if v := strings.TrimSpace(pr.ReviewHiveVersion); v != "" {
			ev.hiveVersions[v] = true
		}
		if governorPRModelOutcome(pr) != "merged" {
			continue
		}
		firstPass := reworkEffectiveFirstPass(pr.Rework)
		bucket := prDifficultyBucket(pr)
		ev.mix.add(bucket)
		ev.merged[bucket]++
		if firstPass {
			ev.firstPass[bucket]++
			ev.firstPassMix.add(bucket)
		}
		iq := prIssueQualityBucket(pr)
		ev.issueMix.add(iq)
		ev.issueMerged[iq]++
		if firstPass {
			ev.issueFirstPass[iq]++
			ev.issueFirstPassMix.add(iq)
		}
	}
	if normalizeEffectiveModelsFilter(filter) == effectiveModelsFilterHive {
		return out
	}
	for _, rec := range runs {
		// Evidence breadth is about primary runs; rework records (#24302)
		// are counted only as rework.
		if taskRunEnvironmentFailure(rec) || isFixTaskRun(rec) {
			continue
		}
		ev := get(modelfamily.Canonical(rec.Model))
		ev.runs++
		if hv := formatHarnessVersionTag(runHarnessName(rec), rec.HarnessVersion); hv != "" {
			ev.harnessVersions[hv] = true
		}
		if v := strings.TrimSpace(rec.HiveVersion); v != "" {
			ev.hiveVersions[v] = true
		}
		if repo := strings.ToLower(strings.TrimSpace(rec.Repo)); repo != "" {
			ev.repos[repo] = true
		}
		if user := strings.ToLower(strings.TrimSpace(rec.Username)); user != "" {
			ev.runContributors[user]++
		}
		ev.runConfigs[groupedRunConfig(rec.EffectiveRunConfig()).ID]++
	}
	return out
}

// topShare is the largest count's share of total; 0 when total is 0.
func topShare(counts map[string]int, total int) float64 {
	if total <= 0 {
		return 0
	}
	top := 0
	for _, n := range counts {
		top = max(top, n)
	}
	return float64(top) / float64(total)
}

// setBreadth fills the row's evidence-breadth fields. Contributors and
// configurations come from the run log when the row has runs, else from its
// PRs (authors and trailer configurations); repos count both.
func (row *contributeEffectiveModelRow) setBreadth(ev *effectiveModelEvidence, threshold float64) {
	if ev == nil {
		return
	}
	row.DistinctRepos = len(ev.repos)
	contributors, configs, total := ev.prAuthors, ev.prConfigs, ev.prs
	if ev.runs > 0 {
		contributors, configs, total = ev.runContributors, ev.runConfigs, ev.runs
	}
	row.DistinctContributors = len(contributors)
	row.DistinctConfigurations = len(configs)
	row.TopContributorShare = topShare(contributors, total)
	row.TopConfigurationShare = topShare(configs, total)
	row.Concentrated = total > 0 && (row.TopContributorShare > threshold || row.TopConfigurationShare > threshold)
	mix := ev.mix
	row.DifficultyMix = &mix
	iqMix := ev.issueMix
	row.IssueQualityMix = &iqMix
	firstPassMix, iqFirstPassMix := ev.firstPassMix, ev.issueFirstPassMix
	row.FirstPassByDifficulty, row.FirstPassByIssueQuality = &firstPassMix, &iqFirstPassMix
	row.HarnessVersions = sortedSetKeys(ev.harnessVersions)
	row.ReviewerModels = sortedSetKeys(ev.reviewerModels)
	row.HiveVersions = sortedSetKeys(ev.hiveVersions)
}

func sortedSetKeys(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// effectiveModelsBaseline is the population's first-pass rate per difficulty
// bucket and overall, pooled over every row's merged PRs of known difficulty.
type effectiveModelsBaseline struct {
	rate    map[string]float64
	overall float64
	ok      bool
}

func effectiveModelsBucketBaseline(
	evidence map[string]*effectiveModelEvidence,
	buckets []string,
	counts func(*effectiveModelEvidence) (merged, first map[string]int),
) effectiveModelsBaseline {
	merged, first := map[string]int{}, map[string]int{}
	totalMerged, totalFirst := 0, 0
	for _, ev := range evidence {
		m, f := counts(ev)
		for _, b := range buckets {
			merged[b] += m[b]
			first[b] += f[b]
			totalMerged += m[b]
			totalFirst += f[b]
		}
	}
	base := effectiveModelsBaseline{rate: map[string]float64{}}
	if totalMerged == 0 {
		return base
	}
	for _, b := range buckets {
		if merged[b] > 0 {
			base.rate[b] = float64(first[b]) / float64(merged[b])
		}
	}
	base.overall = float64(totalFirst) / float64(totalMerged)
	base.ok = true
	return base
}

func effectiveModelsDifficultyBaseline(evidence map[string]*effectiveModelEvidence) effectiveModelsBaseline {
	return effectiveModelsBucketBaseline(evidence, effectiveDifficultyBuckets, func(ev *effectiveModelEvidence) (map[string]int, map[string]int) {
		return ev.merged, ev.firstPass
	})
}

// difficultyFactor is the indirect-standardization factor for one row: the
// population's overall first-pass rate over the rate the population would
// have reached on this row's mix of easy, medium and hard PRs. Above 1 the
// row's tasks were harder than average, below 1 easier. ok is false (factor
// 1) when the row has no merged PR of known difficulty or the expected rate
// is 0.
func (base effectiveModelsBaseline) difficultyFactor(ev *effectiveModelEvidence) (float64, bool) {
	if !base.ok || ev == nil || base.overall <= 0 {
		return 1, false
	}
	n, expected := 0, 0.0
	for _, b := range effectiveDifficultyBuckets {
		n += ev.merged[b]
		expected += float64(ev.merged[b]) * base.rate[b]
	}
	if n == 0 || expected <= 0 {
		return 1, false
	}
	f := base.overall / (expected / float64(n))
	return math.Max(effectiveModelsAdjustMinFactor, math.Min(effectiveModelsAdjustMaxFactor, f)), true
}

// effectiveModelScoreInterval is the range the raw score could take with
// every rate at its other Wilson bound: the low end is the score itself
// (pessimistic bounds), the high end uses the upper bound of first pass and
// the lower bounds of the failure and nothing-to-ship rates.
func effectiveModelScoreInterval(row contributeEffectiveModelRow) (low, high float64) {
	low = effectiveModelScore(row)
	_, high, ok := wilsonInterval(row.FirstPassMerged, row.MergedPRs)
	if !ok {
		return low, low
	}
	if row.RunCount > 0 {
		failLow, _, _ := wilsonInterval(row.FailedRuns, row.RunCount)
		shipLow, _, _ := wilsonInterval(row.NothingToShipRuns, row.RunCount)
		high *= math.Max(0, 1-failLow) * math.Max(0, 1-shipLow)
	}
	return low, math.Max(low, high)
}

// applyEffectiveModelsEvidence fills breadth, difficulty mix and the adjusted
// score on every row, then orders Ranked by the chosen sort (raw keeps the
// existing order exactly), renumbers EffectivenessRank and assigns tiers.
func applyEffectiveModelsEvidence(resp *contributeEffectiveModelsResponse, evidence map[string]*effectiveModelEvidence, order string) {
	if resp == nil {
		return
	}
	order = normalizeEffectiveModelsSort(order)
	resp.Sort = order
	resp.ConcentrationThreshold = effectiveModelsConcentration()
	base := effectiveModelsDifficultyBaseline(evidence)
	iqBase := effectiveModelsIssueQualityBaseline(evidence)
	fill := func(rows []contributeEffectiveModelRow) {
		for i := range rows {
			row := &rows[i]
			ev := evidence[row.Model]
			row.setBreadth(ev, resp.ConcentrationThreshold)
			factor, ok := base.difficultyFactor(ev)
			row.DifficultyFactor = factor
			row.AdjustedFallback = !ok
			row.AdjustedScore = math.Min(1, row.Score*factor)
			iqFactor, iqOK := iqBase.issueQualityFactor(ev)
			row.IssueQualityFactor = iqFactor
			row.IssueQualityAdjustedFallback = !iqOK
			row.IssueQualityAdjustedScore = math.Min(1, row.Score*iqFactor)
		}
	}
	fill(resp.Ranked)
	fill(resp.Insufficient)
	switch order {
	case effectiveModelsSortAdjusted:
		sort.SliceStable(resp.Ranked, func(i, j int) bool {
			a, b := resp.Ranked[i], resp.Ranked[j]
			if a.Unattributed != b.Unattributed {
				return !a.Unattributed
			}
			if a.AdjustedScore != b.AdjustedScore {
				return a.AdjustedScore > b.AdjustedScore
			}
			return effectiveModelRowLess(a, b, true)
		})
	case effectiveModelsSortIssueQualityAdjusted:
		sort.SliceStable(resp.Ranked, func(i, j int) bool {
			a, b := resp.Ranked[i], resp.Ranked[j]
			if a.Unattributed != b.Unattributed {
				return !a.Unattributed
			}
			if a.IssueQualityAdjustedScore != b.IssueQualityAdjustedScore {
				return a.IssueQualityAdjustedScore > b.IssueQualityAdjustedScore
			}
			return effectiveModelRowLess(a, b, true)
		})
	}
	for i := range resp.Ranked {
		row := &resp.Ranked[i]
		row.EffectivenessRank = i + 1
		low, high := effectiveModelScoreInterval(*row)
		switch order {
		case effectiveModelsSortAdjusted:
			low, high = math.Min(1, low*row.DifficultyFactor), math.Min(1, high*row.DifficultyFactor)
		case effectiveModelsSortIssueQualityAdjusted:
			low, high = math.Min(1, low*row.IssueQualityFactor), math.Min(1, high*row.IssueQualityFactor)
		}
		row.ScoreInterval = []float64{low, high}
	}
	assignEffectiveModelTiers(resp.Ranked)
}

// assignEffectiveModelTiers groups ranked rows (already in rank order) whose
// score intervals overlap. Each tier is anchored on its first row, its
// leader: a row joins the tier while its interval's high end reaches the
// leader's low end, otherwise it starts the next tier. Comparing with the
// leader rather than the previous row keeps a long chain of slightly
// overlapping rows from collapsing into one tier.
func assignEffectiveModelTiers(rows []contributeEffectiveModelRow) {
	tier, leaderLow := 0, 0.0
	for i := range rows {
		low, high := rows[i].Score, rows[i].Score
		if len(rows[i].ScoreInterval) == 2 {
			low, high = rows[i].ScoreInterval[0], rows[i].ScoreInterval[1]
		}
		if tier == 0 || high < leaderLow {
			tier++
			leaderLow = low
		}
		rows[i].Tier = tier
	}
}
