package dashboard

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The fixing lane: pull requests at stage/070-fixing that need remediation,
// offered by the role-work lane (GET /api/contribute/role-work).
//
// Measured live on the hivecommons/hive hub (2026-12-21): twelve pull requests
// sat at 070-fixing — changes requested, merge conflicts, needs-rebase, red
// checks — while GET /api/contribute/role-work?role=scanner answered items: 0
// and every scanner seat (clanker and native) was idle. The scanner lane
// offered ISSUES only: the fix-queue half of clankerFixLaneItems exists, but it
// serves only what the nudge/reroute path happened to enqueue (contribute_
// fixqueue.go), and a PR parked at 070 by the stage engine never enters that
// queue on its own. The lane therefore disagreed with the board, which showed
// twelve rows at "Fixing" with no remediation evidence.
//
// This file is the lane's half of the board's own computation: it reads the
// SAME stage-tracker rows the Activity Monitor draws (contributeTrackerItems,
// the memoised /api/stage-tracker payload), keeps the PR rows at
// trackerNumberFixing, and admits only the ones whose remediation is the
// hive's to do. The same precedent as scanner_lane_eligibility.go: the board
// and the lane must agree, so the lane reads the board's rows rather than a
// second approximation of the stage machine.
//
// The exclusions are the four the stage engine itself refuses to hand a
// fixer, plus the two a worker must never take:
//
//   - infrastructure: a head the hive deferred to an open [shared-ci] incident
//     (the shared FOSSA/license outage class), a base branch that is red, a
//     fork-guard check, or a head whose required check is still running or was
//     never read. Nothing a push to this branch can fix, so offering it costs
//     a worker a whole session (hivecommons/hive#7386 is the same mistake in
//     the CI queue).
//   - a fork branch the hive cannot push: FromFork without
//     maintainer_can_modify. The App token pushes only to the base repository,
//     so the PR can be reviewed and commented on but never repaired by a push.
//   - a human author who is still engaged: a person who pushed the current
//     head (or holds it) is working their own PR; the lane must not race them.
//   - a foreign bot's PR: the bot's next run replaces it, no hive lane pushes
//     to it (stageTrackerBotAuthor, the same rule the 070 caption applies).
//   - an operator hold: the hold is a person's gate a worker must not lift.
//   - a PR something else is remediating NOW: a hive fix kick that is
//     running, a holder the live worker roster reports, a head pushed after
//     the red signal that CI and the re-review have not answered yet, or the
//     hive's own rebase loop while it still has the head. Evidence that
//     somebody ONCE picked the row up (a claim ledger row, a claim comment, a
//     kick history entry) with no live holder behind it is not ownership: the
//     board captions that row "unclaimed", and a lane that kept withholding
//     it would park the PR behind a dead claim for good.
//     The lane's OWN claim is never such evidence: a claimed item stays on the
//     page marked with its holder, exactly as a claimed issue does, so the
//     claim endpoint refuses a second worker by name. That claim is exclusive
//     per PR across every role that reads this lane (fixing_lane_claim.go).

// Item sources the fixing lane tags, on top of clankerLaneSourceFixCI /
// clankerLaneSourceFixReview which the fix-queue half already uses.
const (
	// clankerLaneSourceFixConflict is a PR whose branch conflicts with its
	// base (or wears needs-rebase): the fix is a rebase.
	clankerLaneSourceFixConflict = "fix_conflict"
)

// The lane's own account of a fixing PR's remediation, carried as
// clankerRoleWorkItem.FixReason.
const (
	// fixingReasonChangesRequested: a reviewer's verdict on the current head
	// asked for changes.
	fixingReasonChangesRequested = "changes_requested"
	// fixingReasonConflicting: the branch conflicts with its base, or wears
	// label:needs-rebase.
	fixingReasonConflicting = "conflicting"
	// fixingReasonCheckFailing: a check on the current head is red.
	fixingReasonCheckFailing = "check_failing"
)

// Withheld reason codes for a stage-070 PR the lane does not offer. They are
// NOT the issue admission ladder's codes (contribute_offerability.go): the
// ladder judges issues, this judges a PR's remediation, so each row carries
// its own short phrase and detail rather than borrowing a code whose words
// would be wrong. They ARE part of the one registered withheld vocabulary,
// like the reviewer lane's review_* codes: every code has its operator
// sentence in withheldReasonLabels, its tag in withheldReasonTags and its
// relay key in withheldFilteredKey (contribute_withheld.go,
// contribute_offerability.go), and fixingWithheldReasons lists them so a
// test can hold the registry and this lane together.
const (
	fixingWithheldSharedCI       = "fixing_shared_ci_incident"
	fixingWithheldBaseRed        = "fixing_base_branch_red"
	fixingWithheldInfraGate      = "fixing_infrastructure_gate"
	fixingWithheldCINotReady     = "fixing_ci_not_ready"
	fixingWithheldForkUnpushable = "fixing_fork_not_pushable"
	fixingWithheldAuthorEngaged  = "fixing_author_engaged"
	// fixingWithheldHumanAuthor withholds a stage-070 PR a person opened:
	// the hive does not push to PRs it did not author, so the row waits for
	// the adoption path (stage/074) instead of a lane worker.
	fixingWithheldHumanAuthor = "fixing_human_author"
	fixingWithheldBotAuthor   = "fixing_bot_authored"
	fixingWithheldHeld        = "fixing_held"
	fixingWithheldTaken       = "fixing_already_taken"
	// fixingWithheldNoFixableSignal is a 070 row parked on a reason that names
	// no red a fixer can act on — a bare human changes-requested token, a
	// required-check-never-reported: that is still unread, or prose the lane
	// does not parse. It has no red the lane offers, and dropping it silently
	// left the row in neither items nor withheld, so the lane and the board
	// disagreed about it. The code is deliberately not "maintainer action":
	// the parked reason may be a person's decision or simply unread state.
	fixingWithheldNoFixableSignal = "fixing_no_fixable_signal"
)

// fixingWithheldReasons is every withheld code the fixing lane can emit.
var fixingWithheldReasons = []string{
	fixingWithheldSharedCI, fixingWithheldBaseRed, fixingWithheldInfraGate, fixingWithheldCINotReady,
	fixingWithheldForkUnpushable, fixingWithheldAuthorEngaged, fixingWithheldHumanAuthor, fixingWithheldBotAuthor,
	fixingWithheldHeld, fixingWithheldTaken, fixingWithheldNoFixableSignal,
}

// Length caps for the contributor-influenced text the lane hands a worker.
// Check names (a workflow a contributor's PR can define) and the reviewer
// summary both reach a fixing worker as instructions, so they are bounded and
// stripped of control characters before they leave the hub.
const (
	fixingTextMaxCheckName     = 120
	fixingTextMaxFailingReason = 300
	fixingTextMaxReviewSummary = 400
)

// stageTrackerLaneClaimSource marks the remediation evidence the stage tracker
// derives from a role-work lane claim (stageTrackerLaneClaim). The fixing
// lane keys on it to tell "a worker on THIS lane claims it" (offer it, marked
// with the holder) apart from "a hive fix kick / relay rework / push owns it"
// (do not offer it).
const stageTrackerLaneClaimSource = "role-work-lane"

// fixingLaneVerdict is the fixing lane's decision on one stage-070 row. It is
// pure: every input is the tracker row itself, so the lane and the board read
// the same facts.
type fixingLaneVerdict struct {
	// InLane is true for a row that needs remediation at all. A 070 row with
	// no red signal on its current head is not remediation work.
	InLane bool
	// Offer is true when the lane hands this row to a worker.
	Offer bool

	// Source / FixReason / FailingReason / ReviewSummary / Checks describe
	// what a fixer is being asked to repair.
	Source        string
	FixReason     string
	FailingReason string
	ReviewSummary string
	Checks        []string
	// Conflicting is true when the branch also conflicts with its base, so a
	// fixer knows a rebase is part of the work whatever the primary reason.
	Conflicting bool
	// BranchWritable is whether the hive can push the PR's branch at all.
	BranchWritable bool

	// Withheld is the reason code when InLane but not Offer; WithheldShort /
	// WithheldDetail are the words an operator reads.
	Withheld       string
	WithheldShort  string
	WithheldDetail string
	// TakenBy names the evidence that already owns the row (a hive fix kick,
	// a relay's rework, a pushed head), when that is the reason it is not
	// offered.
	TakenBy string
}

// fixingLaneVerdictFor is the ONE eligibility computation for a stage-070 PR.
// The tracker is the board's own model, so a row the lane offers is a row the
// board draws at 070 "Fixing" with no other owner.
func fixingLaneVerdictFor(it StageTrackerItem) fixingLaneVerdict {
	v := fixingLaneVerdict{BranchWritable: !it.FromFork || it.MaintainerCanModify}
	reason, _ := stagelabels.HumanApprovedReason(it.Reason)
	lowerReason := strings.ToLower(strings.TrimSpace(reason))

	// The red signals on the current head. The board's own red test
	// (stageTrackerRedSince) reads the same two activity tracks, and both are
	// only evidence for the head they were read on: a verdict on an older
	// head is not an ask on this one.
	changesRequested := stageTrackerActivityOnHead(&it, it.ReviewActivity) &&
		strings.EqualFold(strings.TrimSpace(it.ReviewActivity.State), "changes_requested")
	conflicting := stageTrackerFixingConflicting(it)
	failingChecks := stageTrackerFixingChecks(it)
	checkFailing := len(failingChecks) > 0 || stageTrackerActivityOnHead(&it, it.CIActivity) &&
		strings.EqualFold(strings.TrimSpace(it.CIActivity.State), "failing")
	// The recorded reason tokens say the same thing when the activity tracks
	// have no verdict for the current head (a 070 row entered by the stage
	// engine, before the tracker's first activity read).
	reasonChanges, reasonConflict, reasonCheck := fixingLaneReasonSignals(lowerReason)
	changesRequested = changesRequested || reasonChanges
	conflicting = conflicting || reasonConflict
	checkFailing = checkFailing || reasonCheck
	if len(failingChecks) == 0 && reasonCheck {
		failingChecks = fixingLaneReasonChecks(reason)
	}
	v.Conflicting = conflicting
	if changesRequested {
		v.ReviewSummary = fixingLaneSafeText(strings.TrimSpace(stageTrackerReviewSummary(it.ReviewActivity)), fixingTextMaxReviewSummary)
	}
	switch {
	case changesRequested:
		v.InLane, v.Source, v.FixReason = true, clankerLaneSourceFixReview, fixingReasonChangesRequested
		v.FailingReason = "the reviewer requested changes on head " + stageTrackerShortSHA(it.Head)
	case conflicting:
		v.InLane, v.Source, v.FixReason = true, clankerLaneSourceFixConflict, fixingReasonConflicting
		base := strings.TrimSpace(it.BaseRef)
		if base == "" {
			base = "its base branch"
		}
		v.FailingReason = "the branch conflicts with " + base + " and needs a rebase"
	case checkFailing:
		v.InLane, v.Source, v.FixReason = true, clankerLaneSourceFixCI, fixingReasonCheckFailing
		v.Checks = failingChecks
		if len(failingChecks) > 0 {
			v.FailingReason = fixingLaneSafeText("check-failing: "+strings.Join(failingChecks, ", "), fixingTextMaxFailingReason)
		} else {
			v.FailingReason = "CI is failing on head " + stageTrackerShortSHA(it.Head)
		}
	}
	if !v.InLane {
		// A 070 row with no red the lane can act on is not offered, but it is
		// not nothing either: the board drew it at Fixing, so it is reported
		// withheld — with the infrastructure code when the parked reason names
		// one a fixer must not chase, otherwise "waiting on a person" when the
		// reason is a token the lane does not parse, and with the same code
		// when the row carries NO reason at all (a 070 row entered before the
		// tracker's first activity read). Silence here was the finding: the
		// row appeared in neither list, and the empty-reason edge kept that
		// disagreement open after the unparsed-token case was closed.
		if code, short, detail := stageTrackerFixingInfrastructure(it, lowerReason); code != "" {
			v.Withheld, v.WithheldShort, v.WithheldDetail = code, short, detail
			return v
		}
		v.Withheld, v.WithheldShort = fixingWithheldNoFixableSignal, "no fixable signal on this head"
		if lowerReason != "" {
			v.WithheldDetail = "the row is parked on \"" + fixingLaneSafeText(lowerReason, fixingTextMaxFailingReason) + "\", which names no red a fixer can act on; a person's decision or the next head moves it"
		} else {
			v.WithheldDetail = "the row is parked at fixing with no reason recorded and its head carries no CI or review verdict; the next activity read or a person's decision moves it"
		}
		return v
	}

	// The exclusions, in the order the board itself refuses to hand the row
	// to a fixer.
	if code, short, detail := stageTrackerFixingInfrastructure(it, lowerReason); code != "" {
		v.Withheld, v.WithheldShort, v.WithheldDetail = code, short, detail
		return v
	}
	if stageTrackerFixingHeld(it) {
		v.Withheld, v.WithheldShort = fixingWithheldHeld, "on hold"
		v.WithheldDetail = "the PR wears a hold label; lifting it is a person's decision, not a worker's"
		return v
	}
	if stageTrackerBotAuthor(it.Author, it.AuthorKind) {
		v.Withheld, v.WithheldShort = fixingWithheldBotAuthor, "bot-authored"
		v.WithheldDetail = "a foreign bot opened this PR and its next run replaces it; no hive lane pushes to it"
		return v
	}
	if !v.BranchWritable {
		v.Withheld, v.WithheldShort = fixingWithheldForkUnpushable, "fork branch, not pushable"
		v.WithheldDetail = "the head lives in a fork without \"allow edits by maintainers\", so the hive can review it but cannot push a fix"
		return v
	}
	if stageTrackerFixingAuthorEngaged(it) {
		v.Withheld, v.WithheldShort = fixingWithheldAuthorEngaged, "author is working on it"
		v.WithheldDetail = "the PR's author is a person who pushed the current head or holds it, so the lane does not race them"
		return v
	}
	// A person opened this PR and the hive has not adopted it: the hive does
	// not push to PRs it did not author (the scanner policy's rule 8 — a
	// follow-up commit's sign-off does not survive a squash attributed to
	// the PR author), so the row waits for the adoption path (stage/074),
	// the approved route onto these PRs, instead of a lane worker. An
	// engaged author is named above with the more specific code; the hive's
	// own copy of an adopted original never reaches here (it is skipped as
	// superseded upstream in clankerFixingLaneItems).
	if it.AuthorKind == authorKindHuman {
		v.Withheld, v.WithheldShort = fixingWithheldHumanAuthor, "human-authored"
		v.WithheldDetail = "a person opened this PR; the hive does not push to PRs it did not author unless an operator adopts it (stage/074)"
		return v
	}
	if owner := stageTrackerFixingOtherOwner(it); owner != "" {
		v.TakenBy = owner
		v.Withheld, v.WithheldShort = fixingWithheldTaken, "already being fixed by "+owner
		v.WithheldDetail = "remediation evidence on this head names " + owner + "; the lane offers only PRs nobody is on"
		return v
	}
	v.Offer = true
	return v
}

// fixingLaneIdentityBound returns the row the fixing verdict reads, with a
// clanker author kind that no identity backs read as human. The tracker
// infers clanker from the PR body's `-- hive:` attribution trailer
// (authorkind.RuleAttributionTrailer), a plain substring anyone can paste
// into a PR body, and the stage engine may stamp an author/clanker label from
// the same inference; stageTrackerRegistryAuthorKind only ever upgrades a
// kind, so a stranger who copies the trailer would otherwise pass the
// fixing_human_author gate and have lane workers push into their PR. A
// clanker row counts as non-human here only when its author login resolves to
// a contributor registered on this hive (the registry rule), the identity the
// neighbouring paths bind to (the fix queue's isRelayContributor, the rework
// path's hiveAuthoredReworkItem). A hive-kind row never reaches the verdict
// (the rework path owns it), and a human or bot row is returned unchanged.
func fixingLaneIdentityBound(it StageTrackerItem, isRegistered func(string) bool) StageTrackerItem {
	if it.AuthorKind != authorKindClanker || it.AuthorKindSource == authorKindSrcRegistry {
		return it
	}
	if isRegistered != nil && isRegistered(it.Author) {
		return it
	}
	it.AuthorKind, it.AuthorKindSource = authorKindHuman, authorKindSrcInfer
	return it
}

// Parked-reason tokens the fixing lane reads that no shared constant names.
const (
	// fixingReasonTokenNotMergeable is the merge gate's word for a head
	// GitHub refuses to merge into its base (scheduler/pr_annotations.go).
	fixingReasonTokenNotMergeable = "not-mergeable"
	// fixingReasonTokenNeedsRebase is the reason a row parked on the
	// needs-rebase label carries.
	fixingReasonTokenNeedsRebase = "label:needs-rebase"
	// fixingReasonTokenConflict is the word every conflict reason carries
	// ("conflicting", "merge conflict with the base branch"), the same
	// substring reworkWhy and the rework owed-by test match.
	fixingReasonTokenConflict = "conflict"
	// fixingReasonTokenCIRed is the merge train's token for a red required
	// check (rebasemerge.FailCIRed).
	fixingReasonTokenCIRed = "ci-red"
	// fixingReasonPrefixReviewerVerdict opens a reviewer verdict reason
	// ("reviewer-verdict:changes_requested").
	fixingReasonPrefixReviewerVerdict = "reviewer-verdict:"
	// fixingReasonPrefixOptionalCheck opens the optional-check reason, which
	// the engine's CI classifier does not count as a red gate but a fixer
	// can still repair.
	fixingReasonPrefixOptionalCheck = "optional-check-failing:"
)

// fixingReasonCheckPrefixes are the reason prefixes that name the failing
// checks after them, comma-separated.
var fixingReasonCheckPrefixes = []string{"required-check-failing:", "check-failing:", fixingReasonPrefixOptionalCheck}

// fixingReasonVerdictsAskingChanges are the reviewer verdict words that ask
// the author for a new head.
var fixingReasonVerdictsAskingChanges = map[string]bool{
	"changes_requested": true, "request_changes": true, "reject": true, "rejected": true,
}

// fixingLaneReasonSignals reads the red a 070 row's parked reason names, for
// a head the activity tracks have no verdict on yet. lowerReason is the
// lower-cased, trimmed reason.
//
// The vocabulary is the stage engine's own, not a list kept here: a CI reason
// is red when stageengine.ClassifyCIReason says so, which covers the lane
// router's `check-failing:<name>`, the gate's `required-check-failing:<name>`
// and the bare `check-failure` / `status-error` the gate records when the
// base's required-check set is unknown. Measured on the production hive
// (2026-12-22): every 070 row carried `check-failure`, `label:needs-rebase` or
// `reviewer-verdict:changes_requested`, and a lane that parsed only
// `ci-red` and `required-check-failing:` reported the first as "no fixable
// signal" and offered it to nobody. A conflict is `conflicting`,
// `not-mergeable`, the needs-rebase label reason, or any reason that says
// "conflict" (the router's "merge conflict with the base branch") — but only
// after the red-check test: a reason the CI classifier already calls red is a
// red check even when its text says "conflict" (a failing workflow named
// `conflict-detector` is `fix_ci`, not a rebase), so the loose conflict
// substring classifies only reasons no CI spelling owns.
//
// A reason the classifier calls red but no push can repair (a red base
// branch, unreadable check runs) is still withheld: the infrastructure test
// runs after this one.
func fixingLaneReasonSignals(lowerReason string) (changesRequested, conflicting, checkFailing bool) {
	switch {
	case lowerReason == "":
	case strings.HasPrefix(lowerReason, fixingReasonPrefixReviewerVerdict):
		changesRequested = fixingReasonVerdictsAskingChanges[strings.TrimPrefix(lowerReason, fixingReasonPrefixReviewerVerdict)]
	case lowerReason == fixingReasonTokenCIRed, strings.HasPrefix(lowerReason, fixingReasonPrefixOptionalCheck),
		stageengine.ClassifyCIReason(lowerReason) == stageengine.CIReasonRed:
		checkFailing = true
	case lowerReason == fixingReasonTokenNotMergeable, lowerReason == fixingReasonTokenNeedsRebase,
		strings.Contains(lowerReason, fixingReasonTokenConflict):
		conflicting = true
	}
	return changesRequested, conflicting, checkFailing
}

// fixingLaneReasonChecks names the failing check a parked reason carries
// after its prefix ("check-failing:build (linux, arm64)"), for a row whose CI
// track has not listed it on this head. The suffix is ONE check name, never a
// list: every producer of these reasons appends exactly one name
// (pkg/github/commit_ci.go's "required-check-failing:"+ctxName and
// "check-failing:"+name, stageengine's optional-check-failing+name), and a
// matrix check name ("build (linux, arm64)") contains commas itself, so a
// comma split would hand a worker two bogus entries — the stage engine's own
// parse of the same prefixes matches between separators instead of splitting
// (unguardedRedCheck, pkg/stageengine/derive_pr_classify.go). The name is
// bounded and cleaned like every other check name the lane hands a worker.
// Nil when the reason names none.
func fixingLaneReasonChecks(reason string) []string {
	reason = strings.TrimSpace(reason)
	lower := strings.ToLower(reason)
	for _, prefix := range fixingReasonCheckPrefixes {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		// A suffix of separators and whitespace alone (" , ") names no check.
		suffix := strings.Trim(reason[len(prefix):], " ,\t")
		if suffix == "" {
			return nil
		}
		return []string{fixingLaneSafeText(suffix, fixingTextMaxCheckName)}
	}
	return nil
}

// stageTrackerReviewSummary is the review track's one-scan summary of what the
// reviewer asked for, falling back to the longer detail.
func stageTrackerReviewSummary(a *StageTrackerActivity) string {
	if a == nil {
		return ""
	}
	if s := strings.TrimSpace(a.Caption); s != "" {
		return s
	}
	return strings.TrimSpace(a.Detail)
}

// fixingLaneSafeText bounds and cleans contributor-influenced text before it
// reaches a fixing worker: control characters and newlines are removed (the
// text is a one-line reason, never a script), the result is trimmed, and it is
// truncated to max runes. The text is data the worker reads about the PR, not
// an instruction the hive authored.
func fixingLaneSafeText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if max > 0 {
		if r := []rune(s); len(r) > max {
			s = strings.TrimSpace(string(r[:max])) + "…"
		}
	}
	return s
}

// stageTrackerFixingConflicting is the fixing lane's conflict test: the
// board's own needs-rebase mark (stageTrackerNeedsRebaseMarked), so the same
// modifier/label list is not matched two different ways in one package.
func stageTrackerFixingConflicting(it StageTrackerItem) bool {
	return stageTrackerNeedsRebaseMarked(it)
}

// stageTrackerFixingChecks names the failing checks on the current head, from
// the CI track's own count. Each name is bounded and cleaned: a check name is
// defined by the PR's own workflow, so a contributor can influence it.
func stageTrackerFixingChecks(it StageTrackerItem) []string {
	if it.CIActivity == nil || !strings.EqualFold(strings.TrimSpace(it.CIActivity.Head), strings.TrimSpace(it.Head)) {
		return nil
	}
	out := make([]string, 0, len(it.CIActivity.ChecksFailing))
	for _, c := range it.CIActivity.ChecksFailing {
		if c = fixingLaneSafeText(c, fixingTextMaxCheckName); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// stageTrackerFixingInfrastructure names the reds no push to this branch can
// fix: a shared-CI incident (the shared FOSSA/license outage class), a red
// base branch, a fork-guard check, a head whose required checks are still
// running or were never read. code is "" when the row is a real fix. Every
// detail that embeds a suffix of the parked reason goes through
// fixingLaneSafeText: the suffix names checks a contributor's PR can
// influence, so it is bounded and stripped like every other text the lane
// hands a worker (the fixingTextMaxCheckName contract).
func stageTrackerFixingInfrastructure(it StageTrackerItem, lowerReason string) (code, short, detail string) {
	// The 070 row the stalled rule left waiting on a shared-CI incident or on
	// external CI (stageTrackerHiveFixDeferredReason, the board's own read of
	// the stored decision): the hive already judged this red not the PR's.
	if waiting := stageTrackerHiveFixDeferredReason(it); waiting != "" {
		if kind, _ := hivePRFixDeferredKind(waiting); kind == hivePRFixDeferredSharedCI {
			return fixingWithheldSharedCI, "shared CI incident", waiting
		}
		return fixingWithheldInfraGate, "external CI", waiting
	}
	if it.Deferral != nil && it.Deferral.Incident > 0 {
		return fixingWithheldSharedCI, "shared CI incident", sharedCIIncidentWaitReason(strconv.Itoa(it.Deferral.Incident))
	}
	switch {
	case strings.HasPrefix(lowerReason, "shared-ci-incident:"):
		return fixingWithheldSharedCI, "shared CI incident",
			sharedCIIncidentWaitReason(strings.TrimSpace(strings.TrimPrefix(lowerReason, "shared-ci-incident:")))
	case strings.HasPrefix(lowerReason, "base-branch-red:"):
		return fixingWithheldBaseRed, "base branch is red",
			"the base branch's CI is red (" + fixingLaneSafeText(strings.ReplaceAll(strings.TrimPrefix(lowerReason, "base-branch-red:"), ",", ", "), fixingTextMaxFailingReason) + "); a push to this PR cannot turn it green"
	case strings.HasPrefix(lowerReason, "fork-guard:"):
		return fixingWithheldInfraGate, "fork-guard check",
			"a check refuses fork PRs (" + fixingLaneSafeText(strings.ReplaceAll(strings.TrimPrefix(lowerReason, "fork-guard:"), ",", ", "), fixingTextMaxFailingReason) + "); a maintainer must act on it, not a fixer"
	case strings.HasPrefix(lowerReason, "required-check-pending:"):
		return fixingWithheldCINotReady, "required check still running",
			"required check " + fixingLaneSafeText(strings.TrimPrefix(lowerReason, "required-check-pending:"), fixingTextMaxCheckName) + " has not finished; there is nothing to fix yet"
	case lowerReason == "check-runs", lowerReason == "status-check":
		return fixingWithheldCINotReady, "CI could not be read",
			"the head's checks could not be read, so the lane cannot say what to fix"
	}
	return "", "", ""
}

// stageTrackerFixingHeld reports a row the operator has paused: a hold pill, a
// read hold, or the hold modifier.
func stageTrackerFixingHeld(it StageTrackerItem) bool {
	if it.OnHold || it.Hold != nil {
		return true
	}
	for _, m := range it.Modifiers {
		if strings.EqualFold(strings.TrimSpace(m), modHold) {
			return true
		}
	}
	return false
}

// stageTrackerFixingAuthorEngaged reports a human author still working their
// own PR. Human presence is always "unknown" — stageTrackerPresenceFor skips
// the presence lookup for a human owner — so engagement is read from evidence
// instead: the author's own push is the current head, or a person's claim
// names the author. There is deliberately no presence branch: it could never
// fire for a human author.
func stageTrackerFixingAuthorEngaged(it StageTrackerItem) bool {
	if it.AuthorKind != authorKindHuman || strings.TrimSpace(it.Author) == "" {
		return false
	}
	if it.Push != nil && it.Push.State == pushStatePushed && it.Push.Since != nil &&
		strings.EqualFold(strings.TrimSpace(it.Push.Login), it.Author) {
		return true
	}
	if it.Claimant != nil && it.Claimant.Kind == claimantKindPerson && strings.EqualFold(strings.TrimSpace(it.Claimant.Login), it.Author) {
		return true
	}
	return false
}

// stageTrackerFixingOtherOwner names who holds the row's remediation NOW, or
// "" when nobody does. It reads the board's own liveness decision off the row
// (stageTrackerApplyRemediationWithLane), so the lane and the board cannot
// disagree about whether a row is taken:
//
//   - the hive's rebase loop while it still has the head
//     (stageTrackerRebaseInHand; a loop that gave up holds nothing), and a
//     rework its lane holds (stageTrackerReworkHeld, the one hold test the
//     adoption gate and the author-owned lane share — a pushed head the hive
//     already answered does not hold);
//   - a holder the board drew as live: code activity that is Active and
//     reads Remediating or fixing (a runner in the live worker roster, a
//     verified hive code worker, a re-author in motion);
//   - a hive fix kick the tracker itself observed running
//     (remediationLiveHiveKick);
//   - a head pushed after the red signal. remediationFromPush only yields it
//     while no CI or review verdict newer than the push stands on the head,
//     so it lapses by itself when the hive answers the push.
//
// Everything else is evidence that somebody ONCE picked the row up — a claim
// ledger row, a claim comment, a kick history entry — which the board
// captions "Needs remediation · unclaimed" (source no-live-holder). It used
// to withhold the row here as fixing_already_taken for as long as the record
// existed, so a dead claim parked the PR for good. A role-work lane claim is
// deliberately not ownership either: the item stays offerable and is shown
// with its holder, so the claim endpoint is what refuses a second worker.
func stageTrackerFixingOtherOwner(it StageTrackerItem) string {
	if stageTrackerRebaseInHand(it) {
		return "the hive's rebase loop"
	}
	if stageTrackerReworkHeld(it) {
		if r := it.Rework; strings.TrimSpace(r.Actor) != "" {
			return "@" + strings.TrimSpace(r.Actor) + "'s rework lane"
		}
		return "the author's rework lane"
	}
	ev := it.Remediation
	laneClaim := ev != nil && ev.Source == stageTrackerLaneClaimSource
	actor := fixingUnnamedOwner
	if ev != nil && strings.TrimSpace(ev.Actor) != "" {
		actor = strings.TrimSpace(ev.Actor)
	}
	if a := it.CodeActivity; a != nil && a.Active && (a.State == codeStateRemediating || a.State == codeStateHiveFixing) &&
		a.Source != stageTrackerLaneClaimSource && !laneClaim {
		if ev == nil && strings.TrimSpace(a.Actor) != "" {
			actor = strings.TrimSpace(a.Actor)
		}
		return actor
	}
	if ev == nil || laneClaim {
		return ""
	}
	switch {
	case remediationLiveHiveKick(ev):
		return actor + " (hive fix kick)"
	case ev.Kind == remediationKindPush && ev.Source != remediationSourceReworkCommit:
		// A rework push is judged by stageTrackerReworkHeld above: one the
		// hive already answered is spent and holds nothing.
		return actor + " (pushed " + stageTrackerShortSHA(ev.Head) + ")"
	}
	return ""
}

// fixingUnnamedOwner stands in for a holder the evidence does not name.
const fixingUnnamedOwner = "another worker"

// clankerFixingLaneItems lists the stage-070 PRs the role's lane offers, split
// into offerable items and withheld rows, from the memoised stage tracker the
// board draws. Fix work is lane-agnostic by design (the fix queue's own
// contract: any free relay, any identity), so every issue lane sees it — the
// scanner, whose band the idle seats were meant to drain, included.
func (s *Server) clankerFixingLaneItems(ctx context.Context, role string) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	items := []clankerRoleWorkItem{}
	withheld := []clankerRoleWorkWithheld{}
	if s == nil {
		return items, withheld
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, ok := s.contributeTrackerItems(ctx)
	if !ok {
		// No tracker yet (a hive with no status): the lane has nothing to say
		// about fixing work, and must not invent some.
		return items, withheld
	}
	now := time.Now()
	claims := s.clankerLaneClaims()
	isRegistered := stageTrackerIsClankerOwner()
	seen := map[string]bool{}
	for i := range rows {
		it := rows[i]
		if it.Kind != "pr" || it.Stage != trackerNumberFixing {
			continue
		}
		// An adopted original folded into the hive's copy is one logical PR
		// with that copy; the copy's row speaks for it (the rework queue's
		// rule).
		if it.Superseded != nil || it.SupersededBy != 0 {
			continue
		}
		// The hive's own pull requests are the rework path's rows
		// (contribute_hive_authored_rework.go, hivecommons/hive#26253):
		// offered under its one-worker-per-PR rule with the resident fixer,
		// withheld or dropped by its own reading — with the
		// `rework` source and the `hive_authored` mark, never as board
		// fixing rows, which would double-list the PR and bypass that
		// path's admission (a stranger's PR wearing `author/hive` is not
		// admitted by the label there; an owner-login PR is admitted there
		// even though its author kind is human). Every row drawn as the
		// hive's kind, or authored by one of the hive's posting identities,
		// stays off this lane, offered or withheld alike.
		if it.AuthorKind == authorKindHive || s.hiveAuthoredReworkItem(it) {
			continue
		}
		key := clankerLaneClaimKey(role, it.Repo, it.Number)
		if seen[key] {
			continue
		}
		seen[key] = true
		v := fixingLaneVerdictFor(fixingLaneIdentityBound(it, isRegistered))
		// A withheld row is reported whether or not the lane found a signal it
		// could offer on: a 070 row parked on a signal a fixer cannot act on —
		// or on no recorded reason at all — is still a row the board draws, so
		// the lane must account for it. Every not-in-lane verdict carries a
		// withheld code; the !InLane guard below is that contract's safety net.
		if v.Withheld != "" {
			withheld = append(withheld, clankerFixingWithheldRow(it, v))
			continue
		}
		if !v.InLane {
			continue
		}
		if claims != nil && claims.settledAtHeadAnyRole(it.Repo, it.Number, it.Head) {
			// Released after a push and no new head since: CI and the
			// re-review own it (the issue lane's release rule). The question
			// is asked for ANY role, because the row is one PR on every
			// fixing role's lane: a head the scanner just pushed must not be
			// handed to a quality worker while it settles.
			continue
		}
		if row, held := s.laneNoWorkWithheld(claims, it.Repo, it.Number, it.Head, it.Title, it.URL); held {
			// A fixer already found nothing to push on this head
			// (hivecommons/hive#25979): named, not offered again. The fix
			// queue, the author-owned lane and the board's own caption honour
			// the same record; without this read the lane would re-offer, one
			// worker session per cycle, a row the board itself withholds from
			// fixers — the disagreement class this lane exists to close. The
			// record lifts when the head moves, so the row comes back then.
			withheld = append(withheld, row)
			continue
		}
		rank := trackerUnclaimedRank(it, clankerItemAgeMinutes(it, now))
		// The board row's labels are what the priority classifier reads
		// (arrangeLanePriority), the same labels the board itself stamps via
		// stageTrackerApplyPriority: without them a priority-labelled 070 row
		// is never marked priority: true on the lane, and the lane answer and
		// the documented/board answer disagree.
		item := clankerRoleWorkItem{
			Source:         v.Source,
			Role:           role,
			Repo:           it.Repo,
			Number:         it.Number,
			HeadSHA:        it.Head,
			Title:          it.Title,
			URL:            it.URL,
			Author:         it.Author,
			Labels:         it.Labels,
			Stage:          it.StageSlug,
			ClaimKey:       key,
			FixReason:      v.FixReason,
			FailingReason:  v.FailingReason,
			ReviewSummary:  v.ReviewSummary,
			FailingChecks:  v.Checks,
			Conflicting:    v.Conflicting,
			BranchWritable: v.BranchWritable,
			FromFork:       it.FromFork,
			EndUser:        rank.EndUser,
			AgeMinutes:     rank.AgeMinutes,
			PriorityTier:   rank.PriorityTier,
			PriorityLabel:  rank.PriorityLabel,
			PriorityRank:   rank.PriorityRank,
			priorityLabels: it.Labels,
			fixingRow:      true,
		}
		if claims != nil {
			// A fixing claim is exclusive per PR across roles
			// (ClaimFixingExclusive), so the holder a row names is whoever
			// holds the PR in ANY fixing role: a quality worker reading its
			// own lane sees the scanner that has it instead of a free row its
			// claim would be refused on. With no live holder the row reports
			// the role's own lapsed record, as every other lane row does.
			if claim, held := claims.LiveFixClaim(it.Repo, it.Number); held {
				item.ClaimedBy = claim.Holder
				item.ClaimExpiresAt = claim.ExpiresAt
			} else if claim, ok := claims.claimRecord(role, it.Repo, it.Number); ok {
				item.ClaimedBy = claim.Holder
				item.ClaimExpiresAt = claim.ExpiresAt
			}
		}
		items = append(items, item)
	}
	return items, withheld
}

// clankerItemAgeMinutes is one board row's age for the lane's offer order: its
// creation time, else when it entered its current stage. It is lane-neutral
// because it is used for both a fixing PR (creation, else the fixing stage)
// and a claimed-stage issue (creation, else the claimed stage — for an issue
// there is no separate "opened" PR, so the row's CreatedAt is the issue's).
func clankerItemAgeMinutes(it StageTrackerItem, now time.Time) int {
	opened := it.CreatedAt
	if opened == nil {
		opened = it.StageSince
	}
	if opened == nil || now.Before(*opened) {
		return 0
	}
	return int(now.Sub(*opened).Minutes())
}

// clankerFixingWithheldRow projects a fixing-lane refusal onto the role-work
// withheld shape. The row speaks the fixing lane's own words (each reason
// carries its short phrase and detail) rather than the issue ladder's codes,
// which would describe an issue claim on a PR.
func clankerFixingWithheldRow(it StageTrackerItem, v fixingLaneVerdict) clankerRoleWorkWithheld {
	filtered := withheldFilteredKey(v.Withheld)
	return clankerRoleWorkWithheld{
		Repo:     it.Repo,
		Number:   it.Number,
		Title:    it.Title,
		URL:      it.URL,
		Reason:   v.Withheld,
		Filtered: filtered,
		Short:    v.WithheldShort,
		Detail:   v.WithheldDetail,
	}
}

// claimInFixingLane re-reads the fixing lane at CLAIM time and reports whether
// the PR is still offered to role, so a claim cannot land on a PR that left 070
// or grew an owner since it was listed. It returns the canonical repository
// spelling the tracker uses. ctx is the claim request's, so a cold-start
// tracker build stops with the client instead of running to completion.
func (s *Server) claimInFixingLane(ctx context.Context, role, repo string, number int) (string, bool) {
	want := normalizeClankerLaneRepo(repo)
	items, _ := s.clankerFixingLaneItems(ctx, role)
	for _, it := range items {
		if it.Number == number && laneRepoMatches(it.Repo, want) {
			return it.Repo, true
		}
	}
	return "", false
}
