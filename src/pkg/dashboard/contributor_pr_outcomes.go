package dashboard

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const (
	contributorPRSetupOutsideQueue = "outside the queue"
	contributorPRSetupInQueue      = "in queue"
)

// contributorPROutcomesResponse is the per-contributor PR outcome rollup
// served by GET /api/contribute/contributor-outcomes (#24054). It covers the
// same PR set and window as the PRs-by-model views and reuses
// prQualityAccumulator.addRevert and revertedPRKeys so 14-day revert numbers
// match the model rows.
type contributorPROutcomesResponse struct {
	Window              string                            `json:"window"`
	TotalPRs            int                               `json:"total_prs"`
	OutsideQueuePRs     int                               `json:"outside_queue_prs"`
	OutsideQueueShare   float64                           `json:"outside_queue_share"`
	Contributors        []contributorPROutcomeRow         `json:"contributors"`
	Coverage            contributeEffectiveModelsCoverage `json:"coverage"`
	EarliestPRCreatedAt string                            `json:"earliest_pr_created_at,omitempty"`
}

// contributorPROutcomeRow summarizes one contributor's PR outcomes over the
// requested window (#24054). Out-of-queue PRs are attributed to the PR author
// with setup "outside the queue" (and never to a model).
type contributorPROutcomeRow struct {
	Contributor       string   `json:"contributor"`
	PRs               int      `json:"prs"`
	Merged            int      `json:"merged"`
	ClosedUnmerged    int      `json:"closed_unmerged"`
	Open              int      `json:"open"`
	OutsideQueuePRs   int      `json:"outside_queue_prs"`
	OutsideQueueShare float64  `json:"outside_queue_share"`
	Setups            []string `json:"setups,omitempty"`
	RevertEligible14d int      `json:"revert_eligible_14d"`
	Reverted14d       int      `json:"reverted_14d"`
	RevertRate14d     float64  `json:"revert_rate_14d"`
}

func (s *Server) handleContributeContributorOutcomes(w http.ResponseWriter, r *http.Request) {
	window := normalizeGovernorPRModelsWindow(r.URL.Query().Get("window"))
	actionable := s.lastActionableForPRModels()
	prs, history := s.prModelsAttributedPRs(actionable)
	windowDur := governorPRModelsWindowDuration(window)
	runs, rotated, _ := readEffectiveModelRuns(s.effectiveModelTaskRunLogPath(), windowDur)
	now := time.Now()
	cov := effectiveModelsCoverage(windowDur, ghpkg.AttributedClosedPRLookback(), runs, rotated, now)
	applyAttributedPRHistoryCoverage(&cov, history, prs, windowDur, now)
	runs = clampRunsToPRHistory(runs, &cov, now)
	resp := aggregateContributorPROutcomes(prs, runs, window, now)
	resp.Coverage = cov
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func aggregateContributorPROutcomes(prs []ghpkg.PullRequest, runs []TaskRunRecord, window string, now time.Time) contributorPROutcomesResponse {
	window = normalizeGovernorPRModelsWindow(window)
	cutoff := governorPRModelsCutoff(window, now)
	reverted := revertedPRKeys(prs, effectiveModelsRevertWindow)

	runUserByPR := map[string]string{}
	runTSByPR := map[string]string{}
	for _, rec := range runs {
		if !rec.PRVerified {
			continue
		}
		user := strings.TrimSpace(rec.Username)
		if user == "" {
			continue
		}
		repo, number := parsePRURL(rec.PRURL)
		if repo == "" || number == 0 {
			continue
		}
		key := effectivePRKey(repo, number)
		if prevTS, ok := runTSByPR[key]; !ok || prevTS <= rec.TS {
			runTSByPR[key] = rec.TS
			runUserByPR[key] = user
		}
	}

	type contribState struct {
		row     contributorPROutcomeRow
		quality prQualityAccumulator
		inQueue bool
		outside bool
	}
	byContrib := map[string]*contribState{}
	resp := contributorPROutcomesResponse{
		Window:       window,
		Contributors: []contributorPROutcomeRow{},
	}

	for _, pr := range prs {
		if !pr.HiveAttributed && !pr.OutsideQueue {
			continue
		}
		if !cutoff.IsZero() && pr.CreatedAt.Before(cutoff) {
			continue
		}
		prKey := effectivePRKey(effectivePRRepo(pr), pr.Number)
		isOutside := pr.OutsideQueue && !pr.HiveAttributed
		login := ""
		if isOutside {
			login = strings.TrimSpace(pr.Author)
		} else if user, ok := runUserByPR[prKey]; ok && user != "" {
			login = user
		} else if !pr.AuthorNonHuman && !pr.AppAuthored {
			login = strings.TrimSpace(pr.Author)
		}
		if login == "" {
			continue
		}
		key := strings.ToLower(login)
		st := byContrib[key]
		if st == nil {
			st = &contribState{row: contributorPROutcomeRow{Contributor: login}}
			byContrib[key] = st
		}
		outcome := governorPRModelOutcome(pr)
		addOutcome(&st.row.PRs, &st.row.Merged, &st.row.ClosedUnmerged, &st.row.Open, outcome)
		if isOutside {
			st.row.OutsideQueuePRs++
			st.outside = true
			resp.OutsideQueuePRs++
		} else {
			st.inQueue = true
		}
		if outcome == "merged" {
			st.quality.addRevert(pr, reverted[prKey], now)
		}
		resp.TotalPRs++
		if !pr.CreatedAt.IsZero() {
			if ts := pr.CreatedAt.UTC().Format(time.RFC3339); resp.EarliestPRCreatedAt == "" || ts < resp.EarliestPRCreatedAt {
				resp.EarliestPRCreatedAt = ts
			}
		}
	}

	if resp.TotalPRs > 0 {
		resp.OutsideQueueShare = float64(resp.OutsideQueuePRs) / float64(resp.TotalPRs)
	}
	for _, st := range byContrib {
		if st.row.PRs > 0 {
			st.row.OutsideQueueShare = float64(st.row.OutsideQueuePRs) / float64(st.row.PRs)
		}
		if st.inQueue {
			st.row.Setups = append(st.row.Setups, contributorPRSetupInQueue)
		}
		if st.outside {
			st.row.Setups = append(st.row.Setups, contributorPRSetupOutsideQueue)
		}
		q := st.quality.finish()
		st.row.RevertEligible14d = q.RevertEligible14d
		st.row.Reverted14d = q.Reverted14d
		st.row.RevertRate14d = q.RevertRate14d
		resp.Contributors = append(resp.Contributors, st.row)
	}
	sort.Slice(resp.Contributors, func(i, j int) bool {
		if resp.Contributors[i].PRs != resp.Contributors[j].PRs {
			return resp.Contributors[i].PRs > resp.Contributors[j].PRs
		}
		if resp.Contributors[i].Merged != resp.Contributors[j].Merged {
			return resp.Contributors[i].Merged > resp.Contributors[j].Merged
		}
		return strings.ToLower(resp.Contributors[i].Contributor) < strings.ToLower(resp.Contributors[j].Contributor)
	})
	return resp
}
