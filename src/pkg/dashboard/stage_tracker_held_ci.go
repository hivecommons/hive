package dashboard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// A pull request whose CI GitHub holds for approval (hivecommons/hive#27841).
//
// No check starts until somebody allows the runs, so the row must not count
// checks as if they were on their way ("CI · 0/5" for 18 hours). It reads
// "CI · held". The hive allows the runs itself where its policy covers the
// head (github.Client.SweepWorkflowApprovals); where it does not, the row asks
// at once, whatever else the head still waits for: the question, the facts to
// answer it with, and the button that answers it.

// StageTrackerHeldRuns is, on a CI activity, the runs GitHub holds.
type StageTrackerHeldRuns struct {
	Runs int `json:"runs"`
	// Asks is true when a person must allow them. False while the hive has not
	// decided, or after a person allowed them and GitHub has not started them.
	Asks bool `json:"asks,omitempty"`
	// Facts is what the person needs to know to answer.
	Facts string `json:"facts,omitempty"`
}

const (
	// simpleFactHeld is CI that GitHub holds for approval.
	simpleFactHeld = "held"
	// heldCIUndecided and heldCIAllowed are the hover of a held row that asks
	// nobody.
	heldCIUndecided = "GitHub holds the CI runs of this head. The hive decides on its next pass whether to allow them or to ask you."
	heldCIAllowed   = "CI was allowed to run. GitHub is starting it."
	// heldCIFilesShown is how many changed files the facts name.
	heldCIFilesShown = 3
)

// stageTrackerWaitsOnHeldRuns reports a reason that says CI waits for a
// maintainer's approval.
func stageTrackerWaitsOnHeldRuns(it StageTrackerItem) bool {
	return !it.reasonOnOtherHead && strings.HasPrefix(strings.TrimSpace(it.Reason), stageengineprstage.WorkflowApprovalRequiredPrefix)
}

// stageTrackerHeldRunsOf is the held-runs state of pr's current head, nil when
// GitHub holds none. allowed says a person let them run from the dashboard.
func stageTrackerHeldRunsOf(pr github.PullRequest, trustedAuthor, allowed bool) *StageTrackerHeldRuns {
	n := prRunsAwaitingApproval(pr)
	if n == 0 {
		return nil
	}
	wa := pr.CIActivity.WorkflowApproval
	h := &StageTrackerHeldRuns{Runs: n, Asks: !allowed && (wa.Denied || wa.PermissionDenied)}
	if !h.Asks {
		h.Facts = heldCIUndecided
		if allowed {
			h.Facts = heldCIAllowed
		}
		return h
	}
	author := "Opened by " + strings.TrimSpace(pr.Author)
	if !trustedAuthor && wa.Why == github.WorkflowApprovalWhyAuthor {
		author += ", who is not a trusted author here"
	}
	facts := []string{author}
	switch d := wa.Diff; {
	case d == nil:
		facts = append(facts, "the hive could not read which files it changes: look at them on GitHub first")
	default:
		facts = append(facts, plural(d.Total, "file")+" changed: "+heldCINames(d.Files, d.Total))
		if len(d.WorkflowFiles) > 0 {
			facts = append(facts, "workflow files changed: "+heldCINames(d.WorkflowFiles, len(d.WorkflowFiles)))
		} else {
			facts = append(facts, "no workflow file changed")
		}
		if other := slices.DeleteFunc(slices.Clone(d.SensitiveFiles), func(p string) bool { return slices.Contains(d.WorkflowFiles, p) }); len(other) > 0 {
			facts = append(facts, "sensitive files changed: "+heldCINames(other, len(other)))
		}
	}
	switch wa.Why {
	case github.WorkflowApprovalWhyOff:
		facts = append(facts, "this hive is set never to allow held runs by itself (governor.ci.auto_approve_workflows)")
	case github.WorkflowApprovalWhyRefused:
		facts = append(facts, "GitHub refused the hive's own approval: its App lacks the Actions write permission")
	}
	h.Facts = strings.Join(facts, " · ") + "."
	return h
}

// stageTrackerTrustedBotPR reports a pull request a trusted bot
// (auto_merge.trusted_bot_authors) opened from a branch of the repository
// itself: not an outside contributor's.
func stageTrackerTrustedBotPR(cfg *config.Config, pr github.PullRequest) bool {
	return cfg != nil && !pr.FromFork && cfg.AutoMerge.TrustedBotAuthorSet()[strings.ToLower(strings.TrimSpace(pr.Author))]
}

// heldCINames lists the first names and how many more there are.
func heldCINames(names []string, total int) string {
	shown := names[:min(len(names), heldCIFilesShown)]
	out := strings.Join(shown, ", ")
	if more := total - len(shown); more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

// stageTrackerHeldCI is the held state a row shows, nil when its CI is not
// held: what GitHub was seen holding on the head or, where the runs were not
// listed, a lane reason that says a maintainer must approve them.
func stageTrackerHeldCI(it StageTrackerItem) *StageTrackerHeldRuns {
	if it.Kind != "pr" {
		return nil
	}
	var ci StageTrackerActivity
	if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
		ci = *it.CIActivity
	}
	if ci.HeldRuns != nil {
		return ci.HeldRuns
	}
	if state := stageTrackerCIGateState(&ci); !stageTrackerWaitsOnHeldRuns(it) || state == gateCIRunning || state == gateCIGreen {
		return nil
	}
	if _, runs := stageengineprstage.ParseWorkflowRunsHeld(strings.TrimSpace(it.Reason)); !runs && (it.hiveAuthored || it.authorTrusted) {
		// The hive asked for the run (/ok-to-test) for an author it trusts.
		return &StageTrackerHeldRuns{Facts: heldCIUndecided}
	}
	return &StageTrackerHeldRuns{Asks: true, Facts: "Opened by " + strings.TrimSpace(it.Author) + " · the hive has not read which files it changes: look at them on GitHub first."}
}

// stageTrackerApplyHeldCI makes the row of a held head say so, and ask when a
// person must allow the runs. A person's hold, a red or conflicting head and a
// draft keep their own row: something else comes first there. So does an ask
// the row already makes while the hive has not decided about the runs.
func stageTrackerApplyHeldCI(it StageTrackerItem, out *StageTrackerSimple, red, conflict, fixOwed, terminal bool) {
	held := stageTrackerHeldCI(it)
	if held == nil || terminal || red || conflict || fixOwed || out.Marker != "" || slices.Contains(it.Modifiers, modDraft) ||
		stageTrackerSupersededAsks(it) || it.SentinelAlert || stageTrackerSentinelHeld(it) || (out.NeedsDecision && !held.Asks) {
		return
	}
	*out = StageTrackerSimple{Stage: simpleStageCI, Fact: simpleFactHeld, Why: held.Facts}
	if held.Asks {
		out.NeedsDecision, out.NoDelegate = true, true
		out.Why, out.Facts, out.Approve = askpolicy.ReasonRunApproval, held.Facts, decisionActionAllowCI
	}
}
