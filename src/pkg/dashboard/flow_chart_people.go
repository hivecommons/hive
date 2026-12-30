package dashboard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// When a person had to step in (hivecommons/hive#28378): the dashboard's
// record of what operators did, and the merges under a person's account from
// the merged ledger. It counts actions and names nobody.

const (
	flowColumnStood = iota
	flowColumnDid
	flowColumnIsNow
)

// flowTouch is one action of a person on one item.
type flowTouch struct {
	Key string // owner/name#number
	OperatorAction
}

var (
	flowDidMerge   = FlowNode{ID: "merged", Column: flowColumnDid, Label: "Merged it", Tone: flowToneGood, Definition: "Merged under a person's account, by hand or by their own tools, or told the hive to merge it."}
	flowDidApprove = FlowNode{ID: "approved", Column: flowColumnDid, Label: "Approved it", Tone: flowToneGood, Definition: "Approved a pull request, let its checks run, or accepted an issue."}
	flowDidSafe    = FlowNode{ID: "safe", Column: flowColumnDid, Label: "Cleared a security alert", Tone: flowToneGood, Definition: "Confirmed that a security alert was safe."}
	flowDidDirect  = FlowNode{ID: "directed", Column: flowColumnDid, Label: "Gave a direction", Tone: flowToneSource, Definition: "Answered a question or said what to do."}
	flowDidHive    = FlowNode{ID: "hive", Column: flowColumnDid, Label: "Let the hive decide", Tone: flowToneSource, Definition: "Handed the decision to the hive."}
	flowDidMove    = FlowNode{ID: "moved", Column: flowColumnDid, Label: "Handed the work over", Tone: flowToneWaiting, Definition: "Let the hive take it over, freed a claim, or sent it to other workers."}
	flowDidHold    = FlowNode{ID: "held", Column: flowColumnDid, Label: "Held or released it", Tone: flowToneWaiting, Definition: "Put it on hold, took it off, or asked for a person."}
	flowDidClose   = FlowNode{ID: "closed", Column: flowColumnDid, Label: "Closed it", Tone: flowToneLost, Definition: "Closed it without a merge."}
	flowDidOther   = FlowNode{ID: "other", Column: flowColumnDid, Label: "Something else", Tone: flowToneOther, Definition: "Another action from the dashboard."}
	flowDids       = []FlowNode{flowDidMerge, flowDidApprove, flowDidSafe, flowDidDirect, flowDidHive, flowDidMove, flowDidHold, flowDidClose, flowDidOther}

	// flowDidOf is what each dashboard action is. Following an item is no
	// work, so it is not here and not counted.
	flowDidOf = map[string]FlowNode{
		operatorActionMergeNow: flowDidMerge, operatorActionQueueMerge: flowDidMerge,
		operatorActionApprove: flowDidApprove, operatorActionAllowCI: flowDidApprove, operatorActionAcceptTriage: flowDidApprove,
		operatorActionConfirmSentinel: flowDidSafe,
		operatorActionGiveDirection:   flowDidDirect, operatorActionOwnerWillDo: flowDidDirect,
		operatorActionLetHiveDecide: flowDidHive,
		operatorActionAdopt:         flowDidMove, operatorActionAdoptNow: flowDidMove, operatorActionReroute: flowDidMove, operatorActionReauthor: flowDidMove,
		operatorActionReleaseQueue: flowDidMove, operatorActionGiveBackToAgents: flowDidMove, operatorActionReleaseFiledForHelp: flowDidMove, operatorActionReleaseClaim: flowDidMove,
		operatorActionHold: flowDidHold, operatorActionRelease: flowDidHold, operatorActionMarkNeedsHuman: flowDidHold,
		operatorActionCloseSuperseded: flowDidClose, operatorActionWontFix: flowDidClose, operatorActionCloseRead: flowDidClose, operatorActionCloseIssue: flowDidClose,
	}

	flowNowMerged  = FlowNode{ID: "merged", Column: flowColumnIsNow, Label: "Merged", Tone: flowToneGood, Definition: "It has merged since, or a merged pull request worked on it."}
	flowNowOpen    = FlowNode{ID: "open", Column: flowColumnIsNow, Label: "Still open", Tone: flowToneWaiting, Definition: "Not merged and not closed yet."}
	flowNowClosed  = FlowNode{ID: "closed", Column: flowColumnIsNow, Label: "Closed, no merge on record", Tone: flowToneLost, Definition: "It closed, and the hive has no merge on record for it."}
	flowNowUnknown = FlowNode{ID: "unknown", Column: flowColumnIsNow, Label: "Not on record", Tone: flowToneOther, Definition: "The hive has no current record of this item, for example a person's pull request that no longer waits here."}

	flowStoodPerson  = FlowNode{ID: "person", Column: flowColumnStood, Label: "Needs a person", Tone: flowToneWaiting, Definition: "It waited for a person's decision."}
	flowStoodUnknown = FlowNode{ID: "unknown", Column: flowColumnStood, Label: "Stage not on record", Tone: flowToneOther, Definition: "The hive did not note the stage. A merge on GitHub is here when the hive had no stage for the pull request."}
)

func flowStoodAt(stage stagelabels.Stage) FlowNode {
	switch stage {
	case stagelabels.None:
		return flowStoodUnknown
	case stagelabels.NeedsDecision, stagelabels.IssueNeedsDecision:
		return flowStoodPerson
	}
	label := workFlowStageOf(stage)
	return FlowNode{ID: fmt.Sprintf("stage-%d", slices.Index(workFlowStages, label)), Column: flowColumnStood, Label: label, Tone: flowToneSource, Definition: "The stage it stood at."}
}

func buildPeopleFlow(in flowInputs) FlowChart {
	c := FlowChart{ID: "people", Title: "When a person had to step in", Unit: "action", Units: "actions",
		Columns: []string{"Where it stood", "What the person did", "Where it is now"}, Nodes: []FlowNode{}, Paths: []FlowPath{},
		Caption: "Every action of a person on an issue or pull request " + in.period() + ", from this dashboard or by merging on GitHub. Reviews and comments on GitHub are not here. The hive does not keep what it had asked, so a security question and a simple choice cannot be told apart.",
		Source:  "The dashboard's record of actions, and the hive's list of merged pull requests.",
		Notes:   []string{fmt.Sprintf("The dashboard keeps the newest %d actions of each item, so an item people acted on more often than that is undercounted.", operatorActionsMaxPerItem)}}
	now := flowStates(in)
	b := newFlowBuilder()
	var total, staged int
	items, did := map[string]bool{}, map[string]int{}
	add := func(key string, stood, what FlowNode) {
		state, ok := now[key]
		if !ok {
			state = flowNowUnknown
		}
		b.add(1, stood, what, state)
		total++
		items[key] = true
		did[what.Label]++
		if stood.ID != flowStoodUnknown.ID {
			staged++
		}
	}
	toldToMerge := map[string]bool{}
	for _, a := range in.Touches {
		repo, number, ok := strings.Cut(a.Key, "#")
		if !ok || !flowTouchByPerson(a.OperatorAction, in.HiveID) || a.At.Before(in.From) || !a.At.Before(in.To) || !in.selected(repo) {
			continue
		}
		what, ok := flowDidOf[a.Action]
		if !ok {
			what = flowDidOther
		}
		key := strings.ToLower(in.Qualify(repo)) + "#" + number
		if what.ID == flowDidMerge.ID {
			toldToMerge[key] = true
		}
		add(key, flowStoodAt(stageByNumber(a.Stage)), what)
	}
	last := flowLastStage(in)
	for _, e := range in.Issues.Merged {
		key := workFlowKey(in.Qualify(e.Repo), e.Number)
		if e.MergedBy == "" || e.MergedBy == MergedByHive || workFlowIsBot(e.MergedBy) || toldToMerge[key] || e.MergedAt.Before(in.From) || !e.MergedAt.Before(in.To) || !in.selected(e.Repo) {
			continue
		}
		now[key] = flowNowMerged
		add(key, flowStoodAt(last[key]), flowDidMerge)
	}
	order := []FlowNode{}
	for i := range workFlowStages {
		order = append(order, FlowNode{ID: fmt.Sprintf("stage-%d", i), Column: flowColumnStood})
	}
	order = append(append(order, flowStoodPerson, flowStoodUnknown), flowDids...)
	b.into(&c, nil, append(order, flowNowMerged, flowNowOpen, flowNowClosed, flowNowUnknown))
	if total == 0 {
		c.Headline = "No action of a person on record for this time."
		return c
	}
	most, n := "", 0
	for _, d := range flowDids {
		if did[d.Label] > n {
			most, n = d.Label, did[d.Label]
		}
	}
	c.Headline = fmt.Sprintf("People stepped in %s, on %s. Most often they %s: %d.", flowCount(total, "time", "times"), flowCount(len(items), "issue or pull request", "issues and pull requests"), strings.ToLower(most[:1])+most[1:], n)
	c.Coverage = []FlowCoverage{{Known: float64(staged), Total: float64(total), What: "have the stage on record"}}
	return c
}

// flowTouchByPerson reports whether a ledger record is something a person did.
// The hive writes records about itself with the same actions a person's
// buttons produce: questions it decided by itself (review_question_autodecide.go,
// "auto: " notes) and steps it took before asking (simple_auto_action.go,
// simple_takeover.go, lone_ask.go, "auto-action:" notes). Those are not a
// person stepping in, or the headline of this chart counts the hive's own
// automated decisions. actionHistoryByPerson (stage_tracker_action_history.go)
// keeps them, because the row's history shows what became of the item; this
// chart counts people only.
func flowTouchByPerson(a OperatorAction, hiveID string) bool {
	if a.Action == operatorActionWatch || a.Action == operatorActionUnwatch {
		return false
	}
	if hiveOwnStep(a) != "" {
		return false // the hive's own step, not a person's
	}
	if a.ActorKind == actorKindHuman {
		return true
	}
	// A record written before actor_kind existed, or by the hive itself.
	return !strings.EqualFold(strings.TrimSpace(a.Actor), hiveID) && !strings.HasPrefix(a.Note, operatorActionAutoNotePrefix)
}

// flowStates is where each item the hive knows stands now.
func flowStates(in flowInputs) map[string]FlowNode {
	out := map[string]FlowNode{}
	merged := map[string]bool{}
	for _, e := range in.Issues.Merged {
		out[workFlowKey(in.Qualify(e.Repo), e.Number)] = flowNowMerged
		if e.Issue > 0 {
			merged[workFlowKey(in.Qualify(e.Repo), e.Issue)] = true
		}
	}
	for _, a := range in.Issues.Rollup.Issues {
		a.Repo = in.Qualify(a.Repo)
		key := workFlowKey(a.Repo, a.Number)
		out[key] = flowNowOpen
		if !a.ClosedAt.IsZero() {
			out[key] = flowNowClosed
			if outcome, _ := workFlowClosed(a, merged[key], in.Issues); outcome == workFlowOutcomeMerged {
				out[key] = flowNowMerged
			}
		}
	}
	for _, pr := range in.PRs {
		key := workFlowKey(in.Qualify(effectivePRRepo(pr)), pr.Number)
		switch {
		case !pr.MergedAt.IsZero():
			out[key] = flowNowMerged
		case governorPRModelOutcome(pr) == "open":
			out[key] = flowNowOpen
		default:
			out[key] = flowNowClosed
		}
	}
	return out
}

// flowLastStage is the last stage each item stood at.
func flowLastStage(in flowInputs) map[string]stagelabels.Stage {
	out := map[string]stagelabels.Stage{}
	for _, m := range in.Moves {
		if repo, number, ok := strings.Cut(m.Key, "#"); ok {
			key := strings.ToLower(in.Qualify(repo)) + "#" + number
			if out[key] = m.To; m.To == stagelabels.None {
				out[key] = m.From
			}
		}
	}
	return out
}

// flowTouches reads the dashboard's record of actions.
func (s *Server) flowTouches() []flowTouch {
	var out []flowTouch
	store := s.operatorActions()
	for _, key := range store.Keys() {
		repo, number, ok := cutIssueRef(key)
		if !ok {
			continue
		}
		for _, a := range store.List(repo, number) {
			out = append(out, flowTouch{Key: key, OperatorAction: a})
		}
	}
	return out
}
