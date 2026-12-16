package dashboard

import (
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
	"github.com/hivecommons/hive/pkg/review"
)

// reworkEffectiveFirstPass reports whether a merged PR counts as a first-pass
// merge for the author model (#24046): a PR whose fix commits came from the
// hive fixer never earns first-pass credit even if FirstPass was pre-set.
func reworkEffectiveFirstPass(r ghpkg.PRReworkStats) bool {
	return r.FirstPass && r.HiveFixerCommits == 0 && !slices.Contains(r.FixCommitAuthors, ghpkg.FixCommitAuthorHiveFixer)
}

type effectiveModelsQueryFilter struct {
	Harness        string `json:"harness,omitempty"`
	HarnessVersion string `json:"harness_version,omitempty"`
	ReviewerModel  string `json:"reviewer_model,omitempty"`
	HiveVersion    string `json:"hive_version,omitempty"`
	IssueQuality   string `json:"issue_quality,omitempty"`
}

func (f effectiveModelsQueryFilter) empty() bool {
	return f.Harness == "" && f.HarnessVersion == "" && f.ReviewerModel == "" && f.HiveVersion == "" && f.IssueQuality == ""
}

func parseEffectiveModelsQueryFilter(q url.Values) effectiveModelsQueryFilter {
	harness := strings.TrimSpace(q.Get("harness"))
	if harness == "" {
		harness = strings.TrimSpace(q.Get("harness_name"))
	}
	reviewerModel := strings.TrimSpace(q.Get("reviewer_model"))
	if reviewerModel == "" {
		reviewerModel = strings.TrimSpace(q.Get("review_model"))
	}
	return effectiveModelsQueryFilter{
		Harness:        strings.ToLower(harness),
		HarnessVersion: strings.TrimSpace(q.Get("harness_version")),
		ReviewerModel:  strings.TrimSpace(reviewerModel),
		HiveVersion:    strings.TrimSpace(q.Get("hive_version")),
		IssueQuality:   ghpkg.NormalizeIssueSpecification(q.Get("issue_quality")),
	}
}

func (s *Server) loadEffectiveModelsEnrichmentInputs() (*review.Artifact, []ghpkg.ReviewerPauseWindow) {
	var artPtr *review.Artifact
	if art, err := review.LoadArtifact(""); err == nil {
		artPtr = &art
	} else if !os.IsNotExist(err) && s != nil && s.deps != nil && s.deps.Logger != nil {
		s.deps.Logger.Debug("effective models: failed reading review verdicts", "error", err)
	}
	pauses, err := ghpkg.LoadReviewerPauses("")
	if err != nil && !os.IsNotExist(err) && s != nil && s.deps != nil && s.deps.Logger != nil {
		s.deps.Logger.Debug("effective models: failed reading reviewer pauses", "error", err)
	}
	return artPtr, pauses
}

// enrichEffectiveModelPRs merges claim-time run metadata (issue quality,
// harness name/version, hive version), review-verdict metadata (reviewer
// model, harness, hive version), and reviewer-pause delay flags onto PRs at
// read time without mutating the input slice (#24046).
func enrichEffectiveModelPRs(prs []ghpkg.PullRequest, runs []TaskRunRecord, artifact *review.Artifact, pauses []ghpkg.ReviewerPauseWindow, now time.Time) []ghpkg.PullRequest {
	if len(prs) == 0 {
		return prs
	}
	runByPR := make(map[string]TaskRunRecord)
	for _, rec := range runs {
		if !rec.PRVerified {
			continue
		}
		repo, num := parsePRURL(rec.PRURL)
		if repo == "" || num <= 0 {
			continue
		}
		key := effectivePRKey(repo, num)
		prev, ok := runByPR[key]
		if !ok || rec.TS > prev.TS {
			runByPR[key] = rec
		}
	}
	aggByPR := make(map[string]review.Aggregate)
	if artifact != nil {
		for _, item := range artifact.Items {
			if strings.TrimSpace(item.Repo) == "" || item.Number <= 0 {
				continue
			}
			key := effectivePRKey(item.Repo, item.Number)
			prev, ok := aggByPR[key]
			if !ok || item.FirstRecorded().After(prev.FirstRecorded()) {
				aggByPR[key] = item
			}
		}
	}
	out := make([]ghpkg.PullRequest, len(prs))
	for i, pr := range prs {
		key := effectivePRKey(effectivePRRepo(pr), pr.Number)
		if rec, ok := runByPR[key]; ok {
			if pr.IssueQuality == "" && rec.IssueQuality != "" {
				pr.IssueQuality = ghpkg.NormalizeIssueSpecification(rec.IssueQuality)
			}
			if pr.HiveTool == "" {
				if h := strings.TrimSpace(rec.HarnessName); h != "" {
					pr.HiveTool = strings.ToLower(h)
				} else if b := strings.TrimSpace(rec.Backend); b != "" {
					pr.HiveTool = strings.ToLower(b)
				}
			}
			if pr.HiveToolVersion == "" && strings.TrimSpace(rec.HarnessVersion) != "" {
				pr.HiveToolVersion = strings.TrimSpace(rec.HarnessVersion)
			}
			if pr.HiveVersion == "" && strings.TrimSpace(rec.HiveVersion) != "" {
				pr.HiveVersion = strings.TrimSpace(rec.HiveVersion)
			}
		}
		if agg, ok := aggByPR[key]; ok {
			if pr.ReviewModel == "" && strings.TrimSpace(agg.ReviewModel) != "" {
				pr.ReviewModel = strings.TrimSpace(agg.ReviewModel)
			}
			if pr.ReviewHarnessName == "" && strings.TrimSpace(agg.HarnessName) != "" {
				pr.ReviewHarnessName = strings.TrimSpace(agg.HarnessName)
			}
			if pr.ReviewHarnessVersion == "" && strings.TrimSpace(agg.HarnessVersion) != "" {
				pr.ReviewHarnessVersion = strings.TrimSpace(agg.HarnessVersion)
			}
			if pr.ReviewHiveVersion == "" && strings.TrimSpace(agg.HiveVersion) != "" {
				pr.ReviewHiveVersion = strings.TrimSpace(agg.HiveVersion)
			}
			if agg.ReviewDelayedByPause {
				pr.Rework.ReviewerPauseDelayed = true
			}
		}
		if ghpkg.PRDelayedByReviewerPause(pr, pauses, now) {
			pr.Rework.ReviewerPauseDelayed = true
		}
		out[i] = pr
	}
	return out
}

func prHarnessName(pr ghpkg.PullRequest) string {
	if t := strings.ToLower(strings.TrimSpace(pr.HiveTool)); t != "" {
		return t
	}
	return strings.ToLower(strings.TrimSpace(pr.HiveBackend))
}

func runHarnessName(rec TaskRunRecord) string {
	if h := strings.ToLower(strings.TrimSpace(rec.HarnessName)); h != "" {
		return h
	}
	return strings.ToLower(strings.TrimSpace(rec.Backend))
}

func formatHarnessVersionTag(name, version string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	version = strings.TrimSpace(version)
	if version == "" {
		return ""
	}
	if name == "" {
		return version
	}
	return name + "@" + version
}

func filterEffectiveModelPRsAndRuns(prs []ghpkg.PullRequest, runs []TaskRunRecord, f effectiveModelsQueryFilter) ([]ghpkg.PullRequest, []TaskRunRecord) {
	if f.empty() {
		return prs, runs
	}
	wantReviewer := ""
	if f.ReviewerModel != "" {
		wantReviewer = modelfamily.Canonical(f.ReviewerModel)
	}
	keptPRKeys := make(map[string]bool)
	keptPRs := make([]ghpkg.PullRequest, 0, len(prs))
	for _, pr := range prs {
		if f.Harness != "" && !strings.EqualFold(prHarnessName(pr), f.Harness) {
			continue
		}
		if f.HarnessVersion != "" && !strings.EqualFold(strings.TrimSpace(pr.HiveToolVersion), f.HarnessVersion) {
			continue
		}
		if f.HiveVersion != "" && !strings.EqualFold(strings.TrimSpace(pr.HiveVersion), f.HiveVersion) && !strings.EqualFold(strings.TrimSpace(pr.ReviewHiveVersion), f.HiveVersion) {
			continue
		}
		if f.IssueQuality != "" && prIssueQualityBucket(pr) != f.IssueQuality {
			continue
		}
		if wantReviewer != "" {
			gotRev := strings.TrimSpace(pr.ReviewModel)
			if gotRev == "" || (!strings.EqualFold(gotRev, f.ReviewerModel) && modelfamily.Canonical(gotRev) != wantReviewer) {
				continue
			}
		}
		keptPRKeys[effectivePRKey(effectivePRRepo(pr), pr.Number)] = true
		keptPRs = append(keptPRs, pr)
	}

	keptRuns := make([]TaskRunRecord, 0, len(runs))
	for _, rec := range runs {
		if f.Harness != "" && !strings.EqualFold(runHarnessName(rec), f.Harness) {
			continue
		}
		if f.HarnessVersion != "" && !strings.EqualFold(strings.TrimSpace(rec.HarnessVersion), f.HarnessVersion) {
			continue
		}
		if f.HiveVersion != "" && !strings.EqualFold(strings.TrimSpace(rec.HiveVersion), f.HiveVersion) {
			continue
		}
		if f.IssueQuality != "" && ghpkg.NormalizeIssueSpecification(rec.IssueQuality) != f.IssueQuality {
			continue
		}
		if wantReviewer != "" {
			if !rec.PRVerified {
				continue
			}
			repo, num := parsePRURL(rec.PRURL)
			if repo == "" || !keptPRKeys[effectivePRKey(repo, num)] {
				continue
			}
		}
		keptRuns = append(keptRuns, rec)
	}
	return keptPRs, keptRuns
}

type effectiveModelsSegmentRow struct {
	Key                    string  `json:"key"`
	PRs                    int     `json:"prs"`
	MergedPRs              int     `json:"merged_prs"`
	FirstPassMerged        int     `json:"first_pass_merged"`
	FirstPassMergeRate     float64 `json:"first_pass_merge_rate"`
	Runs                   int     `json:"runs"`
	MedianPRToMergeMinutes int     `json:"median_pr_to_merge_minutes,omitempty"`
}

type effectiveModelsSegments struct {
	ByHarnessVersion []effectiveModelsSegmentRow `json:"by_harness_version,omitempty"`
	ByReviewerModel  []effectiveModelsSegmentRow `json:"by_reviewer_model,omitempty"`
	ByHiveVersion    []effectiveModelsSegmentRow `json:"by_hive_version,omitempty"`
	ByIssueQuality   []effectiveModelsSegmentRow `json:"by_issue_quality,omitempty"`
}

type segmentAccum struct {
	prs, merged, firstPass, runs int
	ttm                          []int
}

func buildEffectiveModelsSegments(prs []ghpkg.PullRequest, runs []TaskRunRecord, window string, filter string, now time.Time) *effectiveModelsSegments {
	cutoff := governorPRModelsCutoff(window, now)
	byHarness := map[string]*segmentAccum{}
	byReviewer := map[string]*segmentAccum{}
	byHive := map[string]*segmentAccum{}
	byIssue := map[string]*segmentAccum{}

	addPR := func(m map[string]*segmentAccum, key string, pr ghpkg.PullRequest) {
		key = strings.TrimSpace(key)
		if key == "" {
			return
		}
		st := m[key]
		if st == nil {
			st = &segmentAccum{}
			m[key] = st
		}
		st.prs++
		if governorPRModelOutcome(pr) == "merged" {
			st.merged++
			if reworkEffectiveFirstPass(pr.Rework) {
				st.firstPass++
			}
			if pr.Rework.TimeToMergeMinutes > 0 && !pr.Rework.ReviewerPauseDelayed {
				st.ttm = append(st.ttm, pr.Rework.TimeToMergeMinutes)
			}
		}
	}
	addRun := func(m map[string]*segmentAccum, key string) {
		key = strings.TrimSpace(key)
		if key == "" {
			return
		}
		st := m[key]
		if st == nil {
			st = &segmentAccum{}
			m[key] = st
		}
		st.runs++
	}

	for _, pr := range prs {
		if !pr.HiveAttributed || (!cutoff.IsZero() && pr.CreatedAt.Before(cutoff)) {
			continue
		}
		addPR(byHarness, formatHarnessVersionTag(prHarnessName(pr), pr.HiveToolVersion), pr)
		if rm := strings.TrimSpace(pr.ReviewModel); rm != "" {
			addPR(byReviewer, modelfamily.Canonical(rm), pr)
		}
		hiveVer := strings.TrimSpace(pr.HiveVersion)
		if hiveVer == "" {
			hiveVer = strings.TrimSpace(pr.ReviewHiveVersion)
		}
		addPR(byHive, hiveVer, pr)
		if iq := ghpkg.NormalizeIssueSpecification(pr.IssueQuality); iq != "" {
			addPR(byIssue, iq, pr)
		}
	}
	if normalizeEffectiveModelsFilter(filter) != effectiveModelsFilterHive {
		for _, rec := range runs {
			if taskRunEnvironmentFailure(rec) || isFixTaskRun(rec) {
				continue
			}
			addRun(byHarness, formatHarnessVersionTag(runHarnessName(rec), rec.HarnessVersion))
			addRun(byHive, rec.HiveVersion)
			if iq := ghpkg.NormalizeIssueSpecification(rec.IssueQuality); iq != "" {
				addRun(byIssue, iq)
			}
		}
	}

	finish := func(m map[string]*segmentAccum) []effectiveModelsSegmentRow {
		if len(m) == 0 {
			return nil
		}
		out := make([]effectiveModelsSegmentRow, 0, len(m))
		for k, st := range m {
			row := effectiveModelsSegmentRow{
				Key:                    k,
				PRs:                    st.prs,
				MergedPRs:              st.merged,
				FirstPassMerged:        st.firstPass,
				Runs:                   st.runs,
				MedianPRToMergeMinutes: medianInt(st.ttm),
			}
			if st.merged > 0 {
				row.FirstPassMergeRate = float64(st.firstPass) / float64(st.merged)
			}
			out = append(out, row)
		}
		sort.Slice(out, func(i, j int) bool {
			ti, tj := out[i].PRs+out[i].Runs, out[j].PRs+out[j].Runs
			if ti != tj {
				return ti > tj
			}
			return out[i].Key < out[j].Key
		})
		return out
	}

	seg := &effectiveModelsSegments{
		ByHarnessVersion: finish(byHarness),
		ByReviewerModel:  finish(byReviewer),
		ByHiveVersion:    finish(byHive),
		ByIssueQuality:   finish(byIssue),
	}
	if len(seg.ByHarnessVersion) == 0 && len(seg.ByReviewerModel) == 0 && len(seg.ByHiveVersion) == 0 && len(seg.ByIssueQuality) == 0 {
		return nil
	}
	return seg
}
