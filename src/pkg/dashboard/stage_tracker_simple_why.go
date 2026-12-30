package dashboard

import (
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/askpolicy"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// One grammar for every row that asks (hivecommons/hive#27631).
//
// A row that needs a decision says the same things in the same order whatever
// produced the ask: the pill "You: decide", the lead button ("Approve and
// merge" on a pull request, "Approve" on an issue) and "Let hive decide", and
// one line "Why you: <sentence>". The sentence is one of the templates below,
// picked by what parked the row, never a reviewer's prose and never the
// generic "A person must decide (...)": the whole reason stays in WhyFull, for
// the hover and the opened row. The page draws what this file and
// stageTrackerResolveRow say and words nothing itself; stageTrackerAskOffGrammar
// counts every row that does not fit.

// simpleWhyMax is the longest "Why you" sentence, in characters.
const simpleWhyMax = 90

// The "Why you" templates. A %s is the one thing the sentence names.
const (
	simpleWhySecurityPath  = "Security sign-off: the change touches "
	simpleWhySecurity      = "Security sign-off: the review found nothing to change."
	simpleWhySecurityEarly = "Security sign-off: a security flag stands, and the review is not finished."
	simpleWhyReviewerOn    = "The reviewer wants your sign-off on "
	simpleWhyReviewer      = "The reviewer wants your sign-off."
	simpleWhyRedChecks     = "Workers could not get CI green: "
	simpleWhyRed           = "Workers could not get CI green."
	simpleWhyConflict      = "It conflicts with its base branch and nobody is offered the rebase."
	simpleWhyWorker        = "A worker could not finish this and left a note."
	simpleWhyOptions       = "The issue needs a choice between options."
	simpleWhyIssueParked   = "The issue is parked for your direction."
	simpleWhyOffline       = "The contributor is offline and nobody else will fix it."
	simpleWhyOldRequest    = "A change request stands and the author pushed a fix: look again."
	simpleWhyLinkedHold    = "The issue it closes is on hold: #"
	simpleWhyLinkedPark    = "The issue it works on waits for a decision: #"
	simpleWhyNeedsHuman    = "It is marked needs-human."
	simpleWhyGuardMarked   = "The hive's loop guard marked it needs-human: workers could not move it."
	simpleWhyHiveMarked    = "One of the hive's agents marked it needs-human."
	simpleWhyHandedOff     = "The hive's adjudicator handed it to a person."
	simpleWhyMarkedTail    = " marked it needs-human."
	simpleWhySignOff       = "The commit sign-off check needs your call."
	simpleWhyNoVerdict     = "The review left no verdict the hive can use."
	simpleWhyFiledForHelp  = "Its issue was filed for outside help."
	simpleWhyLane          = "The hive may not merge this one by itself."
	simpleWhySuperseded    = "A merged pull request replaced this one."
	simpleWhyFinishedChild = "Every part of it is done: close it?"
	simpleWhyLikelyDone    = "A merged pull request may have finished this: close it, or say what is left."
	simpleWhyVerifiedDone  = "The hive verified this is done but could not close it: close it?"
	simpleWhyParkedBare    = "It is parked and no reason was recorded: approve it, or send it back."
	simpleWhyApproveAuthor = ": approve it to merge."
	simpleWhyParkedAs      = "Nothing says what this needs. It was parked as "
)

// The stage reasons the templates are keyed by, beside the ones other packages
// already name.
const (
	simpleReasonNeedsHumanLabel = "label:needs-human"
	simpleReasonSignOff         = "hive-signoff-attribution"
	simpleReasonReviewGate      = "review-gate:"
	simpleReasonContributorLane = "contributor-lane:"
	// The reasons of the asks that confirm a done issue
	// (decisionForVerifyClose, decisionForLikelyDoneIssue): whose label the
	// row carries names the ask (hivecommons/hive#27810).
	simpleReasonVerifyClose = "label:" + ghpkg.VerifyCloseLabel
	simpleReasonLikelyDone  = "label:" + ownershipLabelLikelyDone
	simpleReasonAlreadyDone = "label:" + ownershipLabelAlreadyDone
	simpleReasonCoveredByPR = "label:" + ownershipLabelCoveredByPR
)

// stageTrackerShortWhys gives every row that asks its template sentence and
// keeps the whole reason in WhyFull. An issue that speaks for its pull request
// takes the pull request's sentence. A row the hive already answered keeps
// the answer, which stands beside its pill.
func stageTrackerShortWhys(items []StageTrackerItem) {
	prs := map[string]*StageTrackerItem{}
	for i := range items {
		if items[i].Kind == "pr" {
			prs[items[i].Repo+"#"+strconv.Itoa(items[i].Number)] = &items[i]
		}
	}
	for i := range items {
		it := &items[i]
		s := it.Simple
		if s == nil || !simpleAsksInGrammar(*s) {
			continue
		}
		subject := it
		if it.Kind == "issue" && s.PR != 0 && !s.Own {
			if pr := prs[it.Repo+"#"+strconv.Itoa(s.PR)]; pr != nil {
				subject = pr
			}
		}
		short := simpleWhySentence(*subject, *s)
		if short == "" {
			// Every ask says what it asks (hivecommons/hive#27810). This one
			// cannot, which is the hive's failure and not a question.
			stageTrackerSetRowFromOutcome(s, askpolicy.Outcome{State: askpolicy.StateStuck, Stuck: &askpolicy.Stuck{Obstacle: simpleWhyUnsaid}})
			continue
		}
		if full := strings.TrimSpace(s.Why); full != short {
			s.WhyFull = full
		}
		s.Why = short
	}
}

// simpleAsksInGrammar reports a row that asks with the pill and its buttons:
// not one the hive already answered, whose answer stands beside the pill with
// the owner's own moves.
func simpleAsksInGrammar(s StageTrackerSimple) bool {
	return s.NeedsDecision && s.Marker == "" && s.Answer == ""
}

// wholeWhy is the row's whole reason: what Why read before its template took
// its place.
func (s StageTrackerSimple) wholeWhy() string {
	if s.WhyFull != "" {
		return s.WhyFull
	}
	return s.Why
}

// simpleWhySentence picks the template for what parked the row. it is the item
// the row speaks for.
func simpleWhySentence(it StageTrackerItem, s StageTrackerSimple) string {
	reason := strings.ToLower(strings.TrimSpace(it.Reason))
	if d := it.DecisionNeeded; d != nil && strings.TrimSpace(d.BlockerReason) != "" {
		reason = strings.ToLower(strings.TrimSpace(d.BlockerReason))
	}
	review := StageTrackerActivity{}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) {
		review = *it.ReviewActivity
	}
	switch {
	case s.Approve == decisionActionAllowCI:
		return askpolicy.ReasonRunApproval
	case s.ruleAsk != "":
		return simpleWhyCut(s.ruleAsk)
	case s.Fact == simpleFactFixPushed:
		return simpleWhyOldRequest
	case s.Blocked:
		// What it waits for is a sentence the hive wrote
		// (github.BlockedSentence, the owner's recorded step): kept, and cut
		// at a word when it is longer than the line.
		return simpleWhyCut(s.Why)
	case stageTrackerSupersededAsks(it):
		return simpleWhySuperseded
	case stageTrackerFinishedParent(it):
		return simpleWhyFinishedChild
	case strings.HasPrefix(s.Why, simpleRedLead):
		ci := StageTrackerActivity{}
		if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
			ci = *it.CIActivity
		}
		if names := stageTrackerRedChecks(ci); len(names) > 0 {
			return simpleWhyNaming(simpleWhyRedChecks, names[0], len(names)-1)
		}
		return simpleWhyRed
	case s.Fact == simpleFactConflicts || s.stuckOn == simpleFactConflicts:
		return simpleWhyConflict
	case s.Security && !(s.reviewAsks && s.Fact == simpleFactChangesRequested):
		for _, d := range it.SentinelDetails {
			if len(d.Paths) > 0 {
				return simpleWhyNaming(simpleWhySecurityPath, path.Clean(d.Paths[0]), len(d.Paths)-1)
			}
		}
		if s.Fact != simpleFactPassed {
			return simpleWhySecurityEarly
		}
		return simpleWhySecurity
	case it.workerFinding != "":
		return simpleWhyWorker
	case s.reviewAsks:
		for _, p := range review.Perspectives {
			if p.Verdict == reviewVerdictRequiresHuman && strings.TrimSpace(p.Name) != "" {
				return simpleWhyNaming(simpleWhyReviewerOn, strings.ReplaceAll(strings.TrimSpace(p.Name), "-", " "), 0)
			}
		}
		return simpleWhyReviewer
	case s.Fact == simpleFactOwnerChooses:
		return simpleWhyOptions
	case it.WaitKind == waitKindReturnedOffline:
		return simpleWhyOffline
	case strings.HasPrefix(reason, stageengineprstage.LinkedIssueReasonHoldPrefix):
		return simpleWhyIssueRef(simpleWhyLinkedHold, reason, stageengineprstage.LinkedIssueReasonHoldPrefix)
	case strings.HasPrefix(reason, stageengineprstage.LinkedIssueReasonNeedsDecisionPrefix):
		return simpleWhyIssueRef(simpleWhyLinkedPark, reason, stageengineprstage.LinkedIssueReasonNeedsDecisionPrefix)
	case strings.HasPrefix(reason, stageengineprstage.FiledForHelpReasonPrefix):
		return simpleWhyFiledForHelp
	case reason == simpleReasonLikelyDone:
		// The likely-done row's own ask: its question is too long for the
		// line, so the template says it and WhyFull keeps the question.
		if it.verifyUnchecked != "" {
			return stageTrackerUncheckedSince(it.verifyUnchecked) + ": is it done?"
		}
		return simpleWhyLikelyDone
	case reason == simpleReasonVerifyClose, reason == simpleReasonAlreadyDone, reason == simpleReasonCoveredByPR:
		return simpleWhyVerifiedDone
	case reason == simpleReasonSignOff:
		return simpleWhySignOff
	case strings.HasPrefix(reason, simpleReasonReviewGate):
		return simpleWhyNoVerdict
	case strings.HasPrefix(reason, simpleReasonContributorLane):
		return simpleWhyLane
	case reason == humanNeedReasonAuthorPermission, reason == humanNeedReasonForkNonMember:
		return simpleWhyAuthor(reason, it.Author)
	case reason == simpleReasonNeedsHumanLabel || it.NeedsHumanWhy != nil && it.NeedsHumanWhy.Source == needsHumanSourceMarker:
		return needsHumanMarkWhy(it)
	case it.Kind == "issue" && it.Stage == trackerNumberIssueDecision:
		return simpleWhyIssueParked
	case s.nextStep != nil:
		// The early-stage rule's own sentence (stage_tracker_next_step.go) is
		// a template already; one too long for the line gives way. It may open
		// with a login, so its case is kept, and a question keeps its mark.
		if own := strings.TrimSuffix(strings.TrimSpace(s.Why), "."); own != "" && utf8.RuneCountInString(own) < simpleWhyMax {
			if strings.HasSuffix(own, "?") {
				return own
			}
			return own + "."
		}
	}
	return simpleWhyOwn(it, s, reason)
}

// simpleWhyUnsaid is the obstacle of a row the hive wanted to ask about without
// knowing what to ask.
const simpleWhyUnsaid = "the hive parked this and recorded no reason"

// simpleAskUnknown is what the resolver says when it found no question. It
// tells the reader nothing, so it is never shown.
const simpleAskUnknown = "The hive asks for your decision"

// simpleWhyOwn is the line of an ask no template fits: the row's own question,
// else the name of what parked it, else "": the hive cannot say what it asks,
// so the row does not ask (stageTrackerShortWhys).
func simpleWhyOwn(it StageTrackerItem, s StageTrackerSimple, reason string) string {
	candidates := []string{s.Why}
	if d := it.DecisionNeeded; d != nil {
		candidates = append(candidates, d.Question)
	}
	for _, text := range candidates {
		text = askpolicy.PlainLogins(strings.Join(strings.Fields(text), " "))
		if text == "" || strings.HasPrefix(text, simpleAskUnknown) || strings.HasPrefix(text, simpleAskGeneric) {
			continue
		}
		// The first sentence, when the whole is longer than the line.
		if at := strings.IndexAny(text, ".?!"); utf8.RuneCountInString(text) > simpleWhyMax && at > 0 && at+1 < len(text) && text[at+1] == ' ' {
			text = text[:at+1]
		}
		if !strings.ContainsAny(text[len(text)-1:], ".?!") && utf8.RuneCountInString(text) < simpleWhyMax {
			text += "."
		}
		return simpleWhyCut(text)
	}
	switch {
	case reason != "":
		return simpleWhyNaming(simpleWhyParkedAs, reason, 0)
	case it.NeedsHuman || stageTrackerStillParked(it):
		// GitHub parks it and no lane moves it until a person does.
		return simpleWhyParkedBare
	}
	return ""
}

// simpleAskGeneric opens the question of a pull request parked for a reason
// the hive has no words for.
const simpleAskGeneric = "A person must decide"

// simpleWhyNaming is a template that names one thing, and how many more there
// are: "Security sign-off: the change touches deploy/job.yaml and 2 more."
// The name is cut, never the sentence around it, so the line always ends whole
// and inside simpleWhyMax.
func simpleWhyNaming(lead, name string, more int) string {
	tail := "."
	if more > 0 {
		tail = " and " + strconv.Itoa(more) + " more."
	}
	room := simpleWhyMax - utf8.RuneCountInString(lead) - utf8.RuneCountInString(tail)
	if runes := []rune(name); len(runes) > room {
		// A path keeps its end, which names the file.
		name = "…" + string(runes[len(runes)-room+1:])
	}
	return lead + name + tail
}

// simpleWhyAuthor is a parked author's line: the sentence the row's tooltip
// already says (stageTrackerUntrustedAuthorWhy), without the "@", and the one
// thing that settles it. A login too long for the line gives way.
func simpleWhyAuthor(reason, author string) string {
	why := askpolicy.PlainLogins(stageTrackerUntrustedAuthorWhy(reason, author)) + simpleWhyApproveAuthor
	if utf8.RuneCountInString(why) > simpleWhyMax {
		author = ""
		why = stageTrackerUntrustedAuthorWhy(reason, author) + simpleWhyApproveAuthor
	}
	if author = strings.TrimSpace(author); author != "" && strings.HasPrefix(why, author) {
		return why
	}
	return strings.ToUpper(why[:1]) + why[1:]
}

// simpleWhyCut is a sentence the hive wrote, cut at a word to simpleWhyMax.
func simpleWhyCut(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= simpleWhyMax {
		return text
	}
	cut := string(runes[:simpleWhyMax-1])
	if at := strings.LastIndex(cut, " "); at > 0 {
		cut = cut[:at]
	}
	return cut + "…"
}

// simpleWhyIssueRef ends a template with the issue number a linked-issue
// reason names (`linked-issue:hold:#551:hold`).
func simpleWhyIssueRef(lead, reason, prefix string) string {
	number, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(reason, prefix), "#"), ":")
	if _, err := strconv.Atoi(number); err != nil {
		return strings.TrimSuffix(strings.TrimSuffix(lead, "#"), ": ") + "."
	}
	return lead + number + "."
}

// The row actions a pull request's lead button may run.
var simpleAskingApprovals = []string{"", decisionActionApprove, decisionActionQueueMerge, decisionActionMergeNow, decisionActionAllowCI}

// The facts on which a head cannot merge.
var simpleUnmergeableFacts = []string{simpleFactRed, simpleFactConflicts, simpleFactChangesRequested}

// stageTrackerAskOffGrammar names what a resolved row says outside the
// grammar. The first four are about a pull request, or an issue row that
// speaks for one: an ask in a state that may not ask, a merge offered on a head
// that cannot merge, a chevron word outside the vocabulary, and (not a fault,
// counted to be seen) a row in the stuck state. The last is about any row that
// asks: a "Why you" that is missing or longer than simpleWhyMax, or a lead
// button that is not an approval.
func stageTrackerAskOffGrammar(it StageTrackerItem) []string {
	s := it.Simple
	if s == nil {
		return nil
	}
	pr := it.Kind == "pr" || s.PR != 0 && !s.Own
	var rules []string
	if pr && (s.Fact == simpleFactAsksPerson || s.Fact == simpleFactNotStarted || s.Fact == simpleFactNotFinished) {
		rules = append(rules, conflictRuleChevronVocabulary)
	}
	if !simpleAsksInGrammar(*s) {
		return rules
	}
	heldCI := s.Stage == simpleStageCI && s.Fact == simpleFactHeld && s.Approve == decisionActionAllowCI
	if it.Kind == "pr" && it.MidFlight != nil && !heldCI {
		rules = append(rules, conflictRuleEndpointRefuses)
	}
	if pr {
		passed := s.Stage == simpleStageReview && (s.Fact == simpleFactPassed || s.Fact == simpleFactFixPushed || s.Fact == simpleFactFiledForHelp)
		stuck := s.Stage == simpleStagePR && s.Fact == simpleFactStuck
		signOff := s.Stage == simpleStageReview && (s.Security || s.reviewAsks)
		if !passed && !stuck && !signOff && !heldCI {
			rules = append(rules, conflictRuleAskOutsideStage)
		}
		if stuck {
			rules = append(rules, conflictRuleStuckNeedsYou)
		}
		if s.Approve != "" && !(s.reviewAsks && s.Fact == simpleFactChangesRequested) && (slices.Contains(simpleUnmergeableFacts, s.Fact) || slices.Contains(simpleUnmergeableFacts, s.stuckOn)) {
			rules = append(rules, conflictRuleApproveUnmergeable)
		}
	}
	if s.NoDelegate && !heldCI && s.Answer == "" && s.nextStep == nil {
		rules = append(rules, conflictRuleAskWithoutDelegate)
	}
	if s.Why == "" || utf8.RuneCountInString(s.Why) > simpleWhyMax || pr && !slices.Contains(simpleAskingApprovals, s.Approve) {
		rules = append(rules, conflictRuleAskOffGrammar)
	}
	return rules
}
