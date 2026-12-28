package dashboard

import (
	"strconv"
	"strings"
)

// The decision a filed-for-help row asks (hivecommons/hive#24141). An issue
// stuck at 010 on its filed-for-help marker, and a PR its filer opened against
// such an issue (parked at 085), used to say only "remove the filed-for-help
// marker" in a tooltip, with no popover and no action: the fix was a hand edit
// of hidden HTML on GitHub. Both rows now carry decision_needed, so the
// popover and the lead button offer "Let <filer> work on this", which posts
// decision `release-filed-for-help` (api_repo_item_release_filed_for_help.go).
const (
	decisionActionReleaseFiledForHelp = "decide:" + repoItemDecisionReleaseFiledForHelp
	decisionAskedByFiledForHelp       = "the filed-for-help marker"
	// decisionWhyFiledForHelpPerson is why "Let hive decide" is off here:
	// handing an issue back to the agent that filed it is a person's call.
	decisionWhyFiledForHelpPerson = "Only a person can hand an issue back to the agent that filed it for outside help"
)

// decisionFiledForHelpDetail is the background the popover folds behind
// Details: the marker itself and the hive-wide setting.
func decisionFiledForHelpDetail(filer string) string {
	return "The issue body carries <!-- hive:filed-for-help " + filer + " -->, written when " + filer + " filed it without --claim. To hand every such issue back to its filer after a wait, set " + stageTrackerFiledForHelpSetting + " (project.filed_for_help_release_after)."
}

// decisionFiledForHelpRelease is the release option, the row's lead when the
// row is not on hold.
func decisionFiledForHelpRelease(filer, consequence string, held bool) StageTrackerDecisionOption {
	o := decisionOption(decisionActionReleaseFiledForHelp, "Let "+filer+" work on this", !held, decisionWhyHeld)
	o.Lead = true
	o.Consequence = consequence
	return o
}

// decisionForFiledForHelp is the popover of an actionable issue nobody in the
// hive may claim while its marker refuses the filer
// (stageTrackerFiledForHelpStuckReason). The release is offered only when the
// filer's own lane could then claim it; otherwise releasing changes nothing.
func decisionForFiledForHelp(it StageTrackerItem, held bool) *StageTrackerDecision {
	filer := strings.TrimSpace(it.FiledForHelp)
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByFiledForHelp, BlockerReason: needsHumanSourceFiledForHelp, Detail: decisionFiledForHelpDetail(filer)}
	closeIssue := decisionOption(decisionActionCloseIssue, "Close issue…", true, "")
	if !it.filedForHelpFilerCanClaim {
		d.Question = filer + " filed this without claiming it, and no agent in this hive takes issues like this, " + filer + " included. Work on it yourself, or close it?"
		d.Blocker = "Letting " + filer + " work on it would not help: " + filer + " does not claim issues like this on this hive."
		d.Options = []StageTrackerDecisionOption{closeIssue, decisionHoldOption(held)}
		return d
	}
	d.Question = filer + " filed this without claiming it, so " + filer + " may not work on it, and no other agent in this hive takes issues like this. Let " + filer + " work on it?"
	d.Blocker = "Nothing picks it up until a person hands it to " + filer + " or works on it."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	d.Options = []StageTrackerDecisionOption{
		decisionFiledForHelpRelease(filer, "Removes the filed-for-help marker and posts a note naming you on the issue; "+filer+" may claim it on its next pass", held),
		closeIssue,
		decisionHoldOption(held),
	}
	return d
}

// decisionForFiledForHelpPR is the popover of a PR parked at 085 because the
// agent that opened it filed the issue it works on for outside help
// (stageTrackerApplyFiledForHelpPR). The merge gate holds the PR while
// someone else has taken the issue. It releases it once nobody has, once the
// marker on the issue is removed (hivecommons/hive#26992), or once a person
// approves the PR's current head (hivecommons/hive#27011).
func decisionForFiledForHelpPR(it StageTrackerItem, held bool) *StageTrackerDecision {
	filer := strings.TrimSpace(it.FiledForHelp)
	ref := "#" + strconv.Itoa(it.FiledForHelpIssue)
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByFiledForHelp, BlockerReason: strings.TrimSpace(it.Reason), Detail: decisionFiledForHelpDetail(filer)}
	if it.filedForHelpReleased {
		d.Question = "You released " + ref + " to " + filer + "; the merge gate stops holding this PR for it on its next pass."
		d.Blocker = "Nothing to do unless the PR is still parked here after that pass."
		d.Options = []StageTrackerDecisionOption{decisionHoldOption(held)}
		return d
	}
	d.Question = filer + ", which opened this PR, filed " + ref + " without claiming it, so the hive holds this PR for someone else. Let " + filer + " work on " + ref + "?"
	d.Blocker = "The merge gate holds this PR while someone else has taken " + ref + ". It lets the PR through once nobody has, once the filed-for-help marker is removed, or once a person approves the PR's current head."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	d.Options = []StageTrackerDecisionOption{
		decisionFiledForHelpRelease(filer, "Removes the filed-for-help marker from "+ref+" and posts a note naming you there; the merge gate releases this PR on its next pass", held),
		decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
		decisionOption(decisionActionDelegate, "Let hive decide", false, decisionWhyFiledForHelpPerson),
		decisionHoldOption(held),
	}
	return d
}
