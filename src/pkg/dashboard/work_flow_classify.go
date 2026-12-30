package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Where one issue of the Throughput section's cohort came from, and where it
// stands now: the naming of a source (workFlowSource) and the deciding of an
// outcome and a stage, for an open issue (workFlowOpen) and a closed one
// (workFlowClosed, workFlowFurthest). Part of the "Where the work went" chart
// (hivecommons/hive#28087); buildWorkFlow in work_flow.go drives it.

// workFlowSource names who opened the issue. The board's provenance
// (itemOpenedFrom) answers it, from the board's row while the issue has one and
// from the same facts in the rollup once it has left the board. An agent lane
// label on a person's issue is routing, not its producer, so a person's issue
// always counts for the person.
func workFlowSource(a ghpkg.IssueActivity, row *StageTrackerItem, isClankerOwner func(string) bool) WorkFlowBand {
	if row == nil {
		row = &StageTrackerItem{Kind: "issue", Author: a.Author, Origin: stageTrackerIssueOrigin(a.Labels)}
		row.AuthorKind, row.AuthorKindSource = stageTrackerIssueAuthorKind(a.Author, a.Human, isClankerOwner)
	}
	opened := itemOpenedFrom(row)
	if opened == nil {
		opened = &itemOpened{}
	}
	filedByAgent := !a.Human || a.Kind == authorKindSourceAgent
	switch {
	case filedByAgent && opened.Agent != "":
		if name, ok := workFlowSourceNames[opened.Agent]; ok {
			return WorkFlowBand{Key: workFlowSourceHive + opened.Agent, Label: name, Definition: "Filed by the hive itself, not by one of its agent roles."}
		}
		return WorkFlowBand{Key: workFlowSourceRole + opened.Agent, Label: workFlowRoleLabel(opened.Agent), Definition: "Filed by this agent role."}
	case a.Human && a.Trusted:
		return WorkFlowBand{Key: workFlowSourceMaintainer, Label: "Maintainers", Definition: "Opened under the account of somebody the hive trusts in this repository, by hand or by their own agent."}
	case a.Human:
		return WorkFlowBand{Key: workFlowSourceOutside, Label: "Outside contributors", Definition: "Opened under any other person's account, by hand or by their own agent."}
	case a.Trusted:
		return WorkFlowBand{Key: workFlowSourceUnnamed, Label: "Hive, role not recorded", Definition: "Filed under the hive's own account, with no role on the issue."}
	}
	return WorkFlowBand{Key: workFlowSourceBot, Label: "Other bots", Definition: "Opened by a bot that is not this hive."}
}

// authorKindSourceAgent is IssueActivity.Kind for an issue whose body carries
// an agent's signature.
const authorKindSourceAgent = "agent"

// workFlowRoleLabel writes a role's name as a label: "ci-maintainer" is
// "Ci maintainer".
func workFlowRoleLabel(role string) string {
	role = strings.ReplaceAll(role, "-", " ")
	return strings.ToUpper(role[:1]) + role[1:]
}

// workFlowClosed is the outcome of a closed issue and the last stage on record
// for it.
func workFlowClosed(a ghpkg.IssueActivity, merged bool, in workFlowInputs) (string, int) {
	churn := in.churn(a)
	has := func(label string) bool {
		return slices.ContainsFunc(a.Labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), label) })
	}
	refused := a.StateReason == issueStateReasonNotPlanned || a.StateReason == issueClosedDuplicate
	switch {
	case !refused && (merged || a.Merged || len(churn.Merged) > 0):
		return workFlowOutcomeMerged, len(workFlowStages) - 1
	case has(ghpkg.SupersededLabel):
		return workFlowOutcomeSuperseded, workFlowFurthest(a, churn, in)
	case a.StateReason == issueClosedDuplicate || has(ghpkg.DuplicateLabel):
		return workFlowOutcomeDuplicate, workFlowFurthest(a, churn, in)
	case refused:
		return workFlowOutcomeNotPlanned, workFlowFurthest(a, churn, in)
	case !a.Detailed():
		return workFlowOutcomeUnread, workFlowFurthest(a, churn, in)
	}
	return workFlowOutcomeDoneNoPR, workFlowFurthest(a, churn, in)
}

// churn is the pull request history of an issue, empty when it cannot be read.
func (in workFlowInputs) churn(a ghpkg.IssueActivity) ghpkg.IssueChurn {
	if in.PRs == nil {
		return ghpkg.IssueChurn{}
	}
	churn, _ := in.PRs(a.Repo, a.Number)
	return churn
}

// workFlowFurther is the later of two stage names; a name that is not a stage
// is before all of them.
func workFlowFurther(a, b string) string {
	if slices.Index(workFlowStages, b) > slices.Index(workFlowStages, a) {
		return b
	}
	return a
}

// workFlowJourney is what the collector stamps on an issue of the rollup.
func workFlowJourney(a ghpkg.IssueActivity, in workFlowInputs, hands workFlowHands) issueStamp {
	churn := in.churn(a)
	stamp := issueStamp{merged: len(churn.Merged) > 0, stage: workFlowStages[workFlowFurthest(a, churn, in)]}
	stamp.workers, stamp.mergedBy = hands.of(a, churn)
	return stamp
}

// workFlowFurthest is the furthest stage on record for an issue that closed
// without a merge: what the collector stamped, its own stage record and those of
// its pull requests.
func workFlowFurthest(a ghpkg.IssueActivity, churn ghpkg.IssueChurn, in workFlowInputs) int {
	far := max(0, slices.Index(workFlowStages, a.Stage))
	note := func(label string) { far = max(far, slices.Index(workFlowStages, label)) }
	read := func(repo string, number int) {
		if in.Stage == nil {
			return
		}
		rec, ok := in.Stage(repo, number)
		if !ok {
			return
		}
		note(workFlowStageOf(rec.Stage))
		for _, hop := range rec.History {
			note(workFlowStageOf(hop.Stage))
		}
	}
	read(a.Repo, a.Number)
	for _, group := range [][]ghpkg.IssuePRRecord{churn.Open, churn.ClosedUnmerged, churn.Merged} {
		for _, pr := range group {
			note(simpleStagePR)
			read(in.Qualify(nonEmpty(pr.PRRepo, a.Repo)), pr.PRNumber)
		}
	}
	return far
}

// workFlowStageOf is the ladder step of a stage record. A pull request waits
// for CI before its review starts, so 050 is CI and the review's own stages
// are Review.
func workFlowStageOf(stage stagelabels.Stage) string {
	switch stageTrackerColumn(stage) {
	case trackerColumnClaimed:
		return simpleStageClaimed
	case trackerColumnPR:
		return simpleStagePR
	case trackerColumnReview:
		if stage == stagelabels.ReviewPending {
			return simpleStageCI
		}
		return simpleStageReview
	case trackerColumnMergeGate:
		return simpleStageMerge
	}
	return simpleStageOpen
}

// workFlowOpen is what holds an open issue, and where, read from the row the
// Activity monitor draws. An issue the monitor does not list is in flight at
// Open.
func workFlowOpen(row *StageTrackerItem, prs map[string]*StageTrackerItem, qualify func(string) string) (string, int) {
	if row == nil || row.Simple == nil {
		return workFlowOutcomeInFlight, 0
	}
	simple := row.Simple
	stage := max(0, slices.Index(workFlowStages, simple.Stage))
	ask, asks := "", simple.NeedsDecision
	if o := simple.Outcome; o != nil {
		ask = o.Ask
		asks = o.State == string(askpolicy.StateAsks) || o.State == string(askpolicy.StateOwnerWait)
	}
	if asks {
		switch askpolicy.AskKind(ask) {
		case askpolicy.AskPRSecurity:
			return workFlowOutcomeSecurity, stage
		case askpolicy.AskPRUntrustedAuthor:
			return workFlowOutcomeUntrusted, stage
		}
		if ask == "" && simple.Security {
			return workFlowOutcomeSecurity, stage
		}
		return workFlowOutcomePerson, stage
	}
	red := simple.Fact == simpleFactRed || simple.stuckOn == simpleFactRed
	if pr := prs[workFlowKey(qualify(row.Repo), simple.PR)]; pr != nil {
		red = red || pr.ciRed
	}
	switch {
	case red && (simple.Stage == simpleStageCI || simple.Stage == simpleStagePR):
		return workFlowOutcomeRedCI, stage
	case simple.Stage == simpleStageReview:
		return workFlowOutcomeReview, stage
	}
	return workFlowOutcomeInFlight, stage
}

// workFlowNotes says, in the reader's words, what the records cannot show. A
// record that cannot be read costs its own bands a note, never the chart.
func workFlowNotes(in workFlowInputs, from time.Time, missing int) []string {
	var notes []string
	if missing == 1 {
		notes = append(notes, "One repository has no issue record yet and is not counted.")
	} else if missing > 1 {
		notes = append(notes, fmt.Sprintf("%d repositories have no issue record yet and are not counted.", missing))
	}
	if !in.BoardRead {
		notes = append(notes, "The hive is still reading the board, so open issues show as still in flight.")
	}
	if in.PRs == nil {
		notes = append(notes, "The links from issues to pull requests cannot be read right now, so a merge can show as closed as done.")
	}
	if since := newWorkFlowRecords(workFlowInputs{Now: in.Now, Rollup: IssueActivityRollup{JourneySince: in.Rollup.JourneySince}}).linksSince(); from.Before(since) {
		notes = append(notes, fmt.Sprintf("The hive has the links from issues to pull requests and stages since %s only. For items closed before that, a merge can show as closed as done, and a closed item as leaving at Open.", since.UTC().Format("2 Jan 2006")))
	}
	return notes
}
