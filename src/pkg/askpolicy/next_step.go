package askpolicy

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// StepKind names an automatic step. The constants below are the whole set.
type StepKind string

// The automatic steps.
const (
	// StepNone: no step applies. With an unfinished item it means stuck.
	StepNone StepKind = ""
	// StepRerunCI re-runs failed, cancelled or timed-out checks on the head.
	StepRerunCI StepKind = "rerun-ci"
	// StepRebase updates the head onto its base, or asks its fix lane to.
	StepRebase StepKind = "rebase"
	// StepAskAuthor tells the author (never the owner) what the head needs.
	StepAskAuthor StepKind = "ask-author"
	// StepSendToFixLane hands the pull request to the hive's fix lane.
	StepSendToFixLane StepKind = "send-to-fix-lane"
	// StepAdopt takes a contributor's stalled pull request over.
	StepAdopt StepKind = "adopt"
	// StepRedispatch offers the item to a worker again.
	StepRedispatch StepKind = "redispatch"
	// StepReleaseClaim releases a claim whose holder shows no work.
	StepReleaseClaim StepKind = "release-claim"
	// StepExtendClaim keeps a claim whose holder still shows signs of work.
	StepExtendClaim StepKind = "extend-claim"
	// StepOpenPRFromBranch opens the pull request for a branch a worker
	// pushed, or grants the claim again to that worker so it can.
	StepOpenPRFromBranch StepKind = "open-pr-from-branch"
	// StepRecheckDependency looks again at what a wait depends on, then
	// closes or re-plans.
	StepRecheckDependency StepKind = "recheck-dependency"
	// StepCheckRequestedChanges checks each point of a change request against
	// the author's push.
	StepCheckRequestedChanges StepKind = "check-requested-changes"
	// StepDismissStaleReview clears a verified request on a trusted head.
	StepDismissStaleReview StepKind = "dismiss-stale-review"
	// StepProposeChoice turns a decision policy reserves to a maintainer into
	// a proposal with a recommendation.
	StepProposeChoice StepKind = "propose-choice"
	// StepCloseSuperseded closes a pull request a merged one replaced.
	StepCloseSuperseded StepKind = "close-superseded"
	// StepRetryRead reads again something that could not be read.
	StepRetryRead StepKind = "retry-read"
	// StepMerge: nothing stands between the head and its merge but its turn.
	StepMerge StepKind = "merge"
	// StepDispatch: the issue is on offer to workers.
	StepDispatch StepKind = "dispatch"
	// StepWait waits for something named, until a time when there is one.
	StepWait StepKind = "wait"
	// StepEscalate hands the item to the adjudicator before it counts as stuck.
	StepEscalate StepKind = "escalate-to-adjudicator"
)

// StepKinds is the closed set, StepNone aside.
var StepKinds = []StepKind{
	StepRerunCI, StepRebase, StepAskAuthor, StepSendToFixLane, StepAdopt, StepRedispatch, StepReleaseClaim,
	StepExtendClaim, StepOpenPRFromBranch, StepRecheckDependency, StepCheckRequestedChanges, StepDismissStaleReview, StepProposeChoice,
	StepCloseSuperseded, StepRetryRead, StepMerge, StepDispatch, StepWait, StepEscalate,
}

// Default bounds (decisions.one_rule.limits).
const (
	DefaultRerunCILimit      = 3
	DefaultRebaseLimit       = 2
	DefaultFixRoundLimit     = 3
	DefaultAskAuthorLimit    = 1
	DefaultAdoptLimit        = 1
	DefaultRedispatchLimit   = 2
	DefaultRetryReadLimit    = 3
	DefaultEscalateLimit     = 1
	DefaultSingleAttempt     = 1
	DefaultBlockerWait       = 14 * 24 * time.Hour
	DefaultOutsideEventWait  = 60 * 24 * time.Hour
	DefaultRecheckDependency = 2
	// DefaultAdjudicatorWait is how long a hand-off to the adjudicator waits
	// for a ruling.
	DefaultAdjudicatorWait = 4 * time.Hour
	// DefaultSharedCIFailureMinPRs is how many open pull requests must fail
	// the same check on their current heads before the failure is one shared
	// problem (decisions.one_rule.limits.shared_ci_failure_min_prs). The
	// window is the open pull requests as they stand: a head that goes green,
	// or is pushed, leaves the count at once.
	DefaultSharedCIFailureMinPRs = 3
)

// Limits bounds each automatic step, per head for a pull request and per
// issue otherwise. A zero field means its default.
type Limits struct {
	RerunCI    int
	Rebase     int
	FixRounds  int
	AskAuthor  int
	Adopt      int
	Redispatch int
	RetryRead  int
	Escalate   int
	// BlockerWait is how long an item waits on a blocker in the tracker,
	// OutsideEventWait on an event outside it, before the dependency is
	// re-checked. RecheckDependency bounds those re-checks.
	BlockerWait       time.Duration
	OutsideEventWait  time.Duration
	RecheckDependency int
	// SharedCIFailureMinPRs is how many open pull requests must fail the same
	// check before it counts as one shared failure.
	SharedCIFailureMinPRs int
}

// DefaultLimits is every bound at its default.
func DefaultLimits() Limits {
	return Limits{
		RerunCI: DefaultRerunCILimit, Rebase: DefaultRebaseLimit, FixRounds: DefaultFixRoundLimit,
		AskAuthor: DefaultAskAuthorLimit, Adopt: DefaultAdoptLimit, Redispatch: DefaultRedispatchLimit,
		RetryRead: DefaultRetryReadLimit, Escalate: DefaultEscalateLimit,
		BlockerWait: DefaultBlockerWait, OutsideEventWait: DefaultOutsideEventWait, RecheckDependency: DefaultRecheckDependency,
		SharedCIFailureMinPRs: DefaultSharedCIFailureMinPRs,
	}
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// Of is the bound of one step; unbounded reports whether it has none.
func (l Limits) Of(k StepKind) (limit int, unbounded bool) {
	switch k {
	case StepRerunCI:
		return orDefault(l.RerunCI, DefaultRerunCILimit), false
	case StepRebase:
		return orDefault(l.Rebase, DefaultRebaseLimit), false
	case StepSendToFixLane:
		return orDefault(l.FixRounds, DefaultFixRoundLimit), false
	case StepAskAuthor:
		return orDefault(l.AskAuthor, DefaultAskAuthorLimit), false
	case StepAdopt:
		return orDefault(l.Adopt, DefaultAdoptLimit), false
	case StepRedispatch:
		return orDefault(l.Redispatch, DefaultRedispatchLimit), false
	case StepRetryRead:
		return orDefault(l.RetryRead, DefaultRetryReadLimit), false
	case StepEscalate:
		return orDefault(l.Escalate, DefaultEscalateLimit), false
	case StepRecheckDependency:
		return orDefault(l.RecheckDependency, DefaultRecheckDependency), false
	case StepReleaseClaim, StepOpenPRFromBranch, StepCheckRequestedChanges, StepDismissStaleReview, StepProposeChoice, StepCloseSuperseded:
		return DefaultSingleAttempt, false
	}
	// A wait, the merge queue, an offer to workers and a claim extension end
	// on their own; they are not attempts.
	return 0, true
}

func (l Limits) blockerWait(outside bool) time.Duration {
	if outside {
		if l.OutsideEventWait > 0 {
			return l.OutsideEventWait
		}
		return DefaultOutsideEventWait
	}
	if l.BlockerWait > 0 {
		return l.BlockerWait
	}
	return DefaultBlockerWait
}

// Tried is how many times each step was taken on the item's current head (a
// pull request) or since its last change by a person (an issue).
type Tried map[StepKind]int

// stepsSpentCount is the count StepsSpent gives each step: past any bound an
// operator can configure.
const stepsSpentCount = 1 << 20

// StepsSpent is the Tried of a producer that exists because the hive's own
// steps ran out (a retry budget, a fix-cycle cap, a stall clock): every step
// but the hand-off to the adjudicator is past its bound, so the item's next
// step is that hand-off and, after it, the stuck state.
func StepsSpent() Tried {
	tried := Tried{}
	for _, k := range StepKinds {
		if k != StepEscalate {
			tried[k] = stepsSpentCount
		}
	}
	return tried
}

// Step is the next automatic step.
type Step struct {
	Kind StepKind `json:"kind"`
	// Why is the obstacle the step answers, in a few plain words: "CI is red".
	Why string `json:"why,omitempty"`
	// Until is when a wait ends by itself, when the hive knows.
	Until *time.Time `json:"until,omitempty"`
}

// The obstacles, worded once.
const (
	whySuperseded     = "a merged pull request replaced it"
	whyUnreadable     = "the hive could not read "
	whyRunHeld        = "GitHub holds the CI runs until the hive or a maintainer allows them"
	whyRunApproval    = "CI waits for a maintainer to allow the run"
	whyConflict       = "it conflicts with its base branch"
	whyBehind         = "its base branch moved"
	whySignOff        = "a commit lacks its sign-off"
	whyCIRed          = "CI is red"
	whyCIFlaky        = "a check failed without a change being needed"
	whyBaseRed        = "its base branch is red"
	whySharedCI       = "waiting for the CI fix: the same check fails on several pull requests: "
	whyCIRunning      = "CI is running"
	whyCIStuck        = "a check is stuck, not running: "
	whyCIStuckRerun   = "; the hive re-runs its job"
	whyCIStuckWait    = "; only a re-run of it finishes it"
	whyCIChecking     = "the hive is checking CI on this head"
	whyChangesHive    = "the review asked for changes"
	whyChangesPerson  = "a maintainer asked for changes"
	whyChangesPushed  = "the author pushed after a change request"
	whyReviewPerson   = "a reviewer wants this changed"
	whyReviewRunning  = "the review is not finished"
	whyDraft          = "it is a draft its author has not marked ready"
	whyReady          = "it is ready"
	whyBlocked        = "it waits on "
	whyBlockedOverdue = "its wait ran past the limit: "
	whyReserved       = "policy reserves this decision to a maintainer"
	whyBranchNoPR     = "a finished branch has no pull request"
	whyClaimLapsed    = "its claim lapsed"
	whyClaimActive    = "its claim lapsed while the holder is working"
	whyWorkerFailed   = "a worker could not move it"
	whyCoveredByPR    = "an open pull request covers it"
	whyOwnOpenPR      = "the hive's own open pull request covers it: #"
	whyOnOffer        = "it is on offer to workers"
	whyDoneUnverified = "the hive is checking whether a merged pull request finished it"
)

// obstacle is what stands in the item's way and the steps that answer it, in
// the order they are tried.
type obstacle struct {
	why   string
	steps []StepKind
	until *time.Time
}

// obstacleOf names the first thing in the item's way. The order is the order
// the hive clears things in: what makes every later step moot comes first.
func (s Settings) obstacleOf(f Facts) obstacle {
	if f.Kind == KindPR {
		return s.obstacleOfPR(f)
	}
	return s.obstacleOfIssue(f)
}

func (s Settings) obstacleOfPR(f Facts) obstacle {
	f = s.normalise(f)
	// Whose head it is decides who fixes it: the hive's own goes to its fix
	// lane; anybody else's author is told first and the hive takes over on
	// the normal clock.
	fix := []StepKind{StepSendToFixLane}
	if f.Author != TrustHive {
		fix = []StepKind{StepAskAuthor, StepAdopt, StepSendToFixLane}
	}
	if f.BotAuthor {
		fix = []StepKind{StepAskAuthor, StepAdopt}
	}
	with := func(first StepKind) []StepKind { return append([]StepKind{first}, fix...) }
	switch {
	case f.Superseded:
		return obstacle{why: whySuperseded, steps: []StepKind{StepCloseSuperseded}}
	case strings.TrimSpace(f.Unreadable) != "":
		return obstacle{why: whyUnreadable + strings.TrimSpace(f.Unreadable), steps: []StepKind{StepRetryRead}}
	case f.Conflicting:
		return obstacle{why: whyConflict, steps: with(StepRebase)}
	case f.SignOffMissing:
		return obstacle{why: whySignOff, steps: fix}
	case strings.TrimSpace(f.SharedCIFailure) != "" && !f.Conflicting && !f.SignOffMissing:
		why := whySharedCI + strings.TrimSpace(f.SharedCIFailure)
		if ref := strings.TrimSpace(f.SharedCIFixRef); ref != "" {
			why += " (" + ref + ")"
		}
		return obstacle{why: why, steps: []StepKind{StepWait}}
	case f.BaseRed:
		// The base-red wait names what tracks the fix the same way the
		// shared-CI wait does, so the row never waits on nothing named.
		why := whyBaseRed
		if ref := strings.TrimSpace(f.SharedCIFixRef); ref != "" {
			why += " (" + ref + ")"
		}
		return obstacle{why: why, steps: []StepKind{StepWait}}
	case (f.CI == CIRed || f.CI == CICancelled) && (f.FlakyOnly || f.CI == CICancelled):
		return obstacle{why: whyCIFlaky, steps: with(StepRerunCI)}
	case f.CI == CIRed:
		return obstacle{why: whyCIRed, steps: fix}
	case f.BehindBase:
		return obstacle{why: whyBehind, steps: with(StepRebase)}
	case f.WorkflowRunHeld && !f.WorkflowRunNeedsApproval:
		return obstacle{why: whyRunHeld, steps: []StepKind{StepWait}}
	case f.CI == CIPending && strings.TrimSpace(f.StuckCheck) != "":
		why := whyCIStuck + strings.TrimSpace(f.StuckCheck)
		if f.StuckCheckRerun {
			return obstacle{why: why + whyCIStuckRerun, steps: []StepKind{StepRerunCI}}
		}
		return obstacle{why: why + whyCIStuckWait, steps: []StepKind{StepWait}}
	case f.CI == CIPending:
		// Checks are running on the head: it is moving, whatever else is
		// owed on it, and it is never stuck while they run.
		return obstacle{why: whyCIRunning, steps: []StepKind{StepWait}}
	case f.PersonChangeRequest && f.PushedSinceChangeRequest && f.RequestedChangesChecked && s.DismissStaleChangeRequest && !f.Untrusted():
		return obstacle{why: "every requested change is done", steps: []StepKind{StepDismissStaleReview}}
	case f.PersonChangeRequest && f.PushedSinceChangeRequest:
		return obstacle{why: whyChangesPushed, steps: []StepKind{StepCheckRequestedChanges}}
	case f.PersonChangeRequest:
		// Wait for the author; the takeover clock is the fix order's.
		return obstacle{why: whyChangesPerson, steps: fix}
	case f.ChangesRequested:
		return obstacle{why: whyChangesHive, steps: fix}
	case f.ReviewRequiresPerson && strings.TrimSpace(f.ReviewOwnerQuestion) == "":
		return obstacle{why: whyReviewPerson, steps: fix}
	case f.Draft:
		return obstacle{why: whyDraft, steps: []StepKind{StepWait}}
	case f.WorkflowRunNeedsApproval:
		return obstacle{why: whyRunApproval, steps: []StepKind{StepWait}}
	case f.CI == CIUnknown:
		// Nothing says the head's checks are green: not known is not passed.
		return obstacle{why: whyCIChecking, steps: []StepKind{StepWait}}
	case f.CI != CIGreen:
		return obstacle{why: whyCIRunning, steps: []StepKind{StepWait}}
	case !f.ReviewFinished:
		return obstacle{why: whyReviewRunning, steps: []StepKind{StepWait}}
	case strings.TrimSpace(f.BlockedOn) != "":
		// Everything on the head is done; the merge waits for the issue the
		// pull request closes, whose own row says what that issue needs.
		return obstacle{why: whyBlocked + strings.TrimSpace(f.BlockedOn), steps: []StepKind{StepWait}}
	}
	return obstacle{why: whyReady, steps: []StepKind{StepMerge}}
}

func (s Settings) obstacleOfIssue(f Facts) obstacle {
	switch {
	case f.OwnOpenPR > 0:
		return obstacle{why: whyOwnOpenPR + strconv.Itoa(f.OwnOpenPR), steps: []StepKind{StepWait}}
	case strings.TrimSpace(f.BlockedOn) != "":
		on := strings.TrimSpace(f.BlockedOn)
		if !f.WaitingSince.IsZero() {
			end := f.WaitingSince.Add(s.Limits.blockerWait(f.OutsideEvent))
			if !f.now().Before(end) {
				return obstacle{why: whyBlockedOverdue + on, steps: []StepKind{StepRecheckDependency}}
			}
			return obstacle{why: whyBlocked + on, steps: []StepKind{StepWait}, until: &end}
		}
		return obstacle{why: whyBlocked + on, steps: []StepKind{StepWait}}
	case f.HasOpenPR:
		return obstacle{why: whyCoveredByPR, steps: []StepKind{StepWait}}
	case f.DoneUnverified:
		return obstacle{why: whyDoneUnverified, steps: []StepKind{StepWait}}
	case f.BranchPushedNoPR:
		// Finished work to surface. Never an offer to close.
		return obstacle{why: whyBranchNoPR, steps: []StepKind{StepOpenPRFromBranch, StepRedispatch}}
	case f.ReservedToMaintainer:
		return obstacle{why: whyReserved, steps: []StepKind{StepProposeChoice}}
	case f.ClaimLapsed && f.ClaimHolderActive:
		return obstacle{why: whyClaimActive, steps: []StepKind{StepExtendClaim}}
	case f.ClaimLapsed:
		return obstacle{why: whyClaimLapsed, steps: []StepKind{StepReleaseClaim, StepRedispatch}}
	case f.WorkerFailed:
		return obstacle{why: whyWorkerFailed, steps: []StepKind{StepRedispatch}}
	}
	if why := strings.TrimSpace(f.NotOffered); why != "" {
		return obstacle{why: why, steps: []StepKind{StepWait}}
	}
	return obstacle{why: whyOnOffer, steps: []StepKind{StepDispatch}}
}

// NextStep names the automatic step for an item that asks nothing and is not
// finished, with the default settings. Settings.NextStep is the same under an
// operator's settings.
func NextStep(f Facts, tried Tried) Step { return DefaultSettings().NextStep(f, tried) }

// NextStep is the first step that answers the item's obstacle and has not
// reached its bound; once all have, the hand-off to the adjudicator; once
// that is spent too, StepNone, which StuckOf reports as stuck. A finished or
// held item, and one that asks or waits for the owner, has no step.
func (s Settings) NextStep(f Facts, tried Tried) Step {
	if f.Finished || f.Held || s.Decide(f) != nil || OwnerWaitOf(f) != nil {
		return Step{}
	}
	o := s.obstacleOf(f)
	for _, k := range o.steps {
		limit, unbounded := s.Limits.Of(k)
		if unbounded || tried[k] < limit {
			return Step{Kind: k, Why: o.why, Until: o.until}
		}
	}
	if limit, _ := s.Limits.Of(StepEscalate); tried[StepEscalate] < limit {
		return Step{Kind: StepEscalate, Why: o.why}
	}
	return Step{Why: o.why}
}

// MergeReady reports whether the hive's own state for an item is "ready":
// nobody is asked a decision, nothing is waited on for the owner or outside
// the tracker, and the merge itself is the only step left. The Activity
// Monitor words this "In the merge queue: it is ready"; the merge-gate
// labelling that puts Prow's `lgtm` and `approved` on a head asks the same
// rule over the facts it has verified, so the row's text and the labelling
// follow one decision (hivecommons/hive#28600). Anything the caller does not
// know is left zero, which never makes an item ready.
func MergeReady(f Facts, tried Tried) bool { return DefaultSettings().MergeReady(f, tried) }

// MergeReady is MergeReady under s. See the package-level function.
func (s Settings) MergeReady(f Facts, tried Tried) bool {
	return s.NextStep(f, tried).Kind == StepMerge
}

// SharedCIFailureCheck is one check red on a head: its name plus the
// signature of the error it printed (FailureSignature over the head's
// failure annotations), "" when no annotation was read for it.
type SharedCIFailureCheck struct {
	Check     string
	Signature string
}

// sharedCIFailureKey is the key one shared group is counted under: the
// check plus the signature of its error. The NUL separator cannot occur in
// a check name, so no check's key is a prefix of another check's key.
func sharedCIFailureKey(check, signature string) string {
	return check + "\x00" + signature
}

// failureSignatureMaxRunes bounds a signature: enough of the message to
// tell two errors apart, not so much that a dumped log gives every head a
// signature of its own.
const failureSignatureMaxRunes = 120

// failureSignatureDigits matches one run of digits, collapsed to a single
// "#" so messages differing only in numbers (shard ids, counts, line
// numbers) share a signature.
var failureSignatureDigits = regexp.MustCompile(`[0-9]+`)

// FailureSignature is the signature of check's error in annotations: the
// first "<check>: <message>" line (a pull request's CIFailureAnnotations)
// without its prefix, lower-cased, runs of digits collapsed to one "#" and
// the length bounded; "" when annotations carry no such line. Two heads
// whose check prints the same message apart from numbers share a
// signature, so one cause is one group however it names itself.
func FailureSignature(check, annotations string) string {
	check = strings.TrimSpace(check)
	if check == "" {
		return ""
	}
	for _, line := range strings.Split(annotations, "\n") {
		msg, ok := strings.CutPrefix(strings.TrimSpace(line), check+": ")
		if !ok {
			continue
		}
		msg = strings.TrimSpace(msg)
		if msg == "" {
			continue
		}
		sig := strings.ToLower(failureSignatureDigits.ReplaceAllString(msg, "#"))
		if runes := []rune(sig); len(runes) > failureSignatureMaxRunes {
			sig = string(runes[:failureSignatureMaxRunes])
		}
		return sig
	}
	return ""
}

// SharedCIFailures finds the checks that fail on several open pull requests
// at once. failing is, per open pull request, the checks red on its current
// head with the signature of each one's error; the answer maps each group
// red on at least min of them (min below 2 means the default) to how many
// pull requests carry it, keyed by check plus signature. A pull request
// whose every red check is in the answer waits for one fix; it is not that
// pull request's failure.
//
// The signature of a failure is the error its annotations print, not just
// the check's name: two different errors in one check are two groups, each
// of which must reach min on its own. A pull request with no signature (no
// annotation was read for the check) counts with the check's largest
// group, which keeps the check-name rule when there is no evidence.
func SharedCIFailures(failing [][]SharedCIFailureCheck, min int) map[string]int {
	if min < 2 {
		min = DefaultSharedCIFailureMinPRs
	}
	// counts[check][signature] = pull requests red on the check with that
	// error.
	counts := map[string]map[string]int{}
	for _, checks := range failing {
		seen := map[string]bool{}
		for _, c := range checks {
			check := strings.TrimSpace(c.Check)
			if check == "" || seen[check] {
				continue
			}
			seen[check] = true
			if counts[check] == nil {
				counts[check] = map[string]int{}
			}
			counts[check][c.Signature]++
		}
	}
	out := map[string]int{}
	for check, bySig := range counts {
		// The largest group: the signature most pull requests print. The
		// smallest signature wins a tie, so the answer is deterministic.
		noSig, best, bestSig := bySig[""], 0, ""
		for _, sig := range slices.Sorted(maps.Keys(bySig)) {
			if sig == "" {
				continue
			}
			if n := bySig[sig]; n > best {
				best, bestSig = n, sig
			}
		}
		if bestSig == "" {
			// No annotation was read on any of them: the check's name is
			// the signature, as it always was.
			if noSig >= min {
				out[sharedCIFailureKey(check, "")] = noSig
			}
			continue
		}
		for _, sig := range slices.Sorted(maps.Keys(bySig)) {
			if sig != "" && bySig[sig] >= min {
				out[sharedCIFailureKey(check, sig)] = bySig[sig]
			}
		}
		// A pull request with no signature counts with the largest group.
		if best+noSig >= min {
			out[sharedCIFailureKey(check, bestSig)] = best + noSig
		}
	}
	return out
}

// OnlySharedCIFailures reports the shared check a head waits for: the
// first, in the order given, when every check red on the head is in
// shared; "" when the head has a red check of its own, or none. Only the
// check's name is returned: the wait a row reads names the check, never
// the error.
func OnlySharedCIFailures(checks []SharedCIFailureCheck, shared map[string]int) string {
	first := ""
	for _, c := range checks {
		check := strings.TrimSpace(c.Check)
		if check == "" {
			continue
		}
		if !sharedCIFailureShared(check, c.Signature, shared) {
			return ""
		}
		if first == "" {
			first = check
		}
	}
	return first
}

// sharedCIFailureShared reports whether one red check with one error
// signature is a shared group: an exact match for the signature or, when
// no annotation was read for it on that head, any group of the check — it
// counts with the check's largest one.
func sharedCIFailureShared(check, signature string, shared map[string]int) bool {
	if signature != "" {
		return shared[sharedCIFailureKey(check, signature)] > 0
	}
	for key, n := range shared {
		if n > 0 && strings.HasPrefix(key, sharedCIFailureKey(check, "")) {
			return true
		}
	}
	return false
}
