package askpolicy

// The whole set of things a person can do to a row of the activity monitor
// (hivecommons/hive#27691). A row that asks shows two buttons; every row has
// one menu with three entries; nothing else is offered. This file is the one
// place the set is enumerated: the tracker payload carries RowActions for
// each row and the page draws that and nothing of its own.

// RowVerb is one of the five things a person can do to a row.
type RowVerb string

// The five verbs.
const (
	// VerbApprove: "Approve and merge" on a pull request (whatever the ask
	// needs to proceed to its merge), "Approve" on an issue (accept triage, go
	// with the recommendation, or choose among the proposed options).
	VerbApprove RowVerb = "approve"
	// VerbDelegate: "Let hive decide".
	VerbDelegate RowVerb = "delegate"
	// VerbSendBack: "Send back with a note", the one direction verb.
	VerbSendBack RowVerb = "send-back"
	// VerbClose: "Close"; the hive works out the reason.
	VerbClose RowVerb = "close"
	// VerbHold: "Hold", a toggle.
	VerbHold RowVerb = "hold"
)

// The labels the page shows.
const (
	LabelApproveAndMerge = "Approve and merge"
	LabelApprove         = "Approve"
	LabelDelegate        = "Let hive decide"
	LabelSendBack        = "Send back with a note"
	LabelClose           = "Close"
	LabelHold            = "Hold"
	LabelUnblock         = "Unblock"
	// LabelAllowCI is the approve verb on a pull request whose CI is held.
	LabelAllowCI = "Allow CI to run"
)

// RowAction is one button or menu entry.
type RowAction struct {
	Verb  RowVerb `json:"verb"`
	Label string  `json:"label"`
}

// RowActionSet is everything a row offers.
type RowActionSet struct {
	// Buttons are drawn on the row itself, and only on a row that asks.
	Buttons []RowAction `json:"buttons"`
	// Menu is the overflow menu, the same on every row but a blocked issue's,
	// which opens with "Unblock" (WithUnblock).
	Menu []RowAction `json:"menu"`
}

// RowActions is the set for a row of kind, asking or not. It is the only
// constructor of a RowActionSet beside RunApprovalActions.
func RowActions(kind ItemKind, asking bool) RowActionSet {
	set := RowActionSet{
		Buttons: []RowAction{},
		Menu: []RowAction{
			{Verb: VerbSendBack, Label: LabelSendBack},
			{Verb: VerbClose, Label: LabelClose},
			{Verb: VerbHold, Label: LabelHold},
		},
	}
	if !asking {
		return set
	}
	approve := LabelApprove
	if kind == KindPR {
		approve = LabelApproveAndMerge
	}
	set.Buttons = []RowAction{{Verb: VerbApprove, Label: approve}, {Verb: VerbDelegate, Label: LabelDelegate}}
	return set
}

// WithUnblock is the set for an issue that wears `blocked`: the same, with
// "Unblock" first in the menu. It is the approval, which takes the label off.
func (set RowActionSet) WithUnblock() RowActionSet {
	set.Menu = append([]RowAction{{Verb: VerbApprove, Label: LabelUnblock}}, set.Menu...)
	return set
}

// RunApprovalActions is the set of a pull request that asks to let its CI run:
// one button, because the hive already found that it may not answer itself.
func RunApprovalActions() RowActionSet {
	set := RowActions(KindPR, false)
	set.Buttons = []RowAction{{Verb: VerbApprove, Label: LabelAllowCI}}
	return set
}

// Delegable reports whether "Let hive decide" may carry the ask through. A
// security flag and a workflow-run approval are a person's alone: the button
// stays on the row, and the hive answers that it leaves this one to a person.
func Delegable(a *Ask) bool {
	return a != nil && a.Kind != AskPRSecurity && !a.RunApproval
}

// rowActionIDs are the request identifiers each verb may send to the server.
// The server picks among them (stageTrackerVerbAction); the page never does.
var rowActionIDs = map[RowVerb][]string{
	VerbApprove:  {"decide:approve", "decide:queue-merge", "decide:merge-now", "decide:allow-ci", "accept-triage"},
	VerbDelegate: {"decide:delegate"},
	VerbSendBack: {"decide:direction"},
	VerbClose:    {"decide:close-superseded", "decide:close-wontfix", "decide:close-issue"},
	VerbHold:     {"hold", "release"},
}

// RowVerbs is the five verbs in the order they are drawn.
var RowVerbs = []RowVerb{VerbApprove, VerbDelegate, VerbSendBack, VerbClose, VerbHold}

// VerbOf maps a server action identifier to its verb; ok is false for an
// identifier the dashboard no longer offers.
func VerbOf(actionID string) (RowVerb, bool) {
	for _, verb := range RowVerbs {
		for _, id := range rowActionIDs[verb] {
			if id == actionID {
				return verb, true
			}
		}
	}
	return "", false
}

// ActionIDs is the identifiers a verb may send.
func ActionIDs(verb RowVerb) []string {
	return append([]string(nil), rowActionIDs[verb]...)
}

// DeprecatedRowActions are the identifiers the dashboard offered before
// hivecommons/hive#27691 and no longer does. The server endpoints, the API and
// the admin tools still accept them for one release. What replaces each is in
// docs/one-decision-rule.md.
var DeprecatedRowActions = []string{
	"decide:delegate-all", "decide:delegate:rerun", "gate:request-changes", "gate:decide", "gate:confirm-sentinel",
	"decide:close-read", "decide:close-deferred", "decide:adopt", "decide:adopt-now", "decide:reroute",
	"decide:release-queue", "decide:release-filed-for-help", "decide:give-back-to-agents", "claim:release",
	"retry", "needs-human", "sha-waive", "sha-restore", "wf-dispatch", "blocker:handoff", "blocker:recheck",
	"blocker:close-partial", "blocker:patch", "blocker:wait", "open:filed-for-help-setting",
}

// CommentCommands are the commands the hive's help notices list.
var CommentCommands = []string{"/hive approve", "/hive decision <option>", "/hive note <text>", "/hive close", "/hive hold"}

// ChevronWords is every word a row's lit chevron may carry after its stage
// name, besides a progress count in CI and Review ("53/78") and the soak left
// or the train place in the Merge queue ("4m left", "2nd"). A row that needs
// nothing from the owner gives him nothing to read: no clock time, no name,
// no reason. What a row waits for is one sentence on the hover, Outcome.Line.
// "checking" follows the stage while the hive verifies the row
// (hivecommons/hive#27710).
var ChevronWords = []string{"hold", "blocked", "passed", "changes requested", "stuck", "checking", "fix pushed", "waiting", "starting", "quiet", "stalled", "releasing", "fixing", "conflicts", "draft", "fix owed", "held", "testing in batch", "waiting its turn"}

// ChevronStages is every stage name a chevron may read. "PR waiting" and
// "Review waiting" are not stages: a pull request not yet in CI or review is
// "PR in progress".
var ChevronStages = []string{"Open", "Actionable", "Claimed", "PR in progress", "CI", "Review", "Merge queue"}
