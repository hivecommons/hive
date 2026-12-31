package dashboard

import (
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/redmain"
)

// The Flow panel's base-red half (hivecommons/hive#28743). The sentence
// itself (FlowSayBase) has said "the base branch is failing its checks" since
// #28719; this file adds what the panel knows beyond that: which checks fail
// on the base, since when, the change that probably caused it, the fix under
// way, and the clusters the Start a fix button files. Everything is read
// from the board and the GitHub client's own memory — the panel never calls
// the forge — so a forge that reports nothing for a commit shows no suspect,
// no date and no fix, only the sentence.

// flowBaseRedBoard is the primary repository's red base branch as the board
// and the client's memory read it. detail is nil when the base is not red.
type flowBaseRedBoard struct {
	detail *autobalance.FlowBaseRed
	// clusters maps each base-red check to the open pull requests failing
	// it, ascending — the cluster the Start a fix button files or reuses a
	// tracker for.
	clusters map[string][]int
	// runRead names the base-red checks a run on the base branch was read
	// red for (PullRequest.BaseRedChecksRunRead), so the tracker the button
	// files may say the base branch is red for them and only them
	// (hivecommons/hive#29016).
	runRead map[string]bool
}

// readFlowBaseRedBoard reads the current payload. The primary repository rule
// is the sentence's own: another repository's red base stops its own merges,
// not the hive's flow.
func readFlowBaseRedBoard(deps *Dependencies, cfg *config.Config, status *StatusPayload) *flowBaseRedBoard {
	if cfg == nil || status == nil {
		return nil
	}
	if cfg.Project.PrimaryRepo == "" && len(status.Repos) != 1 {
		return nil
	}
	var board *flowBaseRedBoard
	for _, repo := range status.Repos {
		if cfg.Project.PrimaryRepo != "" && !sameRepoSpelling(overviewRepoName(repo), cfg.Project.PrimaryRepo) {
			continue
		}
		full := overviewRepoName(repo)
		baseRed := map[string]bool{}
		runRead := map[string]bool{}
		for _, fp := range frontendRepoPRs(repo, false) {
			if !fp.pr.AllFailuresBaseRed() {
				continue
			}
			for _, check := range fp.pr.BaseRedChecks {
				baseRed[check] = true
			}
			for _, check := range fp.pr.BaseRedChecksRunRead {
				runRead[check] = true
			}
		}
		if len(baseRed) == 0 {
			continue
		}
		clusters := map[string][]int{}
		for _, fp := range frontendRepoPRs(repo, false) {
			if fp.pr.CIStatus != "failure" || fp.pr.Number <= 0 {
				continue
			}
			for _, check := range fp.pr.FailingChecks {
				if !baseRed[check] || slices.Contains(clusters[check], fp.pr.Number) {
					continue
				}
				clusters[check] = append(clusters[check], fp.pr.Number)
			}
		}
		for _, prs := range clusters {
			sort.Ints(prs)
		}
		detail := &autobalance.FlowBaseRed{Repo: full, Checks: slices.Sorted(maps.Keys(baseRed))}
		flowBaseRedFillFix(deps, detail, status)
		board = &flowBaseRedBoard{detail: detail, clusters: clusters, runRead: runRead}
		break
	}
	return board
}

// flowBaseRedFillFix adds what the hive knows beyond the checks' names: how
// long the base has been red and the likely cause (the red-main fact as the
// last sweep observed it — no waiting for the breaker that pauses pull
// requests, so a base that has just turned red is dated and its cause named
// at once) and the fix under way (the fact's tracking issue and fix pull
// request, an open [shared-ci] tracker the sweep remembers, or a pull
// request labelled fixes-main on the board). Everything is optional: a
// field the hive does not know is left out, never guessed. The labelled
// pull request is read from the board alone, so it is known with no client;
// the red-main fact and the shared-ci tracker need the client's memory.
func flowBaseRedFillFix(deps *Dependencies, detail *autobalance.FlowBaseRed, status *StatusPayload) {
	if deps != nil && deps.GHClient != nil {
		if fact := deps.GHClient.RedMainCause(detail.Repo); fact != nil {
			detail.Since = &fact.Since
			if fact.Suspect > 0 {
				detail.Suspect = "#" + strconv.Itoa(fact.Suspect)
				detail.SuspectURL = fact.SuspectURL
			}
			detail.Fix = &autobalance.FlowBaseRedFix{Issue: fact.TrackingIssue}
			if p := fact.PrimaryFix(); p != nil {
				detail.Fix.PR = p.Number
				detail.Fix.PRURL = p.URL
			}
		}
		if detail.Fix == nil || detail.Fix.Issue == 0 {
			for _, check := range detail.Checks {
				if n := deps.GHClient.OpenSharedCITracker(detail.Repo, check); n != 0 {
					if detail.Fix == nil {
						detail.Fix = &autobalance.FlowBaseRedFix{}
					}
					detail.Fix.Issue = n
					break
				}
			}
		}
	}
	if detail.Fix == nil || detail.Fix.PR == 0 {
		// A pull request the board itself shows as fixing main: the label a
		// maintainer or agent puts on it (redmain.FixesMainLabel).
		for _, repo := range status.Repos {
			if !sameRepoSpelling(overviewRepoName(repo), detail.Repo) {
				continue
			}
			for _, fp := range frontendRepoPRs(repo, false) {
				if !slices.ContainsFunc(fp.pr.Labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), redmain.FixesMainLabel) }) {
					continue
				}
				if detail.Fix == nil {
					detail.Fix = &autobalance.FlowBaseRedFix{}
				}
				detail.Fix.PR, detail.Fix.PRURL = fp.pr.Number, fp.pr.URL
				break
			}
		}
	}
	if detail.Fix != nil && !detail.Fix.UnderWay() {
		detail.Fix = nil
	}
}
