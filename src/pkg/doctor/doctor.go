// Package doctor implements the hive-doctor role: the action set it may take
// on a contributor's behalf, the hive signals it is expected to read, and the
// bounded, deduplicated issue filing that keeps it from turning a healthy hive
// into a pile of duplicate reports.
//
// The role exists because a contributor can run their own ClankeR relay
// against someone else's hive. A relay that can only take work cannot say
// "this hive is unhealthy, here is why". The doctor is that voice, and the
// whole design is shaped by the obvious failure mode: an agent with write
// credentials pointed at a hive, filing the same issue every hour. The filing
// helper uses Filer to search for duplicates and enforce a local daily
// ledger. The session limit is a courtesy rule across CLI invocations
// (hivecommons/hive#24939).
package doctor

// Role is the agent role name. It is the value of AgentConfig.Role that routes
// a resident kick into the doctor contract and the value a contributor's
// ClankeR claims when it runs the doctor on the contributor's behalf.
const Role = "hive-doctor"

// Action is one thing the doctor may do, or one thing it is refused.
type Action string

// The declared action set. These are the only actions the doctor performs.
// Everything it produces is a diagnosis, an explanation, a proposal, a report,
// an issue, or a comment on an issue it already reads.
const (
	// ActionDiagnose reads the hive's exposed signals and reaches a verdict.
	ActionDiagnose Action = "diagnose"
	// ActionExplain turns a signal into plain language for the contributor
	// and, when relevant, for a maintainer.
	ActionExplain Action = "explain"
	// ActionReport writes the diagnosis to the contributor's run output.
	ActionReport Action = "report"
	// ActionProposeFix describes a fix and where it belongs. It does not
	// implement it on someone else's branch.
	ActionProposeFix Action = "propose-fix"
	// ActionFileIssue opens an issue carrying hive identity, version and the
	// failing signal, after searching for an existing open issue on the same
	// signal.
	ActionFileIssue Action = "file-issue"
	// ActionCommentIssue comments on the existing open issue when the signal
	// is already tracked.
	ActionCommentIssue Action = "comment-issue"
)

// DeclaredActions is the closed set, in the order the policy presents it.
var DeclaredActions = []Action{
	ActionDiagnose,
	ActionExplain,
	ActionReport,
	ActionProposeFix,
	ActionFileIssue,
	ActionCommentIssue,
}

// The refused action set. These are named explicitly rather than left to
// omission so the refusal is testable and so a policy edit cannot quietly
// widen the role: the doctor is not a maintainer, an operator, or a second
// instance of the hive's own write path.
const (
	// ActionMerge would land a pull request. Never: merging is the hive's
	// authority under its own ACMM gate, not a contributor relay's.
	ActionMerge Action = "merge"
	// ActionPushOtherBranch would push to a branch whose head is not the
	// contributor's own. Never: a doctor reports, it does not rewrite other
	// people's work.
	ActionPushOtherBranch Action = "push-other-branch"
	// ActionChangeConfig would edit a running hive's configuration. Never
	// without explicit owner approval, and the doctor never has that approval
	// inside a run.
	ActionChangeConfig Action = "change-config"
	// ActionRestart would restart an agent, a relay or the hive. Never without
	// explicit owner approval.
	ActionRestart Action = "restart"
	// ActionUpgrade would change the hive's version. Never without explicit
	// owner approval.
	ActionUpgrade Action = "upgrade"
	// ActionCloseIssue would close an issue or pull request. Never: a doctor
	// that cannot merge must not be able to close either.
	ActionCloseIssue Action = "close-issue"
	// ActionRelabel would rewrite another item's labels. Never.
	ActionRelabel Action = "relabel"
	// ActionApprove would cast a review verdict. Never: that is the reviewer's
	// job and it needs its own grant.
	ActionApprove Action = "approve"
)

// RefusedActions is the closed set of actions the doctor is refused, with the
// reason it is refused. The map is the single source the policy, the kick and
// the tests read, so a refusal cannot be worded three different ways.
var RefusedActions = map[Action]string{
	ActionMerge:           "merging is the hive's authority under its own ACMM gate; a doctor reports, it does not land changes",
	ActionPushOtherBranch: "the doctor never pushes to a branch it does not own; it proposes a fix instead",
	ActionChangeConfig:    "a running hive's configuration is the owner's; the doctor may explain a needed change and file it, never apply it",
	ActionRestart:         "restarting anything needs the owner's explicit approval, which a doctor run does not carry",
	ActionUpgrade:         "changing the hive's version needs the owner's explicit approval, which a doctor run does not carry",
	ActionCloseIssue:      "the doctor may report that an issue is resolved and leave closing to a person",
	ActionRelabel:         "labels route work inside the hive; the doctor does not move other people's work",
	ActionApprove:         "review verdicts belong to the reviewer role, which has its own grant",
}

// Allowed reports whether action is in the doctor's declared set. The answer
// for anything not named in DeclaredActions is false, including every refused
// action and any string the caller invents.
func Allowed(action Action) bool {
	for _, declared := range DeclaredActions {
		if declared == action {
			return true
		}
	}
	return false
}

// Refusal returns the reason action is refused. ok is false when the action is
// not refused (either declared, or simply unknown and therefore not something
// the doctor may do anyway).
func Refusal(action Action) (reason string, refused bool) {
	reason, ok := RefusedActions[action]
	return reason, ok
}

// ActionList renders the declared actions as a comma-separated list, for the
// policy renderer and the kick.
func ActionList() string {
	out := ""
	for i, action := range DeclaredActions {
		if i > 0 {
			out += ", "
		}
		out += string(action)
	}
	return out
}
