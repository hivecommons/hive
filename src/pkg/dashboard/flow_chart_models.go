package dashboard

import (
	"fmt"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Model effectiveness as a flow (hivecommons/hive#28355): who did the work,
// with which model, whether the pull request needed rework, and what became of
// it. Every rule for a model's name, a first pass, a replaced and a reverted
// pull request is the PRs-by-model card's own.

const (
	flowColumnRole = iota
	flowColumnModel
	flowColumnRework
	flowColumnOutcome
)

var (
	flowRoleWorker  = FlowNode{ID: "worker", Column: flowColumnRole, Label: "Workers, role not named", Tone: flowToneSource, Definition: "Opened by a contributor's or a hive worker's session that named its tool, and no agent role."}
	flowRoleOutside = FlowNode{ID: "outside", Column: flowColumnRole, Label: "People, outside the queue", Tone: flowToneSource, Definition: "Opened by a registered contributor by hand or in their own session, with nothing that says how it was made."}
	flowModelNone   = FlowNode{ID: "unknown", Column: flowColumnModel, Label: "Model not known", Tone: flowToneOther, Definition: "Neither the hive's record nor the pull request says which model wrote it. Work from local sessions is here until it is recorded."}

	flowReworkNone    = FlowNode{ID: "none", Column: flowColumnRework, Label: "No rework", Tone: flowToneGood, Definition: "No review asked for changes and no fix was pushed after the pull request opened."}
	flowReworkSome    = FlowNode{ID: "some", Column: flowColumnRework, Label: "Reworked", Tone: flowToneWaiting, Definition: "A review asked for changes, or somebody pushed a fix after the pull request opened."}
	flowReworkUnknown = FlowNode{ID: "unknown", Column: flowColumnRework, Label: "Rework not measured", Tone: flowToneOther, Definition: "The hive has not read this pull request's reviews and commits, or not yet."}

	flowPRMerged     = FlowNode{ID: "merged", Column: flowColumnOutcome, Label: "Merged", Tone: flowToneGood, Definition: "Merged, and not reverted within 14 days as far as the hive has seen."}
	flowPROpen       = FlowNode{ID: "open", Column: flowColumnOutcome, Label: "Still open", Tone: flowToneWaiting, Definition: "Not merged and not closed yet."}
	flowPRReplaced   = FlowNode{ID: "replaced", Column: flowColumnOutcome, Label: "Replaced by another", Tone: flowToneOther, Definition: "Closed because another pull request took over the change."}
	flowPRReverted   = FlowNode{ID: "reverted", Column: flowColumnOutcome, Label: "Merged, then reverted", Tone: flowToneLost, Definition: "Another pull request undid it within 14 days."}
	flowPRDuplicate  = FlowNode{ID: "duplicate", Column: flowColumnOutcome, Label: "Closed as duplicate", Tone: flowToneLost, Definition: "Closed because the same change was already there."}
	flowPRAbandoned  = FlowNode{ID: "closed", Column: flowColumnOutcome, Label: "Closed without a merge", Tone: flowToneLost, Definition: "Given up or turned down. The hive does not record which of the two."}
	flowModelOrdered = []FlowNode{flowReworkNone, flowReworkSome, flowReworkUnknown, flowPRMerged, flowPROpen, flowPRReplaced, flowPRReverted, flowPRDuplicate, flowPRAbandoned}
)

func buildModelFlow(in flowInputs) FlowChart {
	c := FlowChart{ID: "models", Title: "Which model did the work, and what became of it", Unit: "pull request", Units: "pull requests",
		Columns: []string{"Who", "Model", "Rework", "Now"}, Nodes: []FlowNode{}, Paths: []FlowPath{},
		Caption: "Pull requests opened " + in.period() + " by the hive's agents, by workers and by registered contributors, each counted once.",
		Source:  "The hive's own record of who wrote each pull request, which falls back to the signature in its text, and of its reviews and commits."}
	superseded := governorPRModelsSupersededKeys(in.PRs, in.OpenItems)
	reverted := revertedPRKeys(in.PRs, effectiveModelsRevertWindow)
	b := newFlowBuilder()
	var total, merged, first, model, role int
	for _, pr := range in.PRs {
		if !pr.HiveAttributed && !pr.OutsideQueue || pr.CreatedAt.Before(in.From) || !pr.CreatedAt.Before(in.To) || !in.selected(effectivePRRepo(pr)) {
			continue
		}
		who, with, rework, now := flowRoleOf(pr), flowModelOf(pr), flowReworkOf(pr), flowPROutcome(pr, superseded, reverted)
		b.add(1, who, with, rework, now)
		total++
		if with.ID != flowModelNone.ID {
			model++
		}
		if who.ID != flowRoleWorker.ID && who.ID != flowRoleOutside.ID {
			role++
		}
		if now.ID == flowPRMerged.ID {
			merged++
			if rework.ID == flowReworkNone.ID {
				first++
			}
		}
	}
	b.into(&c, map[int]string{flowColumnRole: "agents", flowColumnModel: "models"}, flowModelOrdered)
	if total == 0 {
		c.Headline = "No pull requests on record for this time."
	} else {
		c.Headline = fmt.Sprintf("%d of %s have merged, %s. %d of them needed no rework.", merged, flowCount(total, c.Unit, c.Units), flowPercent(merged, total), first)
		c.Coverage = []FlowCoverage{{Known: float64(model), Total: float64(total), What: "have a known model"}, {Known: float64(role), Total: float64(total), What: "name an agent role"}}
	}
	if in.PRsFrom.After(in.From) {
		c.Notes = append(c.Notes, fmt.Sprintf("The hive's record of closed pull requests is complete since %s only, so older ones may be missing.", in.PRsFrom.UTC().Format("2 Jan 2006")))
	}
	return c
}

func flowRoleOf(pr ghpkg.PullRequest) FlowNode {
	agent := ghpkg.NormalizeAttributionValue(pr.HiveAgent)
	switch {
	case pr.OutsideQueue && !pr.HiveAttributed:
		return flowRoleOutside
	case agent == "" || agent == modelfamily.Unknown || agent == effectiveModelsFilterContributor:
		return flowRoleWorker
	}
	return FlowNode{ID: "role-" + strings.ToLower(agent), Column: flowColumnRole, Label: workFlowRoleLabel(agent), Tone: flowToneSource, Definition: "Opened by this agent role."}
}

func flowModelOf(pr ghpkg.PullRequest) FlowNode {
	model := modelfamily.Canonical(pr.HiveModel)
	if pr.OutsideQueue && !pr.HiveAttributed || unattributedStatsModel(model) || model == "" || model == flowNoModel {
		return flowModelNone
	}
	return FlowNode{ID: "model-" + model, Column: flowColumnModel, Label: model, Tone: flowToneSource, Definition: "Written with this model. Spellings of one model are counted together."}
}

// flowNoModel is what a session without a model signs as.
const flowNoModel = "none"

func flowReworkOf(pr ghpkg.PullRequest) FlowNode {
	r := pr.Rework
	fixes := r.ReviewRounds + r.FixAttempts + r.FollowUpCommits + r.HiveFixerCommits
	switch {
	case r.FirstPass:
		return flowReworkNone
	case fixes > 0:
		return flowReworkSome
	case r.HiveFixerCommitsKnown || !r.FirstReviewAt.IsZero():
		return flowReworkNone
	}
	return flowReworkUnknown
}

func flowPROutcome(pr ghpkg.PullRequest, superseded map[string]bool, reverted map[string]time.Time) FlowNode {
	switch governorPRModelOutcome(pr) {
	case "merged":
		if _, undone := reverted[effectivePRKey(effectivePRRepo(pr), pr.Number)]; undone {
			return flowPRReverted
		}
		return flowPRMerged
	case "open":
		return flowPROpen
	}
	switch governorPRModelCloseReason(pr, superseded) {
	case governorPRCloseReasonSuperseded:
		return flowPRReplaced
	case governorPRCloseReasonDuplicate:
		return flowPRDuplicate
	}
	return flowPRAbandoned
}
