package askpolicy

import (
	"regexp"
	"strings"
)

// The sentences an ask is given. One per case, so every surface words the
// same ask the same way.
const (
	reasonSentinel        = "A security flag stands on this pull request and the review found nothing to change."
	reasonSecurityReview  = "The hive's security review wants a person to look before this merges."
	reasonRiskHigh        = "High risk: "
	reasonUnreadableLead  = "The hive could not read "
	reasonUnreadableTail  = "; a person must look."
	reasonSentinelEarly   = "A security flag stands on this pull request: it needs your security sign-off."
	reasonAuthorHold      = "The person behind this work is not trusted here yet: admit them, or close it?"
	reasonUntrusted       = "An outside contributor wrote this; it passed review and CI and is ready to merge."
	reasonTriage          = "This issue waits for triage to be accepted before any work starts."
	reasonChoice          = "The hive proposed a way forward and needs your choice."
	reasonMayNotMergeLead = "Ready: the hive may not merge this kind ("
	reasonMayNotMergeTail = ")."
	reasonPersonMerges    = "Ready: a person merges it — auto-merge is off for this repository (its setting, or the hive is below ACMM L6)."
	reasonFixPushed       = "A change request stands and the author pushed a fix: look again."
)

// ReasonRunApproval is the question of a pull request whose CI GitHub holds
// until a maintainer allows it.
const ReasonRunApproval = "Allow CI to run on this pull request?"

// Decide is the one place that says whether a person is asked for a decision
// about an item. It returns nil when nobody is asked, with the default
// settings; Settings.Decide is the same under an operator's settings.
//
// No other code may conclude that a person is asked: a producer that thinks
// one is needed states its facts and calls this.
func Decide(f Facts) *Ask { return DefaultSettings().Decide(f) }

// Decide is the rule under s. See the package comment for the cases.
func (s Settings) Decide(f Facts) *Ask {
	if f.Finished || f.Held {
		return nil
	}
	switch f.Kind {
	case KindPR:
		return s.decidePR(f)
	case KindIssue:
		return decideIssue(f)
	}
	return nil
}

func decideIssue(f Facts) *Ask {
	if f.TriagePending {
		return &Ask{Kind: AskIssueTriage, Reason: reasonTriage}
	}
	if f.OwnOpenPR > 0 {
		return nil
	}
	if f.ChoiceOwed && (f.Options > 0 || f.Recommendation) {
		return &Ask{Kind: AskIssueChoice, Reason: reasonChoice}
	}
	return nil
}

// normalise folds the settings into the facts: with security_review_asks off
// the security perspective's verdict is any other perspective's.
func (s Settings) normalise(f Facts) Facts {
	if !s.SecurityReviewAsks && f.SecurityReviewRequiresPerson {
		f.SecurityReviewRequiresPerson, f.ReviewRequiresPerson = false, true
	}
	return f
}

func (s Settings) decidePR(f Facts) *Ask {
	f = s.normalise(f)
	// The one ask ahead of readiness: CI cannot start until a maintainer
	// allows the run. The hive never allows an outside contributor's itself,
	// since the run executes their code; a trusted author's asks only when the
	// hive looked and may not allow it (WorkflowRunIsPersons).
	if f.WorkflowRunNeedsApproval && (f.Untrusted() || f.WorkflowRunIsPersons) && !f.Draft && !f.Superseded {
		kind := AskPRUntrustedAuthor
		if !f.Untrusted() {
			kind = AskPRSecurity
		}
		return &Ask{Kind: kind, Reason: ReasonRunApproval, RunApproval: true}
	}
	if f.AuthorHold && !f.Draft && !f.Superseded {
		return &Ask{Kind: AskPRUntrustedAuthor, Reason: reasonAuthorHold}
	}
	security := f.SentinelFlag || (s.SecurityReviewAsks && f.SecurityReviewRequiresPerson)
	// A read failure the hive cannot rule out as security-relevant is a
	// person's to look at, whatever else is unfinished: it must never slide
	// to a quiet stuck state.
	if what := strings.TrimSpace(f.Unreadable); what != "" && (security || f.SecurityUnknown) {
		return &Ask{Kind: AskPRSecurity, Reason: reasonUnreadableLead + what + reasonUnreadableTail}
	}
	g := f
	question := PlainLogins(strings.TrimSpace(f.ReviewOwnerQuestion))
	// A change request that stands on the current head (the hive's review, any
	// of its perspectives, or a person with write access) answers every open
	// question except the owner's own (question below): the item is the
	// author's or the fixer's, and nobody is asked. A security or trust
	// question that was open is asked again once a new commit has passed
	// review (hivecommons/hive#28794). A person's request the author has
	// pushed past is not standing (fixPushed below).
	if question == "" && (f.ChangesRequested || (f.PersonChangeRequest && !f.PushedSinceChangeRequest)) && !f.Superseded {
		return nil
	}
	if s.SecurityReviewAsks && f.SecurityReviewRequiresPerson {
		// The security perspective's question is the ask, not a change
		// request; a change request beside it was handled above.
		g.ReviewFinished, g.ChangesRequested = true, false
	}
	if question != "" {
		// The review ended on a question for the owner: that is its verdict,
		// and it is not a change the author owes.
		g.ReviewFinished, g.ReviewRequiresPerson, g.ChangesRequested = true, false, false
		if f.ReviewRiskHigh {
			question = reasonRiskHigh + question
		}
	}
	// A person's change request the author has answered with a push no longer
	// holds the head back from being looked at.
	fixPushed := g.PersonChangeRequest && g.PushedSinceChangeRequest
	if fixPushed {
		g.PersonChangeRequest = false
	}
	if !g.Ready() {
		// A security flag is the owner's to sign off as soon as it stands;
		// it does not wait for the head to be ready.
		if f.SentinelFlag && !f.Superseded {
			return &Ask{Kind: AskPRSecurity, Reason: reasonSentinelEarly}
		}
		return nil
	}
	switch {
	case security && question != "":
		return &Ask{Kind: AskPRSecurity, Reason: question, Review: true}
	case security && f.SentinelFlag:
		return &Ask{Kind: AskPRSecurity, Reason: reasonSentinel}
	case security:
		return &Ask{Kind: AskPRSecurity, Reason: reasonSecurityReview, Review: true}
	case question != "":
		// Ahead of the outside-contributor ask: the owner answers the
		// question first, whoever wrote the pull request.
		return &Ask{Kind: AskIssueChoice, Reason: question, Review: true}
	case f.OwnerApproved:
		return nil
	case f.Untrusted():
		return &Ask{Kind: AskPRUntrustedAuthor, Reason: reasonUntrusted}
	case fixPushed && (!s.DismissStaleChangeRequest || !f.RequestedChangesChecked):
		// The reviewer looks again unless the hive can clear the request.
		return &Ask{Kind: AskPRHiveMayNotMerge, Reason: reasonFixPushed, MergeKind: MergeKindChangeRequest, Temporary: true}
	case f.MergeKind != "" && KnownMergeKind(f.MergeKind):
		return &Ask{Kind: AskPRHiveMayNotMerge, Reason: reasonMayNotMergeLead + string(f.MergeKind) + reasonMayNotMergeTail, MergeKind: f.MergeKind}
	case f.PersonMerges:
		// Not a lane's reason: below the level where the hive merges no lane
		// runs to give one, so the caller stated it from the repository's own
		// level and switch. The kind is the one the lane gives where it runs.
		return &Ask{Kind: AskPRHiveMayNotMerge, Reason: reasonPersonMerges, MergeKind: MergeKindAutoMergeOff}
	}
	return nil
}

// OwnerWaitOf reports a plain "Waiting for you" line for an item that asks no
// decision: only a person can do the step, a security finding waits for
// private reporting, or a contributor asked the owner a direct question. nil
// when there is none.
func OwnerWaitOf(f Facts) *OwnerWait {
	if f.Finished || f.Held {
		return nil
	}
	switch {
	case strings.TrimSpace(f.OwnerOnlyStep) != "":
		return &OwnerWait{Kind: WaitOwnerOnlyStep, What: strings.TrimSpace(f.OwnerOnlyStep)}
	case f.PrivateSecurityReport:
		return &OwnerWait{Kind: WaitPrivateSecurityReport, What: "report this security finding privately; the hive cannot file it"}
	case strings.TrimSpace(f.OwnerQuestion) != "":
		return &OwnerWait{Kind: WaitOwnerQuestion, What: "a question for you", Link: strings.TrimSpace(f.OwnerQuestion)}
	}
	return nil
}

// mentionRe matches an at-mention of a login: the sign at the start of the
// text or after anything that is not part of a word, an address or code.
var mentionRe = regexp.MustCompile("(^|[^A-Za-z0-9_`/.@-])@([A-Za-z0-9][A-Za-z0-9-]*)")

// PlainLogins writes every at-mention in text as the bare login. Text the
// hive shows or posts as its own must not notify anybody by accident.
func PlainLogins(text string) string {
	return mentionRe.ReplaceAllString(text, "${1}${2}")
}
