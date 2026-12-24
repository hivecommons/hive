package dashboard

import (
	"strconv"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageTrackerCoveredByUnstagedPR stops an issue at 040 from reading as
// progress when the pull request that is supposed to cover it has no stage at
// all. A stage-0 PR has no ladder column, no lane and no owner, so nothing is
// working it; the issue's "every listed item is covered" then suppresses
// exactly the readers who are looking for something to do
// (hivecommons/hive#25848: #25831, #25839 and #25856 each read "every listed
// item is covered" while the covering PR — #25835, #25841, #25862 — sat
// unstaged, unclaimed and with no worker presence row).
//
// Coverage that nobody is working is not coverage. The caption says so
// plainly instead, naming the PR and what is actually missing.
//
// It runs after stageTrackerResolveLinkedPRs, which is where a nested PR's own
// stage reaches the issue. It changes nothing when at least one linked PR has
// a real stage (the coverage is genuine), and nothing when the issue links no
// PR at all (there is no PR to name — that is a link-resolution gap, not a
// coverage claim about a specific PR).
func stageTrackerCoveredByUnstagedPR(items []StageTrackerItem) {
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || it.Stage != stagelabels.CoveredByPR.Number() {
			continue
		}
		if stageTrackerCoverMerged(*it) {
			it.Caption = "No open PR covers this issue: the PRs that answered its listed items are merged, and nobody has said what is left"
			continue
		}
		if len(it.LinkedPRs) == 0 {
			continue
		}
		staged := false
		for _, lp := range it.LinkedPRs {
			if lp.Stage > 0 {
				staged = true
				break
			}
		}
		if staged {
			continue
		}
		// Every linked PR is stage 0: name the one the coverage claim rests
		// on (the first) and say what is missing. The caption names no
		// mechanism (why the PR is unstaged — no lane opinion, a hold, a
		// draft, or a snapshot that does not carry the PR's row): the
		// snapshot cannot tell those apart, and the fact that carries the
		// message is that nothing is working it.
		pr := it.LinkedPRs[0]
		it.Caption = "An open PR #" + strconv.Itoa(pr.Number) +
			" is linked to cover this issue, but it has no stage yet and nothing is working it, so this issue is not progressing until it is"
	}
}
