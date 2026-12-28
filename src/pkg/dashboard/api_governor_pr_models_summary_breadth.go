package dashboard

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Who and where behind each verdict row (hivecommons/hive#24043).
//
// Most rows on a small hive rest on one or two contributors, and first pass
// and merge rate depend on the repo as much as on the model. The verdict
// summary therefore reads three more facts from the same PRs its rows count:
//
//   - Concentration: how many contributors produced the row, and the largest
//     one's share. A concentrated row says so in its reason and is never
//     listed as Good, because its interval mostly measures one person's
//     habits and choice of work.
//   - A per-repo baseline: each row is compared with the pool of the repos
//     it worked in, weighted by its own share of PRs in each, so a model used
//     mostly in a strict repo is not judged against a pool dominated by
//     lenient ones.
//   - A within-contributor comparison: for every contributor who used more
//     than one model, their models side by side. It is the only comparison
//     that holds the person fixed.
//
// Usernames are never returned: contributors are numbered within a
// response, busiest first.

// prModelSummaryBaselineRepo and prModelSummaryBaselinePooled name the
// baseline a summary compared its rows with.
const (
	prModelSummaryBaselineRepo   = "repo"
	prModelSummaryBaselinePooled = "pooled"
)

// prModelSummaryRowFacts is one summary row's repo and contributor mix.
type prModelSummaryRowFacts struct {
	// repos holds the row's merged, first-pass and closed-unmerged PRs per
	// repo (the PR factors of the verdict).
	repos map[string]*prModelSummaryCounts
	// contributors counts the row's PRs per contributor.
	contributors map[string]int
	prs          int
}

// prModelSummaryFacts is what the verdict summary reads from the PRs and runs
// behind a PRs-by-model response.
type prModelSummaryFacts struct {
	// rows is keyed by prModelSummaryRowKey(canonical model): one per
	// model row of the summary (#24297).
	rows map[string]*prModelSummaryRowFacts
	// repos pools every attributed row's PR factors per repo.
	repos map[string]*prModelSummaryCounts
	// byContributor holds each contributor's PR factors per canonical model,
	// and contributorPRs their PR count.
	byContributor  map[string]map[string]*prModelSummaryCounts
	contributorPRs map[string]int
}

func prModelSummaryRowKey(model string) string {
	return model
}

// prModelSummaryContributorsByPR maps each PR a verified contributor run
// produced to that run's username (the latest run wins, like runConfigsByPR).
func prModelSummaryContributorsByPR(runs []TaskRunRecord) map[string]string {
	out := map[string]string{}
	seen := map[string]string{}
	for _, rec := range runs {
		user := strings.ToLower(strings.TrimSpace(rec.Username))
		if !rec.PRVerified || user == "" {
			continue
		}
		repo, number := parsePRURL(rec.PRURL)
		if repo == "" || number == 0 {
			continue
		}
		key := effectivePRKey(repo, number)
		if ts, ok := seen[key]; ok && ts > rec.TS {
			continue
		}
		seen[key] = rec.TS
		out[key] = user
	}
	return out
}

// collectPRModelSummaryFacts walks the PRs with the same window cutoff,
// attribution filter and model key as
// aggregateGovernorPRModels and the canonical model the summary rows are
// keyed on (#24297), so every fact belongs to the row that counted the PR;
// every placeholder model belongs to the one "model not recorded" line. A PR's contributor is the username of the verified run
// that produced it, else the PR author.
func collectPRModelSummaryFacts(prs []ghpkg.PullRequest, runs []TaskRunRecord, window string, now time.Time) *prModelSummaryFacts {
	f := &prModelSummaryFacts{
		rows:           map[string]*prModelSummaryRowFacts{},
		repos:          map[string]*prModelSummaryCounts{},
		byContributor:  map[string]map[string]*prModelSummaryCounts{},
		contributorPRs: map[string]int{},
	}
	cutoff := governorPRModelsCutoff(window, now)
	users := prModelSummaryContributorsByPR(runs)
	count := func(m map[string]*prModelSummaryCounts, key, outcome string, firstPass bool) {
		c := m[key]
		if c == nil {
			c = &prModelSummaryCounts{}
			m[key] = c
		}
		switch outcome {
		case "merged":
			c.merged++
			if firstPass {
				c.firstPass++
			}
		case "closed_unmerged":
			c.closed++
		}
	}
	for _, pr := range prs {
		if !pr.HiveAttributed || (!cutoff.IsZero() && pr.CreatedAt.Before(cutoff)) {
			continue
		}
		model := modelfamily.Canonical(pr.HiveModel)
		key := prModelSummaryRowKeyFor(model)
		row := f.rows[key]
		if row == nil {
			row = &prModelSummaryRowFacts{repos: map[string]*prModelSummaryCounts{}, contributors: map[string]int{}}
			f.rows[key] = row
		}
		repo := strings.ToLower(strings.TrimSpace(effectivePRRepo(pr)))
		outcome := governorPRModelOutcome(pr)
		row.prs++
		count(row.repos, repo, outcome, pr.Rework.FirstPass)
		placeholder := prModelSummaryPlaceholder(model)
		if !placeholder {
			count(f.repos, repo, outcome, pr.Rework.FirstPass)
		}
		user := users[effectivePRKey(effectivePRRepo(pr), pr.Number)]
		if user == "" {
			user = strings.ToLower(strings.TrimSpace(pr.Author))
		}
		if user == "" {
			continue
		}
		row.contributors[user]++
		if placeholder {
			continue
		}
		f.contributorPRs[user]++
		models := f.byContributor[user]
		if models == nil {
			models = map[string]*prModelSummaryCounts{}
			f.byContributor[user] = models
		}
		count(models, model, outcome, pr.Rework.FirstPass)
	}
	return f
}

// concentration is the row's distinct contributors, the largest one's share
// of its PRs, and whether that share is above threshold (one contributor is
// always concentrated).
func (r *prModelSummaryRowFacts) concentration(threshold float64) (contributors int, top float64, concentrated bool) {
	if r == nil || r.prs == 0 || len(r.contributors) == 0 {
		return 0, 0, false
	}
	contributors = len(r.contributors)
	top = topShare(r.contributors, r.prs)
	return contributors, top, contributors == 1 || top > threshold
}

// rowBaseline is what the row is compared with under the per-repo baseline:
// others is the other models' counts in the repos the row worked in, and whole
// the same with the row's own PRs and runs (own) included, which sets the
// sample size Good is judged at. A repo where the other models merged too few
// PRs keeps its whole pool (withoutRow), so it neither helps nor hurts the
// row. The run factors stay pooled across the hive. ok is false when the row
// has no PR in a repo the pool has decided PRs for; both are then hive-wide.
func (f *prModelSummaryFacts) rowBaseline(key string, own, pool prModelSummaryCounts) (others, whole prModelSummaryCounts, ok bool) {
	others = pool.withoutRow(own)
	if f == nil || f.rows[key] == nil {
		return others, pool, false
	}
	row := f.rows[key].repos
	theirs := map[string]*prModelSummaryCounts{}
	for repo, rc := range row {
		rp := f.repos[repo]
		if rp == nil {
			continue
		}
		// The "model not recorded" line is not in the pool.
		if !prModelSummaryPlaceholder(key) {
			left := rp.withoutRow(*rc)
			rp = &left
		}
		theirs[repo] = rp
	}
	repoOthers, okOthers := prModelSummaryRepoMix(row, theirs, others)
	repoWhole, okWhole := prModelSummaryRepoMix(row, f.repos, pool)
	if !okOthers || !okWhole {
		return others, pool, false
	}
	return repoOthers, repoWhole, true
}

// prModelSummaryRepoMix is pool with its merge rate and first-pass rate taken
// from repos and re-weighted by the row's own share of decided and merged PRs
// in each repo (indirect standardization). The sample size is the decided PRs
// of repos where the row worked, so a baseline resting on one small repo stays
// as wide as that repo's evidence.
func prModelSummaryRepoMix(row, repos map[string]*prModelSummaryCounts, pool prModelSummaryCounts) (prModelSummaryCounts, bool) {
	var decidedW, mergedW, expMerge, expFirstPass float64
	repoDecided := 0
	for repo, rc := range row {
		rp := repos[repo]
		if rp == nil || rp.merged+rp.closed == 0 {
			continue
		}
		repoDecided += rp.merged + rp.closed
		if d := rc.merged + rc.closed; d > 0 {
			expMerge += float64(d) * float64(rp.merged) / float64(rp.merged+rp.closed)
			decidedW += float64(d)
		}
		if rc.merged > 0 && rp.merged > 0 {
			expFirstPass += float64(rc.merged) * float64(rp.firstPass) / float64(rp.merged)
			mergedW += float64(rc.merged)
		}
	}
	if decidedW == 0 || mergedW == 0 || repoDecided == 0 {
		return pool, false
	}
	out := pool
	out.merged = int(math.Round(expMerge / decidedW * float64(repoDecided)))
	out.closed = repoDecided - out.merged
	out.firstPass = int(math.Round(expFirstPass / mergedW * float64(out.merged)))
	if out.merged == 0 {
		return pool, false
	}
	return out, true
}

// prModelSummaryConcentrationNote is the reason's opening clause for a
// concentrated row.
func prModelSummaryConcentrationNote(contributors int, top float64, demoted bool) string {
	note := "1 contributor: this mostly measures that contributor"
	if contributors > 1 {
		note = fmt.Sprintf("%s of its PRs from 1 of %d contributors: this mostly measures that contributor", prModelSummaryPct(top), contributors)
	}
	if demoted {
		note += ", so it is not listed as Good"
	}
	return note
}

// governorPRModelContributorComparison is one contributor's models side by
// side (#24043): the comparison that holds the person fixed.
type governorPRModelContributorComparison struct {
	// Contributor is a label numbered within the response ("contributor 1"
	// is the busiest); usernames are never returned.
	Contributor string                            `json:"contributor"`
	PRs         int                               `json:"prs"`
	Models      []governorPRModelContributorModel `json:"models"`
}

// governorPRModelContributorModel is one model in a contributor's comparison:
// its PR factors only, since runs are not split by contributor here.
type governorPRModelContributorModel struct {
	Model         string   `json:"model"`
	MergedPRs     int      `json:"merged_prs"`
	DecidedPRs    int      `json:"decided_prs"`
	MergeRate     *float64 `json:"merge_rate,omitempty"`
	FirstPassRate *float64 `json:"first_pass_rate,omitempty"`
	// ScoreInterval is the first-pass x merge-rate interval at the 95%
	// Wilson bounds, omitted without a merged PR.
	ScoreInterval []float64 `json:"score_interval,omitempty"`
}

// contributorComparison lists every contributor who used more than one
// attributed model in the window, busiest first, each with their models by
// the low end of the interval, best first.
func (f *prModelSummaryFacts) contributorComparison() []governorPRModelContributorComparison {
	if f == nil {
		return nil
	}
	var users []string
	for user, models := range f.byContributor {
		if len(models) > 1 {
			users = append(users, user)
		}
	}
	sort.Slice(users, func(i, j int) bool {
		if f.contributorPRs[users[i]] != f.contributorPRs[users[j]] {
			return f.contributorPRs[users[i]] > f.contributorPRs[users[j]]
		}
		return users[i] < users[j]
	})
	out := make([]governorPRModelContributorComparison, 0, len(users))
	for i, user := range users {
		cmp := governorPRModelContributorComparison{Contributor: fmt.Sprintf("contributor %d", i+1), PRs: f.contributorPRs[user]}
		lows := map[string]float64{}
		for model, c := range f.byContributor[user] {
			m := governorPRModelContributorModel{Model: model, MergedPRs: c.merged, DecidedPRs: c.merged + c.closed}
			if m.DecidedPRs > 0 {
				v := float64(c.merged) / float64(m.DecidedPRs)
				m.MergeRate = &v
			}
			if c.merged > 0 {
				v := float64(c.firstPass) / float64(c.merged)
				m.FirstPassRate = &v
			}
			if low, high, ok := c.firstPassInterval(); ok {
				m.ScoreInterval = []float64{low, high}
				lows[model] = low
			}
			cmp.Models = append(cmp.Models, m)
		}
		sort.Slice(cmp.Models, func(a, b int) bool {
			la, lb := lows[cmp.Models[a].Model], lows[cmp.Models[b].Model]
			if la != lb {
				return la > lb
			}
			if cmp.Models[a].MergedPRs != cmp.Models[b].MergedPRs {
				return cmp.Models[a].MergedPRs > cmp.Models[b].MergedPRs
			}
			return cmp.Models[a].Model < cmp.Models[b].Model
		})
		out = append(out, cmp)
	}
	return out
}
