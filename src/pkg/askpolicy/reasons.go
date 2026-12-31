package askpolicy

import "strings"

// The lanes, the stage engine and the tracker name why an item stands where
// it does with a reason string. This file says, once, what each reason means
// to the rule: a fact the rule reads. A reason is never itself an ask; only
// Decide turns facts into one.

// reasonEffect is the fact a reason states.
type reasonEffect int

const (
	// effProgress: the reason says nothing a person or a fix lane must act
	// on; the item keeps moving.
	effProgress reasonEffect = iota
	effSecurity
	effUntrusted
	effUnreadableFiles
	effMergeKind
	effOwnerOnly
	effHeld
	effPersonChangeRequest
	effReviewChanges
	effReviewPerson
	effConflict
	effSignOff
	effCIRed
	effBaseRed
	effRunApproval
	effWorkerFailed
	effSuperseded
	effAuthorHold
	// effBlockedOnIssue: the pull request waits for the issue it closes,
	// which itself waits on a person. The issue's row carries that ask; the
	// pull request is not parked and asks nothing of its own.
	effBlockedOnIssue
	// effLinkedIssueHeld: the issue the pull request closes is on hold or
	// blocked. The lanes hold the merge back for it (ReasonParksPR); the pull
	// request itself is not on hold, it waits for that issue.
	effLinkedIssueHeld
	// effMergeHeldOnRun: the merge gate holds the head on a failed run no
	// required check reports. Only a person clears it (Facts.MergeHeld).
	effMergeHeldOnRun
)

// The lane reasons a pull request carries for the open issue it closes
// (prstage.LinkedIssueReasonHoldPrefix and its needs-decision twin), and how
// a wait on that issue is worded.
const (
	reasonLinkedIssueHold     = "linked-issue:hold:"
	reasonLinkedIssueDecision = "linked-issue:needs-decision:"
	linkedIssueWaitLead       = "its issue"
	linkedIssueHeldTail       = ", which is held or blocked"
)

// linkedIssueOf names the issue a linked-issue reason points at: "its issue
// #12", or "its issue" when the reason carries no number.
func linkedIssueOf(reason string) string {
	rest := strings.ToLower(strings.TrimSpace(reason))
	rest = strings.TrimPrefix(strings.TrimPrefix(rest, reasonLinkedIssueDecision), reasonLinkedIssueHold)
	number, _, _ := strings.Cut(strings.TrimPrefix(rest, "#"), ":")
	for _, r := range number {
		if r < '0' || r > '9' {
			return linkedIssueWaitLead
		}
	}
	if number == "" {
		return linkedIssueWaitLead
	}
	return linkedIssueWaitLead + " #" + number
}

type reasonMeaning struct {
	effect reasonEffect
	// merge is the kind on effMergeKind; step is the text on effOwnerOnly.
	merge MergeKind
	step  string
}

// What only a person can do, for the reasons that say so.
const (
	ownerStepAppLogin   = "give the hive's GitHub App a bot login"
	ownerStepReopen     = "close and reopen the pull request: GitHub shows an older commit than its branch has"
	ownerStepForkGuard  = "run the check that is guarded against forks"
	unreadableFilesText = "the changed files"
	// ownerStepFailedRun is followed by the runs the merge gate named.
	ownerStepFailedRun = "re-run the failed workflow run, or push a fix: the merge gate holds this pull request on "
)

// reasonFailedRun opens the merge gate's reason for such a run
// (prstage.CIAwarenessReasonFailedRun): "ci-failed-run:Build=cancelled".
const reasonFailedRun = "ci-failed-run:"

// reasonMeanings maps exact reason strings. The strings are the values of the
// reason constants in pkg/stageengine, pkg/stageengine/prstage and
// pkg/stagelabels; stageengine's tests assert every reason that derives a
// person's stage is in this table or in reasonPrefixes.
var reasonMeanings = map[string]reasonMeaning{
	// Security: the Sentinel flag and the sensitive-path decision gate.
	"sentinel":                           {effect: effSecurity},
	"sentinel-decision":                  {effect: effSecurity},
	"sensitive-path-decision":            {effect: effSecurity},
	"contributor-lane:sentinel-blocked":  {effect: effSecurity},
	"security review routed to a person": {effect: effSecurity},

	// The hive could not read what it must judge.
	"sensitive-path-evidence":         {effect: effUnreadableFiles},
	"human-merge-path-evidence":       {effect: effUnreadableFiles},
	"contributor-lane:files-evidence": {effect: effUnreadableFiles},
	"intent-evidence":                 {effect: effUnreadableFiles},
	// No approving verdict on this head yet: an unfinished review, not a read
	// that failed (hivecommons/hive#27793).
	"contributor-lane:no-verdict": {effect: effProgress},

	// An author the hive may not merge for without a person.
	"author-permission-missing":              {effect: effUntrusted},
	"fork-non-member":                        {effect: effUntrusted},
	"untrusted-author":                       {effect: effUntrusted},
	"untrusted-author-role":                  {effect: effUntrusted},
	"contributor-lane:no-claim":              {effect: effUntrusted},
	"contributor-lane:claim-author-mismatch": {effect: effUntrusted},
	"contributor-lane:claim-other-hive":      {effect: effUntrusted},
	"contributor-lane:no-linked-issue":       {effect: effUntrusted},
	"contributor-lane:claim-tier-untrusted":  {effect: effUntrusted},
	"contributor-lane:claim-unverified":      {effect: effUntrusted},
	"contributor-lane:author-association":    {effect: effUntrusted},
	"contributor-lane:operator-approval":     {effect: effUntrusted},
	"contributor-lane:decision-requested":    {effect: effReviewPerson},
	"reviewer-deferred":                      {effect: effReviewPerson},
	"reviewer-verdict:requires_human":        {effect: effReviewPerson},
	"reviewer-verdict:changes_requested":     {effect: effReviewChanges},
	"changes-requested":                      {effect: effReviewChanges},
	"contributor-lane:changes-requested":     {effect: effReviewChanges},
	"decision-answered":                      {effect: effReviewChanges},
	"human-changes-requested":                {effect: effPersonChangeRequest},
	"unresolved-review-threads":              {effect: effPersonChangeRequest},
	"merge-refused:review-required":          {effect: effMergeKind, merge: MergeKindBranchProtection},
	"branch-protection":                      {effect: effMergeKind, merge: MergeKindBranchProtection},
	"merge-refused:method-not-allowed":       {effect: effMergeKind, merge: MergeKindMergeMethod},
	"native-merge-queue-method":              {effect: effMergeKind, merge: MergeKindMergeMethod},
	"merge-method":                           {effect: effMergeKind, merge: MergeKindMergeMethod},
	"auto-merge-off":                         {effect: effMergeKind, merge: MergeKindAutoMergeOff},
	"manual-merge-policy":                    {effect: effMergeKind, merge: MergeKindManualPolicy},
	"breaking-change":                        {effect: effMergeKind, merge: MergeKindBreakingChange},
	"human-merge-path":                       {effect: effMergeKind, merge: MergeKindHumanMergePath},
	"adopters-file-decision":                 {effect: effMergeKind, merge: MergeKindAdoptersFile},
	"human-merge-required":                   {effect: effMergeKind, merge: MergeKindHumanMergePath},
	"contributor-lane:workflow-path":         {effect: effMergeKind, merge: MergeKindWorkflowFiles},
	"workflow-permission":                    {effect: effMergeKind, merge: MergeKindWorkflowFiles},
	"fork-workflow-update":                   {effect: effMergeKind, merge: MergeKindWorkflowFiles},
	"workflow-files":                         {effect: effMergeKind, merge: MergeKindWorkflowFiles},
	"contributor-lane:tests-removed":         {effect: effMergeKind, merge: MergeKindTestsRemoved},
	"tests-removed":                          {effect: effMergeKind, merge: MergeKindTestsRemoved},
	"policy":                                 {effect: effMergeKind, merge: MergeKindPolicy},
	"intent-unauthorized":                    {effect: effMergeKind, merge: MergeKindPolicy},
	"unauthorized":                           {effect: effMergeKind, merge: MergeKindPolicy},
	"approval-desk-withheld":                 {effect: effMergeKind, merge: MergeKindPolicy},
	"exempt-label":                           {effect: effMergeKind, merge: MergeKindPolicy},
	"person-pr-base":                         {effect: effMergeKind, merge: MergeKindPolicy},
	"contributor-lane:no-reviewer":           {effect: effMergeKind, merge: MergeKindPolicy},
	"contributor-lane:review-off":            {effect: effMergeKind, merge: MergeKindPolicy},
	"level-gate":                             {effect: effMergeKind, merge: MergeKindLevelGate},
	"no-app-bot-login":                       {effect: effOwnerOnly, step: ownerStepAppLogin},
	"contributor-lane:no-app-bot-login":      {effect: effOwnerOnly, step: ownerStepAppLogin},
	"pr-head-out-of-sync":                    {effect: effOwnerOnly, step: ownerStepReopen},
	"label:needs-human":                      {effect: effHeld},
	"label:hold":                             {effect: effHeld},
	"held":                                   {effect: effHeld},
	"label:blocked":                          {effect: effProgress},
	"conflicting":                            {effect: effConflict},
	"not-mergeable":                          {effect: effConflict},
	"label:needs-rebase":                     {effect: effConflict},
	"rebase-failed-twice":                    {effect: effConflict},
	"fork-not-editable":                      {effect: effConflict},
	"dco-missing":                            {effect: effSignOff},
	"contributor-lane:no_dco":                {effect: effSignOff},
	"hive-signoff-attribution":               {effect: effSignOff},
	"native-merge-queue-rejected-repeatedly": {effect: effCIRed},
	"superseded-by-merge":                    {effect: effSuperseded},
	"self-authored:already-landed":           {effect: effSuperseded},
	"adoption-child-closed-twice":            {effect: effWorkerFailed},
	"adoption-copy-failed":                   {effect: effWorkerFailed},
	"adoption-fixer-reverts-pr":              {effect: effWorkerFailed},
	"bot-author:finding":                     {effect: effReviewChanges},
	"draft-idle":                             {effect: effProgress},
	"contributor-lane:reporter-trust-hold":   {effect: effAuthorHold},
	"self-authorization-hold-released":       {effect: effAuthorHold},
	"author-replied-after-nudge":             {effect: effProgress},
	"contributor-lane:adopted-by-hive":       {effect: effProgress},
	"contributor-lane:soaking":               {effect: effProgress},
	"mergeable-unknown":                      {effect: effProgress},
}

// reasonPrefixes maps reasons that carry a detail after a fixed prefix. The
// longest matching prefix wins.
var reasonPrefixes = []struct {
	prefix  string
	meaning reasonMeaning
}{
	{"workflow-approval-required:", reasonMeaning{effect: effRunApproval}},
	{"ci-rerun-exhausted:", reasonMeaning{effect: effCIRed}},
	{"ci-rerun-cancelled:", reasonMeaning{effect: effCIRed}},
	{"ci-rerun:", reasonMeaning{effect: effProgress}},
	{reasonFailedRun, reasonMeaning{effect: effMergeHeldOnRun}},
	{"fixer-exhausted:", reasonMeaning{effect: effWorkerFailed}},
	{"adoption-stalled:", reasonMeaning{effect: effWorkerFailed}},
	{"hive-superseder-hard-stop:", reasonMeaning{effect: effWorkerFailed}},
	{"hive-superseder:", reasonMeaning{effect: effReviewChanges}},
	{"fork-guard:", reasonMeaning{effect: effOwnerOnly, step: ownerStepForkGuard}},
	{"filed-for-help:", reasonMeaning{effect: effProgress}},
	{"base-branch-red:", reasonMeaning{effect: effBaseRed}},
	{"base-refresh:", reasonMeaning{effect: effProgress}},
	{"optional-check-failing:", reasonMeaning{effect: effProgress}},
	{"shared-ci-incident:", reasonMeaning{effect: effBaseRed}},
	{"bot-author:optional-red:", reasonMeaning{effect: effProgress}},
	{"re-authoring:", reasonMeaning{effect: effProgress}},
	{"unauthorized:", reasonMeaning{effect: effMergeKind, merge: MergeKindPolicy}},
	{"merge-hold:", reasonMeaning{effect: effHeld}},
	// The issue the pull request closes is on hold: the pull request waits
	// for it, and is not on hold itself.
	{reasonLinkedIssueHold, reasonMeaning{effect: effLinkedIssueHeld}},
	// The issue it closes waits on a person: the pull request waits on the
	// issue, and the ask is the issue's.
	{reasonLinkedIssueDecision, reasonMeaning{effect: effBlockedOnIssue}},
	// A head that owes a review verdict, or whose verdict is not in yet, is
	// an unfinished review: the hive's own work, never a person's.
	{"review-gate:no-review-bundle", reasonMeaning{effect: effProgress}},
	{"review-gate:awaiting-review-approval", reasonMeaning{effect: effProgress}},
	{"excluded-label:", reasonMeaning{effect: effHeld}},
	{"release-hold", reasonMeaning{effect: effProgress}},
	{"review-gate:", reasonMeaning{effect: effReviewPerson}},
	{"reviewer-verdict:requires_human:", reasonMeaning{effect: effReviewPerson}},
	{"native-merge-queue", reasonMeaning{effect: effProgress}},
	{"train-pr", reasonMeaning{effect: effProgress}},
}

func meaningOf(reason string) (reasonMeaning, bool) {
	reason = strings.ToLower(strings.TrimSpace(reason))
	if reason == "" {
		return reasonMeaning{}, false
	}
	if m, ok := reasonMeanings[reason]; ok {
		return m, true
	}
	best, found := reasonMeaning{}, false
	bestLen := 0
	for _, p := range reasonPrefixes {
		if strings.HasPrefix(reason, p.prefix) && len(p.prefix) > bestLen {
			best, found, bestLen = p.meaning, true, len(p.prefix)
		}
	}
	return best, found
}

// ReasonKnown reports whether the rule knows what reason means. An unknown
// reason states nothing: the item keeps moving, and is never parked for it.
func ReasonKnown(reason string) bool {
	_, ok := meaningOf(reason)
	return ok
}

// ApplyReason states in f the fact a lane or stage reason carries, and
// returns the result. It only ever adds what the reason says; a caller's own
// facts are kept. An unknown or empty reason changes nothing.
func ApplyReason(f Facts, reason string) Facts {
	m, ok := meaningOf(reason)
	if !ok {
		return f
	}
	switch m.effect {
	case effSecurity:
		f.SentinelFlag = true
	case effUntrusted:
		if f.Author != TrustHive && f.Author != TrustTrusted {
			f.Author = TrustUntrusted
		}
	case effUnreadableFiles:
		f.Unreadable, f.SecurityUnknown = unreadableFilesText, true
	case effMergeKind:
		if f.MergeKind == "" {
			f.MergeKind = m.merge
		}
	case effOwnerOnly:
		if strings.TrimSpace(f.OwnerOnlyStep) == "" {
			f.OwnerOnlyStep = m.step
		}
	case effHeld:
		f.Held = true
	case effPersonChangeRequest:
		f.PersonChangeRequest = true
	case effReviewChanges:
		f.ChangesRequested = true
	case effReviewPerson:
		if !f.SecurityReviewRequiresPerson {
			f.ReviewRequiresPerson = true
		}
	case effConflict:
		f.Conflicting = true
	case effSignOff:
		f.SignOffMissing = true
	case effCIRed:
		f.CI = CIRed
	case effBaseRed:
		f.BaseRed = true
	case effRunApproval:
		f.WorkflowRunNeedsApproval = true
	case effWorkerFailed:
		f.WorkerFailed = true
	case effSuperseded:
		f.Superseded = true
	case effAuthorHold:
		f.AuthorHold = true
	case effBlockedOnIssue:
		if strings.TrimSpace(f.BlockedOn) == "" {
			f.BlockedOn = linkedIssueOf(reason)
		}
	case effLinkedIssueHeld:
		if strings.TrimSpace(f.BlockedOn) == "" {
			f.BlockedOn = linkedIssueOf(reason) + linkedIssueHeldTail
		}
	case effMergeHeldOnRun:
		if runs := strings.TrimSpace(strings.TrimSpace(reason)[len(reasonFailedRun):]); runs != "" && strings.TrimSpace(f.MergeHeld) == "" {
			f.MergeHeld = ownerStepFailedRun + runs
		}
	}
	return f
}

// ReasonUntrustedAuthor reports a lane reason that says the hive may not
// merge for this author without a person. No push clears it.
func ReasonUntrustedAuthor(reason string) bool {
	m, ok := meaningOf(reason)
	return ok && m.effect == effUntrusted
}

// ReasonParksPR reports whether a lane reason may stand as a person's stage
// on a pull request at all: it states a fact one of the asks or plain waits
// is made of. The stage engine reads it so a reason that is only ever the
// hive's own work (a red check, a conflict, a spent retry) derives a fix or
// progress stage, never the decision stage.
func ReasonParksPR(reason string) bool {
	m, ok := meaningOf(reason)
	if !ok {
		return false
	}
	switch m.effect {
	case effSecurity, effUntrusted, effUnreadableFiles, effMergeKind, effOwnerOnly, effHeld, effLinkedIssueHeld, effPersonChangeRequest, effRunApproval, effAuthorHold:
		return true
	}
	return false
}
