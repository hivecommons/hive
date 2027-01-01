// Package askpolicy is the one place that says whether the hive asks a person
// anything about an issue or a pull request (hivecommons/hive#27691).
//
// The rule: a person is asked for a decision in five cases and no other
// (Decide). Three more things are shown as a plain "Waiting for you" line and
// are not decisions (OwnerWaitOf). Everything else the hive does itself, one
// named step at a time (NextStep), and when its steps are spent the item is
// stuck (StuckOf): the hive's own failure, counted and listed, never a
// question.
//
// The package imports nothing from the hive, so every layer can call it: the
// writer of park labels (github.Client.ParkForPerson), the stage engine, the
// tracker row, the decision endpoints and "Let hive decide". They build Facts
// from what they already hold and read the same Outcome.
package askpolicy

import (
	"strings"
	"time"
)

// ItemKind says whether Facts describe an issue or a pull request.
type ItemKind string

// The two item kinds.
const (
	KindIssue ItemKind = "issue"
	KindPR    ItemKind = "pr"
)

// AskKind is why a person is asked for a decision. The five values below are
// the whole set.
type AskKind string

// The five decisions.
const (
	// AskPRSecurity: a security flag stands on a pull request that is otherwise
	// ready. The Sentinel flag, the sensitive-path decision gate, the hive's
	// security review perspective returning "requires a person"
	// (Settings.SecurityReviewAsks), or a read failure that leaves the hive
	// unable to tell whether the change is security-relevant.
	AskPRSecurity AskKind = "pr-security"
	// AskPRUntrustedAuthor: the author is an outside contributor and the pull
	// request is otherwise ready, or its CI cannot start until a maintainer
	// allows the workflow run (the one case that asks twice). A trusted
	// author's run the hive may not allow asks as AskPRSecurity.
	AskPRUntrustedAuthor AskKind = "pr-untrusted-author"
	// AskIssueTriage: the issue's triage has not been accepted.
	AskIssueTriage AskKind = "issue-triage"
	// AskIssueChoice: the hive proposed options or a recommendation and a
	// choice is owed. A question the hive's review put to the owner on a
	// ready pull request is this ask too (Facts.ReviewOwnerQuestion): the
	// reason is the question.
	AskIssueChoice AskKind = "issue-choice"
	// AskPRHiveMayNotMerge: the pull request is ready and is of a kind the
	// hive may not merge by itself (MergeKind), or stands on a repository
	// the hive may not merge on (PersonMerges).
	AskPRHiveMayNotMerge AskKind = "pr-hive-may-not-merge"
)

// AskKinds is the five decisions in the order the health summary lists them.
var AskKinds = []AskKind{AskPRSecurity, AskPRUntrustedAuthor, AskIssueTriage, AskIssueChoice, AskPRHiveMayNotMerge}

// Ask is a decision a person owes.
type Ask struct {
	Kind AskKind `json:"kind"`
	// Reason is one plain sentence saying why this item asks.
	Reason string `json:"reason"`
	// MergeKind names the kind on an AskPRHiveMayNotMerge.
	MergeKind MergeKind `json:"merge_kind,omitempty"`
	// RunApproval is true on the ask to let CI run: approving allows
	// the workflow run only, and the row asks again when the head is ready.
	RunApproval bool `json:"run_approval,omitempty"`
	// Temporary is true when a trusted author
	// pushed after a person's change request and that person is asked to look
	// again. It is reported as AskPRHiveMayNotMerge with MergeKindChangeRequest.
	Temporary bool `json:"temporary,omitempty"`
	// Review is true when the review's own verdict asks: Reason is then its
	// question, whole, when it recorded one.
	Review bool `json:"review,omitempty"`
}

// MergeKind names a kind of pull request the hive may not merge by itself. The
// constants below are the whole list.
type MergeKind string

// The kinds the hive may not merge by itself.
const (
	MergeKindWorkflowFiles    MergeKind = "workflow-files"
	MergeKindTestsRemoved     MergeKind = "tests-removed"
	MergeKindManualPolicy     MergeKind = "manual-merge-policy"
	MergeKindBranchProtection MergeKind = "branch-protection"
	MergeKindMergeMethod      MergeKind = "merge-method"
	MergeKindAutoMergeOff     MergeKind = "auto-merge-off"
	MergeKindBreakingChange   MergeKind = "breaking-change"
	MergeKindPolicy           MergeKind = "policy"
	MergeKindHumanMergePath   MergeKind = "human-merge-path"
	MergeKindForwardMerge     MergeKind = "forward-merge"
	MergeKindAdoptersFile     MergeKind = "adopters-file"
	MergeKindLevelGate        MergeKind = "level-gate"
	// MergeKindChangeRequest is the temporary kind behind Ask.Temporary.
	MergeKindChangeRequest MergeKind = "standing-change-request"
)

// MergeKinds is the fixed list, in the order the docs give it.
var MergeKinds = []MergeKind{
	MergeKindWorkflowFiles, MergeKindTestsRemoved, MergeKindManualPolicy, MergeKindBranchProtection,
	MergeKindMergeMethod, MergeKindAutoMergeOff, MergeKindBreakingChange, MergeKindPolicy,
	MergeKindHumanMergePath, MergeKindForwardMerge, MergeKindAdoptersFile, MergeKindLevelGate,
	MergeKindChangeRequest,
}

// KnownMergeKind reports whether k is in the fixed list.
func KnownMergeKind(k MergeKind) bool {
	for _, known := range MergeKinds {
		if k == known {
			return true
		}
	}
	return false
}

// OwnerWaitKind is why an item waits for the owner without asking a decision.
type OwnerWaitKind string

// The three plain waits.
const (
	// WaitOwnerQuestion: a contributor asked the owner a direct question.
	WaitOwnerQuestion OwnerWaitKind = "owner-question"
	// WaitPrivateSecurityReport: a security finding is held for private
	// reporting that the hive cannot file itself.
	WaitPrivateSecurityReport OwnerWaitKind = "private-security-report"
	// WaitOwnerOnlyStep: something only a person can physically do.
	WaitOwnerOnlyStep OwnerWaitKind = "owner-only-step"
)

// OwnerWaitKinds is the three plain waits in a fixed order.
var OwnerWaitKinds = []OwnerWaitKind{WaitOwnerQuestion, WaitPrivateSecurityReport, WaitOwnerOnlyStep}

// OwnerWaitPrefix opens the line a plain wait is drawn as.
const OwnerWaitPrefix = "Waiting for you: "

// OwnerWait is a plain "Waiting for you" line: no decide pill, no "Let hive
// decide".
type OwnerWait struct {
	Kind OwnerWaitKind `json:"kind"`
	// What completes OwnerWaitPrefix: "create the signing certificate".
	What string `json:"what"`
	// Link is the comment or page that says more, when there is one.
	Link string `json:"link,omitempty"`
	// Listed: the item is also on the list of what waits on a person, though
	// it offers no decision (Facts.MergeHeld).
	Listed bool `json:"listed,omitempty"`
}

// Line is the whole sentence the row shows.
func (w OwnerWait) Line() string { return OwnerWaitPrefix + strings.TrimSpace(w.What) }

// Trust is what the hive knows about a pull request's author.
type Trust string

// Author trust. The zero value is unknown and is treated as untrusted: the
// hive never merges for an author it cannot place.
const (
	TrustUnknown   Trust = ""
	TrustHive      Trust = "hive"
	TrustTrusted   Trust = "trusted"
	TrustUntrusted Trust = "untrusted"
)

// CIState is the state of the checks on a pull request's head.
type CIState string

// CI states. The zero value is unknown: nothing says the checks on the
// current head are green, so the head is never ready and never "passed".
const (
	CIUnknown   CIState = ""
	CIGreen     CIState = "green"
	CIPending   CIState = "pending"
	CIRed       CIState = "red"
	CICancelled CIState = "cancelled"
)

// Facts is everything the rule reads about one item. A caller fills what it
// knows; a field left zero means "not so", which never produces an ask.
type Facts struct {
	Kind ItemKind
	// Finished: closed or merged. Nothing is asked and nothing is done.
	Finished bool
	// Held: a person put the item on hold (a hold label, a person's own
	// needs-human). It is that person's and reads "Hold"; nothing is asked.
	Held bool

	// --- pull request ---

	Author Trust
	// BotAuthor: a dependency bot or another automation opened it.
	BotAuthor bool
	Draft     bool
	CI        CIState
	// FlakyOnly: every red check is known flaky, cancelled or timed out, or a
	// worker reported that the head needs no change.
	FlakyOnly   bool
	Conflicting bool
	BehindBase  bool
	// BaseRed: the head is red only because its base branch is.
	BaseRed bool
	// SharedCIFailure names a check that fails the same way on several open
	// pull requests at once (SharedCIFailures), when every red check on this
	// head is such a check. "The same way" is the error the annotations
	// print (FailureSignature), not just the check's name: two different
	// errors in one check are two problems. That is one problem, not one per
	// pull request: the head waits for the fix and is never stuck and never
	// an ask for it. SharedCIFixRef is the issue or pull request that tracks
	// the fix.
	SharedCIFailure string
	SharedCIFixRef  string
	SignOffMissing  bool
	// ReviewFinished: the hive's review reached a verdict on this head.
	ReviewFinished bool
	// ChangesRequested: the hive's review asked for changes on this head, and
	// that is its verdict (review.Aggregate): not notes beside a question for
	// a person, and not a request the hive has no fix round left for.
	ChangesRequested bool
	// PersonChangeRequest: a maintainer's change request stands.
	PersonChangeRequest bool
	// PushedSinceChangeRequest: the author pushed after that request.
	PushedSinceChangeRequest bool
	// RequestedChangesChecked means every point has evidence on this head.
	RequestedChangesChecked bool
	// SentinelFlag: the security check's flag, or the sensitive-path decision
	// gate, stands on the pull request. It asks for the owner's security
	// sign-off once the review has passed on this head.
	SentinelFlag bool
	// NoReviewComing: no reviewer will read this head (the hive has none). A
	// security flag then asks without waiting for a review.
	NoReviewComing bool
	// AuthorHold: a trust hold stands on the person behind the work (the
	// reporter-trust hold, a self-authorization hold). It is the
	// outside-contributor ask, and it asks as soon as it stands: nothing is
	// worked on until the owner admits them.
	AuthorHold bool
	// SecurityReviewRequiresPerson: the hive's security review perspective
	// returned "requires a person" on this head.
	SecurityReviewRequiresPerson bool
	// ReviewRequiresPerson: another review perspective returned "requires a
	// person". It is treated as changes requested, with ReviewNote the reason.
	ReviewRequiresPerson bool
	ReviewNote           string
	// ReviewOwnerQuestion is a question the review put to the owner: a policy
	// call no author can answer (the reviewer's decision question). It is a
	// choice the owner owes, shown with the question as its reason, and is
	// never relayed to the pull request's author as a change request.
	ReviewOwnerQuestion string
	// ReviewRiskHigh: the reviewer marked that decision as high risk.
	ReviewRiskHigh bool
	// Unreadable names what the hive could not read after its bounded retries
	// ("the changed files", "the reviews"). With SecurityUnknown, or with a
	// security flag, it is a person's to look at; otherwise it is retried and
	// then stuck.
	Unreadable string
	// SecurityUnknown: the hive cannot tell whether the change is
	// security-relevant (its file list or its review cannot be read at all).
	SecurityUnknown bool
	// WorkflowRunNeedsApproval: CI cannot start until a maintainer allows the
	// workflow run for this author.
	WorkflowRunNeedsApproval bool
	// StuckCheck names the pending checks when every one of them is stuck:
	// nothing on the head is running. StuckCheckRerun: the hive is re-running
	// the stuck job.
	StuckCheck      string
	StuckCheckRerun bool
	// WorkflowRunHeld: GitHub holds the head's workflow runs for approval,
	// whoever is to allow them. WorkflowRunIsPersons: the hive looked and will
	// not allow them itself, or GitHub refused it, so a person must, whoever
	// the author is.
	WorkflowRunHeld      bool
	WorkflowRunIsPersons bool
	// MergeKind is set when the pull request is of a kind the hive may not
	// merge by itself.
	MergeKind MergeKind
	// PersonMerges: the hive may not merge on the pull request's repository —
	// the level in force there is below the one where the hive merges, or the
	// repository's auto-merge switch is off — so a person merges it. No lane
	// says this one: below that level no merge lane runs to give a reason, so
	// the caller states it from the repository's own level and switch. Zero
	// means the hive may merge here.
	PersonMerges bool
	// PersonMergesACMMLevel is the effective level when it prevents auto-merge.
	// Zero means the reason is not known to be the ACMM cap.
	PersonMergesACMMLevel int
	// OwnerApproved: a person already approved this head, so neither the
	// author nor the kind of merge is asked about again.
	OwnerApproved bool
	// Superseded: a merged pull request already did this work.
	Superseded bool
	// MergeHeld is what a person must do about something that holds the pull
	// request and that no push and no step of the hive clears: a failed run
	// the merge gate holds on, a security flag that keeps a fork from being
	// taken over. It asks no decision, and the item is on the list of what
	// waits on a person (OwnerWait.Listed).
	MergeHeld string

	// --- issue ---

	// TriagePending: triage is required here and has not been accepted.
	TriagePending bool
	// Options is how many options the hive proposed; Recommendation is true
	// when it named one of them, or a single course, as its recommendation.
	Options        int
	Recommendation bool
	// ChoiceOwed: nobody has chosen yet.
	ChoiceOwed bool
	// ReservedToMaintainer: policy reserves this decision to a maintainer (a
	// sign-off waiver, branch protection, repository governance) and the hive
	// has not proposed anything yet. The step is to propose, never to ask bare.
	ReservedToMaintainer bool
	// ClaimLapsed: the claim on the issue ran out. ClaimHolderActive: its
	// holder still shows signs of work, so the claim is extended, not released.
	ClaimLapsed       bool
	ClaimHolderActive bool
	// BranchPushedNoPR: a worker pushed a branch for the issue and no pull
	// request exists. That is finished work to surface, not a failure.
	BranchPushedNoPR bool
	// DoneUnverified: a merged pull request may have finished the issue and the
	// hive is still to check it. Nobody is offered it meanwhile.
	DoneUnverified bool
	// NotOffered is why no worker is offered an issue nothing else stands in
	// the way of, "" when it is on offer.
	NotOffered string
	// HasOpenPR: an open pull request covers the issue; the issue follows it.
	HasOpenPR bool
	// OwnOpenPR is the number of the hive's own open pull request that closes
	// the issue, 0 for none. The question, or whatever the hive could not
	// move, belongs on that pull request: the issue neither asks for a choice
	// nor counts as stuck beside it. It never answers a triage ask or a plain
	// wait for the owner.
	OwnOpenPR int

	// --- both ---

	// WorkerFailed: a worker reported that it could not move the item, or that
	// nothing is left for it to change.
	WorkerFailed bool
	// BlockedOn names the issue, pull request or outside event the item waits
	// for; OutsideEvent says it is not something in the tracker.
	BlockedOn    string
	OutsideEvent bool
	// WaitingSince is when the current wait began. Zero means unknown.
	WaitingSince time.Time
	// OwnerQuestion is the link to a contributor's direct question to the owner.
	OwnerQuestion string
	// PrivateSecurityReport: a security finding is held for private reporting.
	PrivateSecurityReport bool
	// OwnerOnlyStep names something only a person can physically do.
	OwnerOnlyStep string
	// Now is the time the facts were read. Zero means time.Now().
	Now time.Time
}

func (f Facts) now() time.Time {
	if f.Now.IsZero() {
		return time.Now()
	}
	return f.Now
}

// Untrusted reports an author the hive may not merge for without a person.
func (f Facts) Untrusted() bool { return f.Author != TrustHive && f.Author != TrustTrusted }

// StandingChangeRequest reports a change request nobody has answered yet: the
// hive's own, or a person's.
func (f Facts) StandingChangeRequest() bool {
	return f.ChangesRequested || f.PersonChangeRequest || (f.ReviewRequiresPerson && strings.TrimSpace(f.ReviewOwnerQuestion) == "")
}

// FixOwed reports a pull request whose current head has to change before
// anybody can decide about it: the hive's review, or a person who may, asked
// for changes and nobody has pushed since. It asks nobody, whatever else
// stands on it; the author or the hive's fixer owes the next commit, and a
// question that was open is asked again once the new head has passed review
// (hivecommons/hive#28794). The board row, its buttons, the "Your turn" count
// and the decision endpoint all read this one answer.
func (f Facts) FixOwed() bool {
	return f.Kind == KindPR && !f.Finished && !f.Superseded &&
		(f.ChangesRequested || f.PersonChangeRequest && !f.PushedSinceChangeRequest)
}

// Ready reports a pull request with nothing mechanical left: not a draft, its
// review finished with no change request standing, CI green, mergeable, signed
// off. Only a ready pull request asks (the workflow-run approval aside).
func (f Facts) Ready() bool {
	return f.Kind == KindPR && !f.Finished && !f.Draft && f.ReviewFinished && !f.StandingChangeRequest() &&
		f.CI == CIGreen && !f.Conflicting && !f.BehindBase && !f.SignOffMissing && !f.Superseded
}

// Settings are the operator's choices the rule reads. The zero value is not
// the default: use DefaultSettings.
type Settings struct {
	// SecurityReviewAsks: the hive's security review perspective returning
	// "requires a person" is a security flag (decisions.one_rule.security_review_asks,
	// default true). Off, it is treated as any other perspective: a send-back.
	SecurityReviewAsks bool
	// DismissStaleChangeRequest: after the per-point check finds every
	// requested change done on a trusted author's pull request, the hive
	// dismisses the stale review (decisions.one_rule.dismiss_stale_change_request).
	// Default false. Dismissal also requires enforce mode and a fresh GitHub read.
	DismissStaleChangeRequest bool
	Limits                    Limits
}

// DefaultSettings is what an unset configuration means.
func DefaultSettings() Settings {
	return Settings{SecurityReviewAsks: true, Limits: DefaultLimits()}
}
