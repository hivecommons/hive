package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// How work ended without a merge (hivecommons/hive#28374). An issue's reason and how
// far it came are the "Where the work went" chart's own (workFlowClosed); a pull
// request's reason is the PRs-by-model card's.

const (
	flowColumnKind = iota
	flowColumnFar
	flowColumnBefore
	flowColumnWhy
)

// flowRunsBefore is how far before the window worker runs are read: a worker
// can give up long before somebody closes the item.
const flowRunsBefore = 31 * 24 * time.Hour

// flowRunAbandoned is the outcome of a run whose worker gave up
// (TaskRunRecord.Outcome).
const flowRunAbandoned = "abandoned"

var (
	flowKindIssue = FlowNode{ID: "issue", Column: flowColumnKind, Label: "Issues", Tone: flowToneSource, Definition: "Issues that closed without a merge."}
	flowKindPR    = FlowNode{ID: "pr", Column: flowColumnKind, Label: "Pull requests", Tone: flowToneSource, Definition: "Pull requests of the hive's agents, of workers and of registered contributors that closed without a merge."}

	flowBeforeGaveUp = FlowNode{ID: "gave-up", Column: flowColumnBefore, Label: "A worker gave up first", Tone: flowToneLost, Definition: "A worker that had taken it handed it back or stopped without a result."}
	flowBeforeTaken  = FlowNode{ID: "taken", Column: flowColumnBefore, Label: "The hive took it over", Tone: flowToneWaiting, Definition: "The hive had taken the pull request over from its author."}
	flowBeforeNone   = FlowNode{ID: "neither", Column: flowColumnBefore, Label: "Neither", Tone: flowToneOther, Definition: "No worker gave up on it and the hive did not take it over, as far as the record goes."}

	flowWhyNotPlanned = FlowNode{ID: "not-planned", Column: flowColumnWhy, Label: "Not planned", Tone: flowToneLost, Definition: "Somebody decided not to do it."}
	flowWhyDuplicate  = FlowNode{ID: "duplicate", Column: flowColumnWhy, Label: "Duplicate", Tone: flowToneLost, Definition: "The same work was already there."}
	flowWhyReplaced   = FlowNode{ID: "replaced", Column: flowColumnWhy, Label: "Replaced by something else", Tone: flowToneOther, Definition: "Another issue or pull request took over the work."}
	flowWhyUnknown    = FlowNode{ID: "unknown", Column: flowColumnWhy, Label: "No reason on record", Tone: flowToneOther, Definition: "It closed, and neither GitHub nor the hive says why. A pull request that was turned down is here too."}
	flowWhys          = []FlowNode{flowBeforeGaveUp, flowBeforeTaken, flowBeforeNone, flowWhyNotPlanned, flowWhyDuplicate, flowWhyReplaced, flowWhyUnknown}
)

// flowFarOf is the stage an item reached, by its place in workFlowStages.
func flowFarOf(stage int) FlowNode {
	return FlowNode{ID: fmt.Sprintf("stage-%d", stage), Column: flowColumnFar, Label: workFlowStages[stage], Tone: flowToneSource, Definition: "The latest stage on record for it."}
}

// flowFarOfStay is a stay's place in workFlowStages.
func flowFarOfStay(s flowStage) int {
	label := simpleStagePR
	switch s {
	case flowStageClaimed:
		label = simpleStageClaimed
	case flowStageCI:
		label = simpleStageCI
	case flowStageReviewed, flowStagePerson:
		label = simpleStageReview
	case flowStageMerge:
		label = simpleStageMerge
	}
	return slices.Index(workFlowStages, label)
}

func buildExitsFlow(in flowInputs) FlowChart {
	c := FlowChart{ID: "exits", Title: "How work ended without a merge", Unit: "item", Units: "items",
		Columns: []string{"What", "Got as far as", "Before that", "Why it ended"}, Nodes: []FlowNode{}, Paths: []FlowPath{},
		Caption: "Issues and pull requests that closed " + in.period() + " without a merge, each counted once. An issue closed as done without a pull request is not here.",
		Source:  "GitHub's reason for each closed issue, the labels and links of pull requests, and the hive's records of worker runs and stage changes.", Notes: flowMoveNotes(in)}
	b := newFlowBuilder()
	gaveUp := map[string]bool{}
	for _, r := range in.Runs {
		if r.Outcome == flowRunAbandoned {
			gaveUp[workFlowKey(in.Qualify(r.Repo), r.Number)] = true
		}
	}
	taken := map[string]bool{}
	for _, m := range in.Moves {
		if m.To == stagelabels.AdoptedByHive {
			if repo, number, ok := strings.Cut(m.Key, "#"); ok {
				taken[strings.ToLower(in.Qualify(repo))+"#"+number] = true
			}
		}
	}
	before := func(key string) FlowNode {
		switch {
		case gaveUp[key]:
			return flowBeforeGaveUp
		case taken[key]:
			return flowBeforeTaken
		}
		return flowBeforeNone
	}
	var closed, lost, known, handedBack int
	why := map[string]int{}
	add := func(kind, far FlowNode, key string, reason FlowNode) {
		was := before(key)
		b.add(1, kind, far, was, reason)
		lost++
		why[reason.Label]++
		if reason.ID != flowWhyUnknown.ID {
			known++
		}
		if was.ID == flowBeforeGaveUp.ID {
			handedBack++
		}
	}
	during := func(at time.Time) bool { return !at.IsZero() && !at.Before(in.From) && at.Before(in.To) }

	merged := map[string]bool{}
	for _, e := range in.Issues.Merged {
		if e.Issue > 0 {
			merged[workFlowKey(in.Qualify(e.Repo), e.Issue)] = true
		}
	}
	seen := map[string]bool{}
	for _, a := range in.Issues.Rollup.Issues {
		a.Repo = in.Qualify(a.Repo)
		key := workFlowKey(a.Repo, a.Number)
		if seen[key] || !during(a.ClosedAt) || !in.selected(a.Repo) {
			continue
		}
		seen[key] = true
		closed++
		outcome, stage := workFlowClosed(a, merged[key], in.Issues)
		switch outcome {
		case workFlowOutcomeNotPlanned:
			add(flowKindIssue, flowFarOf(stage), key, flowWhyNotPlanned)
		case workFlowOutcomeDuplicate:
			add(flowKindIssue, flowFarOf(stage), key, flowWhyDuplicate)
		case workFlowOutcomeSuperseded:
			add(flowKindIssue, flowFarOf(stage), key, flowWhyReplaced)
		case workFlowOutcomeUnread:
			add(flowKindIssue, flowFarOf(stage), key, flowWhyUnknown)
		}
	}
	superseded := governorPRModelsSupersededKeys(in.PRs, in.OpenItems)
	trails := flowTrails(in)
	for _, pr := range in.PRs {
		repo := in.Qualify(effectivePRRepo(pr))
		key := workFlowKey(repo, pr.Number)
		at := pr.ClosedAt
		if at.IsZero() {
			at = pr.MergedAt
		}
		if seen[key] || !during(at) || !in.selected(repo) {
			continue
		}
		seen[key] = true
		closed++
		if !pr.MergedAt.IsZero() {
			continue
		}
		far := slices.Index(workFlowStages, simpleStagePR)
		if t := trails[key]; t != nil {
			for _, stay := range t.stays {
				far = max(far, flowFarOfStay(stay.stage))
			}
		}
		reason := flowWhyUnknown
		switch governorPRModelCloseReason(pr, superseded) {
		case governorPRCloseReasonSuperseded:
			reason = flowWhyReplaced
		case governorPRCloseReasonDuplicate:
			reason = flowWhyDuplicate
		}
		add(flowKindPR, flowFarOf(far), key, reason)
	}

	order := []FlowNode{flowKindIssue, flowKindPR}
	for stage := range workFlowStages {
		order = append(order, flowFarOf(stage))
	}
	b.into(&c, nil, append(order, flowWhys...))
	if closed == 0 {
		c.Headline = "Nothing closed in this time, as far as the record goes."
		return c
	}
	c.Headline = fmt.Sprintf("%d of %s that closed ended without a merge, %s.", lost, flowCount(closed, "issue or pull request", "issues and pull requests"), flowPercent(lost, closed))
	if lost == 0 {
		return c
	}
	most, n := "", 0
	for _, w := range flowWhys {
		if k := why[w.Label]; w.Column == flowColumnWhy && k > n {
			most, n = w.Label, k
		}
	}
	c.Headline += fmt.Sprintf(" Most often: %s, %d.", strings.ToLower(most[:1])+most[1:], n)
	if handedBack > 0 {
		c.Headline += fmt.Sprintf(" A worker had given up on %d of them.", handedBack)
	}
	c.Coverage = []FlowCoverage{{Known: float64(known), Total: float64(lost), What: "have a reason on record"}}
	return c
}
