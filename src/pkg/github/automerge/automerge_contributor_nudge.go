package automerge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Contributor nudge for stage/072-returned-to-contributor
// (hivecommons/hive#12436).
//
// When a contributor's PR lands in stage 072 the hive posts ONE comment
// @-mentioning the author with the concrete failing checks / review asks and
// a "reply here or push a new head" line, and — through the
// ContributorNudgeSink the dashboard hub implements — pushes the same
// diagnosis to the author's relay session as a fix-pr task.
//
// The comment is one per PR (hivecommons/hive#17067): the marker names the
// reason class it explains, and a new head red for the same class, or a
// changed class, rewrites the hive's existing nudge comment in place rather
// than posting another copy (the relay dispatch and the adoption-grace
// ledger still see every head). While the same class persists the comment
// is rewritten once more after policy.RenudgeInterval
// (auto_merge.nudge_repeat_after, default 72h) as the last reminder, then
// the hive stops: 2 nudges per PR and reason class.

// ContributorNudgeMarkerPrefix opens the nudge comment's machine marker.
const ContributorNudgeMarkerPrefix = "<!-- hive:contributor-nudge"

// contributorNudgeCap is the documented maximum number of nudges per PR
// and reason class.
const contributorNudgeCap = 2

// ContributorNudgeMarker renders the marker that keys the one nudge comment
// on a PR: `<!-- hive:contributor-nudge reason=<slug>` plus head, ordinal
// and delivery mode. The upsert searches for ContributorNudgeMarkerPrefix
// alone, so a changed reason slug still finds the comment.
func ContributorNudgeMarker(reason, head string, nudge int, mode string) string {
	return contributorNudgeMarker(reason, head, nudge, mode, nil, 0)
}

// contributorNudgeMarker is ContributorNudgeMarker plus, for a CI-failure
// nudge, `checks=<digest of the failing set> attempt=<red heads seen>`
// (hivecommons/hive#17328).
func contributorNudgeMarker(reason, head string, nudge int, mode string, checks []string, attempt int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s reason=%s head=%s n=%d mode=%s", ContributorNudgeMarkerPrefix, stagelabels.NudgeReasonSlug(reason), head, nudge, nonEmpty(mode, "comment"))
	if len(checks) > 0 && attempt > 0 {
		fmt.Fprintf(&b, " checks=%s attempt=%d", ciFailureSetDigest(checks), attempt)
	}
	b.WriteString(" -->")
	return b.String()
}

// ciFailureSetDigest keys a failing-check set independent of order: the
// first 12 hex chars of the SHA-256 of the sorted names.
func ciFailureSetDigest(checks []string) string {
	sorted := append([]string(nil), checks...)
	slices.Sort(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return hex.EncodeToString(sum[:])[:12]
}

// isCIFailureNudgeReason reports whether reason is a failing-check reason
// (any check-failing prefix): the nudges that share the per-PR
// failing-set ledger and the ci_failure_cooldown.
func isCIFailureNudgeReason(reason string) bool {
	return stagelabels.NudgeReasonSlug(reason) == stagelabels.NudgeReasonCIFailure
}

// ContributorNudge is the diagnosis handed to the sink for one PR in stage 072.
type ContributorNudge struct {
	Owner, Repo string
	// Display is the owner/repo spelling used in logs and comments.
	Display string
	Number  int
	HeadSHA string
	Title   string
	URL     string
	// Author is the PR author's GitHub login (the contributor to interrupt).
	Author   string
	OpenedAt time.Time
	// Reason is the lane's skip reason ("check-failing:unit", "conflicting",
	// "changes-requested", ...).
	Reason string
	// FailingChecks lists the check names derived from Reason.
	FailingChecks []string
	// ReviewAsks lists the review-side asks (swarm/human changes requested,
	// conflicts, needs-rebase).
	ReviewAsks []string
	// HumanChangesRequested is true when a human reviewer asked for changes
	// (outranks CI-red in the contributor's fix queue).
	HumanChangesRequested bool
	// Nudge is 1 for the first nudge for this reason class, 2 for the
	// repeat re-nudge, and 0 for a head-only rewrite of the existing
	// comment (the class is unchanged and already counted).
	Nudge int
	// Stalled is true when this nudge is the repeat re-nudge.
	Stalled bool
	// Attempt is, for a CI-failure nudge, how many red heads the same
	// failing set has been seen on (1 for the first); 0 otherwise.
	Attempt int
	// NoAdoption is set for a head the hive will not adopt (the narrow
	// agent fork-workflow-update case, authorUpdateOwedNow): the stalled
	// reminder names the maintainer hand-off instead of an adoption.
	NoAdoption bool
}

// ContributorNudgeOutcome is what the sink did with a nudge.
type ContributorNudgeOutcome struct {
	// Mode is how the contributor was reached: "spawn" (parallel fix
	// sub-session), "preempt" (primary task parked), "boundary" (an idle
	// relay took it as its next task), "queued" (relay
	// contributor at capacity; waits in their fix queue), or "comment"
	// (no relay session — external author or offline).
	Mode string
	// Online is true when the author's relay heartbeat was fresh.
	Online bool
	// QueueDepth is the author's fix-queue depth after this nudge.
	QueueDepth int
	// RelayFailed is true when the relay reported the fix-pr task failed
	// right after dispatch: the nudge was not delivered as a task and the
	// fix waits in the queue for a retry; RelayError is the relay's reason.
	RelayFailed bool
	RelayError  string
	// PushHeld is true when nothing was queued because the author's relay
	// is push-held from the repository: GitHub refused its push
	// (hivecommons/hive#23927).
	PushHeld bool
	// PRPushHeld is a push refusal scoped to this PR, not the repository.
	PRPushHeld bool
}

// ContributorNudgeSink receives stage-072 nudges. The dashboard hub implements
// it; nil means "GitHub comment only".
type ContributorNudgeSink interface {
	// Nudge records the red PR against its author and, when the author is a
	// relay contributor who is online, dispatches the fix. It must not block
	// on network I/O to the contributor.
	Nudge(ctx context.Context, n ContributorNudge) ContributorNudgeOutcome
	// Resolve tells the sink the PR left stage 072 (new head went green,
	// closed, merged, adopted) so the author's queue drops it. It also
	// reports the end of a keep: a PR whose running fix task the sink kept
	// through a check running again on the same head no longer waits on
	// that check, so the queue drops it then too.
	Resolve(ctx context.Context, owner, repo string, number int)
}

// humanChangesRequestedAsk and decisionAnsweredAsk tell a contributor what
// to do after a maintainer's Request changes review or decision answer. The
// hive does not push to a PR it did not open, so neither may promise a hive
// push (hivecommons/hive#23069).
const (
	humanChangesRequestedAsk = "a maintainer requested changes: read the latest Request changes review on this PR and push a new head that addresses each point"
	decisionAnsweredAsk      = "a maintainer answered the decision question with an instruction: read the latest maintainer comment on this PR and push a new head that follows it"
)

// nudgeDiagnosis splits a lane reason into failing checks and review asks.
func nudgeDiagnosis(reason string, d stageDetail) (checks, asks []string, human bool) {
	r := strings.TrimSpace(reason)
	switch {
	case strings.HasPrefix(r, "required-check-failing:"):
		checks = append(checks, strings.TrimPrefix(r, "required-check-failing:"))
	case strings.HasPrefix(r, "check-failing:"):
		checks = append(checks, strings.TrimPrefix(r, "check-failing:"))
	case strings.HasPrefix(r, stageReasonOptionalCheckFailing):
		// Every red optional check on the head, not just the first one
		// the stage reason names (hivecommons/hive#12538).
		if len(d.RedChecks) > 0 {
			checks = append(checks, d.RedChecks...)
		} else {
			checks = append(checks, strings.TrimPrefix(r, stageReasonOptionalCheckFailing))
		}
	case classifyCIReason(r) == ciReasonRed:
		checks = append(checks, r)
	case r == "changes-requested":
		asks = append(asks, "a reviewer requested changes")
		human = true
	case r == autoMergeReasonHumanChangesRequested:
		// The contributor nudge only runs for contributor PRs, which the
		// hive never pushes to: the author must push the fix
		// (hivecommons/hive#23069).
		asks = append(asks, humanChangesRequestedAsk)
		human = true
	case r == stageReasonDecisionAnswered:
		asks = append(asks, decisionAnsweredAsk)
		human = true
	case r == contributorLaneReasonChangesRequested, r == stagelabels.LaneReasonChangesRequested:
		asks = append(asks, swarmChangesAsks(d)...)
	case r == "conflicting" || r == "not-mergeable" || r == "label:needs-rebase":
		asks = append(asks, baseConflictAsk)
	case r == autoMergeReasonForkNotEditable:
		asks = append(asks, "the branch is behind the base and Hive cannot update it; enable \"allow edits by maintainers\" or rebase")
	case r == prstage.ContributorLaneReasonNoDCO:
		asks = append(asks, "every commit needs a `Signed-off-by` trailer matching its author (DCO) - run `"+dcoRebaseCommand(d.DCOTotal)+"`")
	case r == stagelabels.LaneReasonDCOMissing:
		asks = append(asks, dcoAsk(d))
	case r == stagelabels.LaneReasonHiveSignoffAttribution:
		asks = append(asks, signoffAttributionAsk(d))
	case r == stagelabels.LaneReasonDraftIdle:
		asks = append(asks, "nothing has moved this draft: finish the work and mark it ready for review")
	case closingLinkAsk(r) != "":
		asks = append(asks, closingLinkAsk(r))
	case r != "":
		asks = append(asks, r)
	}
	if verdictBlocks(d) && r != contributorLaneReasonChangesRequested && r != stagelabels.LaneReasonChangesRequested {
		asks = append(asks, swarmChangesAsks(d)...)
	}
	if d.DCO == stagelabels.DCONo && r != stagelabels.LaneReasonDCOMissing && r != prstage.ContributorLaneReasonNoDCO {
		asks = append(asks, dcoAsk(d))
	}
	return checks, asks, human
}

// forkWorkflowUpdateAsk is the review ask for an agent author's approved,
// green fork-workflow-update head the stage pass sent back for the branch
// update (authorUpdateOwedNow). GitHub refused the App's update-branch
// because the base changed workflow files and the App is not installed on
// the fork; the author's own push is not refused. A merge keeps the
// commits (and any per-commit approvals a repository relies on), so it
// never says rebase, and "allow edits by maintainers" does not help here,
// so it never says that either. Any other head keeps nudgeDiagnosis's
// output unchanged.
const forkWorkflowUpdateAsk = "the base branch changed `.github/workflows/` files, which GitHub does not let the Hive App push to a fork, so the hive cannot bring this branch up to date; merge the base branch into your branch and push (or run `gh pr update-branch` on this PR)"

// authorUpdateOwedNow reports whether obs is the narrow agent case: the
// stage pass sent this head back at 072 for the fork-workflow-update branch
// update and the owed clock is set for it (stageengine.AuthorUpdateOwed).
// The hive never adopts such a head: the base sync carries a workflow file
// it cannot push to the fork, and fork code is never moved into the base
// repository.
func authorUpdateOwedNow(rec stagelabels.Record, obs stageObservation) bool {
	return obs.Reason == autoMergeReasonForkWorkflowUpdate && !rec.AuthorUpdateOwedSince(obs.HeadSHA).IsZero()
}

// withForkWorkflowUpdateAsk replaces the bare lane reason nudgeDiagnosis
// lists for a fork-workflow-update head with forkWorkflowUpdateAsk.
func withForkWorkflowUpdateAsk(asks []string) []string {
	out := make([]string, 0, len(asks))
	for _, a := range asks {
		if a == autoMergeReasonForkWorkflowUpdate {
			a = forkWorkflowUpdateAsk
		}
		out = append(out, a)
	}
	return out
}

// ReasonDiagnosis renders a stored stage-072 lane reason
// (stagelabels.Record.Reason) as the failing checks and review asks a nudge
// for it lists, for a caller that holds only the reason: the hub's requeue
// of rework that lost its delivery, whose fix-pr prompt otherwise showed the
// bare reason code (hivecommons/hive#22742). A fork-workflow-update reason
// reads as forkWorkflowUpdateAsk: stage 072 holds it only for the
// author-update-owed head.
func ReasonDiagnosis(reason string) (checks, asks []string) {
	checks, asks, _ = nudgeDiagnosis(reason, stageDetail{})
	if len(asks) == 0 {
		// withForkWorkflowUpdateAsk returns an empty, non-nil slice; keep
		// "no asks" nil so callers can tell it from a rendered list.
		return checks, nil
	}
	return checks, withForkWorkflowUpdateAsk(asks)
}

// swarmChangesAskLead is the review ask for a review-swarm changes_requested.
const swarmChangesAskLead = "the review swarm requested changes"

// swarmChangesAsks is the review ask for a review-swarm changes_requested:
// the lead line, then what the head's verdict asked for (swarmVerdictAsks),
// so the contributor reads what to fix here rather than only that something
// was asked. A verdict that does not block adds nothing to the lead line.
func swarmChangesAsks(d stageDetail) []string {
	asks := []string{swarmChangesAskLead}
	if !verdictBlocks(d) {
		return asks
	}
	return append(asks, swarmVerdictAsks(d.Verdict)...)
}

// swarmVerdictAsks renders what a blocking verdict asked for, one line
// each: its in-scope findings (prstage.ReviewVerdict.FindingAsks), or, when
// it carries none, what the blocking reviewers said in their summaries
// (SummaryAsks) — a reviewer can ask for changes and explain itself only
// there. Mentions are neutralised: the nudge is a public comment. The
// caller decides whether the verdict blocks.
func swarmVerdictAsks(v ContributorLaneVerdict) []string {
	var asks []string
	for _, f := range v.FindingAsks {
		if f = strings.TrimSpace(f); f != "" {
			asks = append(asks, "review finding: "+advisory.NeutralizeMentions(f))
		}
	}
	if len(asks) > 0 {
		return asks
	}
	for _, s := range v.SummaryAsks {
		if s = strings.TrimSpace(s); s != "" {
			asks = append(asks, "review summary: "+advisory.NeutralizeMentions(s))
		}
	}
	return asks
}

// routedVerdictAsks is the "verdict changes_requested" route reason as
// review asks. The lane's own detail answers when it read the head's
// verdict. A lane that stopped at a gate before the verdict (a sentinel
// alert, a hold label) left the detail without one, and the human route
// read the verdict itself to send the PR back: the asks it was decided on
// ride the route (Route.ReviewAsks), so the nudge lists the same findings
// instead of the lead line alone.
func routedVerdictAsks(d stageDetail, route *stagelabels.Route) []string {
	asks := swarmChangesAsks(d)
	if len(asks) > 1 || route == nil {
		return asks
	}
	for _, a := range route.ReviewAsks {
		if a = strings.TrimSpace(a); a != "" {
			asks = append(asks, a)
		}
	}
	return asks
}

// nudgeDiagnosisRouted extends nudgeDiagnosis with the evidence the human
// routing gathered (hivecommons/hive#12528): every red check, a missing DCO
// sign-off, the conflict — so the 072 entry comment lists the concrete
// reasons even when the lane itself stopped at admission.
func nudgeDiagnosisRouted(reason string, d stageDetail, route *stagelabels.Route) (checks, asks []string, human bool) {
	checks, asks, human = nudgeDiagnosis(reason, d)
	if route == nil {
		return checks, asks, human
	}
	seenCheck := map[string]bool{}
	for _, c := range checks {
		seenCheck[c] = true
	}
	seenAsk := map[string]bool{}
	for _, a := range asks {
		seenAsk[a] = true
	}
	for _, r := range route.Reasons {
		switch {
		case strings.HasPrefix(r, "red checks: "):
			for _, name := range strings.Split(strings.TrimPrefix(r, "red checks: "), ", ") {
				if name = strings.TrimSpace(name); name != "" && !seenCheck[name] {
					seenCheck[name] = true
					checks = append(checks, name)
				}
			}
		case strings.HasPrefix(r, "verdict changes_requested"):
			for _, a := range routedVerdictAsks(d, route) {
				if !seenAsk[a] {
					seenAsk[a] = true
					asks = append(asks, a)
				}
			}
		case r == "DCO sign-off missing":
			if a := dcoAsk(d); !seenAsk[a] {
				seenAsk[a] = true
				asks = append(asks, a)
			}
		case strings.HasPrefix(r, "merge conflict"):
			if a := baseConflictAsk; !seenAsk[a] {
				seenAsk[a] = true
				asks = append(asks, a)
			}
		}
	}
	return checks, asks, human
}

// ContributorNudgeComment renders the nudge comment. The marker carries the
// reason class, the head, the nudge ordinal and the delivery mode so a later
// pass can prove the comment exists and what it explains without parsing
// the prose.
func ContributorNudgeComment(n ContributorNudge, out ContributorNudgeOutcome) string {
	var b strings.Builder
	b.WriteString(contributorNudgeMarker(n.Reason, n.HeadSHA, n.Nudge, out.Mode, n.FailingChecks, n.Attempt))
	b.WriteString("\n")
	if n.Stalled {
		fmt.Fprintf(&b, "@%s this PR has been waiting on you for a while (`%s`). ", n.Author, stagelabels.ReturnedToContributor.Label())
	} else {
		fmt.Fprintf(&b, "@%s this PR is back in your court (`%s`). ", n.Author, stagelabels.ReturnedToContributor.Label())
	}
	b.WriteString(nudgeHoldSentence(n.Reason))
	b.WriteString("\n\n")
	if len(n.FailingChecks) > 0 {
		b.WriteString("**Failing checks:**\n")
		for _, c := range n.FailingChecks {
			fmt.Fprintf(&b, "- `%s`\n", c)
		}
		if n.Attempt > 1 {
			fmt.Fprintf(&b, "\nThe same checks have failed on %d heads so far (latest `%s`).\n", n.Attempt, shortSHA(n.HeadSHA))
		}
	}
	if len(n.ReviewAsks) > 0 {
		b.WriteString("**Review asks:**\n")
		for _, a := range n.ReviewAsks {
			fmt.Fprintf(&b, "- %s\n", a)
		}
	}
	b.WriteString("\nReply here or push a new head to this branch (same sign-off); CI and the review swarm re-run automatically and the PR returns to the normal path.\n")
	switch out.Mode {
	case "spawn":
		b.WriteString("\n_Your relay session received this as a `fix-pr` task and launched a parallel fix session; your current work continues._\n")
	case "preempt":
		b.WriteString("\n_Your relay session received this as a `fix-pr` task; your current task is parked (claim kept alive) until this PR is green._\n")
	case "boundary":
		b.WriteString("\n_Your relay session was idle and received this as a `fix-pr` task; it is working on it now._\n")
	case "queued":
		if out.RelayFailed {
			b.WriteString("\n_Your relay could not take this as a `fix-pr` task")
			if e := strings.TrimSpace(out.RelayError); e != "" {
				fmt.Fprintf(&b, " (%s)", e)
			}
			b.WriteString("; the hive will retry it from your relay fix queue._\n")
			break
		}
		if out.PRPushHeld {
			// Queued for other relays, not the author's (#24966); the
			// sentence below says so.
			break
		}
		fmt.Fprintf(&b, "\n_Queued in your relay fix queue (%d waiting): fixes are handed out before new work as soon as you have capacity._\n", out.QueueDepth)
	}
	if out.PushHeld {
		b.WriteString("\n_GitHub refused your relay's push to this repository, so this fix is not sent to it while that push hold lasts. Give your token the `workflow` scope (`gh auth refresh -h github.com -s workflow`) or bring your fork up to date and push the fix yourself; otherwise the hive adopts the PR or asks a maintainer. Do not revert or hold back files the base branch changed to get a push through._\n")
	} else if out.PRPushHeld {
		b.WriteString("\n_GitHub denied your relay permission to push the PR branch, so this fix is offered to other contributors' relays, not yours, while the push hold lasts._\n")
	}
	if n.Stalled && n.NoAdoption {
		b.WriteString("\n_This is the last automatic reminder for this head. The hive cannot update a fork's branch for this change, so if the head does not change a maintainer is asked to bring it up to date._\n")
	} else if n.Stalled {
		b.WriteString("\n_This is the last automatic reminder for this head. If you are unavailable the hive may adopt the PR to finish it (your commits are preserved)._\n")
	}
	return b.String()
}

// closingLinkAsk is the review ask for a closing-link refusal
// (hivecommons/hive#15025), or "" for any other reason.
func closingLinkAsk(reason string) string {
	prefix, n, ok := prstage.ParseClosingLinkReason(reason)
	if !ok {
		return ""
	}
	if prefix == prstage.ClosingContradictionReasonPrefix {
		return fmt.Sprintf("The body says #%d stays open (`Refs … partial`) and also `Closes #%d`, or names closing it only as a condition or option (`Option A: close #%d`), so GitHub would close #%d on merge. Keep one: drop the closing keyword (write `same change as #%d`), or the partial or conditional wording. No new commit is needed.", n, n, n, n, n)
	}
	if prefix == prstage.ClosingContradictionCommitReasonPrefix {
		return fmt.Sprintf("A commit message on this PR's head closes #%d (`Fixes #%d` or another closing keyword), but the PR body says #%d stays open, so GitHub would close #%d on merge. Keep one: reword that commit message so it only refers to the issue (`Refs #%d`) and push it, or, if this PR does finish #%d, replace the stays-open note in the PR body with `Closes #%d`.", n, n, n, n, n, n, n)
	}
	return fmt.Sprintf("`fix #%d` (or another closing keyword) in the PR body or a commit message closes pull request #%d on merge; write `same change as #%d` instead.", n, n, n)
}

// nudgeHoldSentence says what releases the PR. A body contradiction lives only
// in the PR body, so editing the body is enough. A commit-message
// contradiction (hivecommons/hive#26452) is released by a reworded commit
// message or by a body edit. Anything else needs a new head.
func nudgeHoldSentence(reason string) string {
	if prefix, _, ok := prstage.ParseClosingLinkReason(reason); ok {
		switch prefix {
		case prstage.ClosingContradictionReasonPrefix:
			return "The hive will not merge it until the PR body is fixed."
		case prstage.ClosingContradictionCommitReasonPrefix:
			return "The hive will not merge it until the commit message or the PR body is fixed."
		}
	}
	return "The hive will not merge it until the head changes."
}

func nonEmpty(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// nudgeDue decides whether the nudge comment is owed a write for the record
// at this head and reason: ordinal 1 when the reason class is new to the PR
// (first nudge, or a changed reason rewriting the comment), 0 when a new
// head is red for the class already explained (rewrite only, uncounted),
// 2 once repeatAfter elapsed since the class was last counted — never a
// third. Same head, same class, inside the window: nothing.
func nudgeDue(rec stagelabels.Record, head, reason string, repeatAfter time.Duration, now time.Time) (ordinal int, ok bool) {
	if head == "" {
		return 0, false
	}
	slug := stagelabels.NudgeReasonSlug(reason)
	if rec.NudgeReason != slug {
		return 1, true
	}
	if rec.NudgeHead != head {
		return 0, true
	}
	return nudgeRepeatDue(rec, repeatAfter, now)
}

// nudgeRepeatDue is the same-head, same-class tail of nudgeDue: the one
// repeat reminder once repeatAfter elapsed since the class was counted.
func nudgeRepeatDue(rec stagelabels.Record, repeatAfter time.Duration, now time.Time) (ordinal int, ok bool) {
	if rec.NudgeReasonCount >= contributorNudgeCap {
		return 0, false
	}
	if repeatAfter <= 0 || rec.NudgeReasonAt.IsZero() || now.Sub(rec.NudgeReasonAt) < repeatAfter {
		return 0, false
	}
	return rec.NudgeReasonCount + 1, true
}

// ciNudgeDue is nudgeDue for a failing-check reason, keyed on the failing
// set rather than the reason prefix (hivecommons/hive#17328). checks is the
// set the comment would list now (already unioned with the recorded set
// when the head is unchanged). Ordinal 1: the class is new to the PR, or
// the set changed on a new head after cooldown elapsed since the set was
// last counted. Ordinal 0 (a fold into the existing comment, uncounted):
// the same set on a new head, a set that grew on the same head, or a
// changed set on a new head inside the cooldown. Same head and same set
// falls through to the repeat reminder.
func ciNudgeDue(rec stagelabels.Record, head string, checks []string, repeatAfter, cooldown time.Duration, now time.Time) (ordinal int, ok bool) {
	if head == "" {
		return 0, false
	}
	if rec.NudgeReason != stagelabels.NudgeReasonCIFailure {
		return 1, true
	}
	sorted := append([]string(nil), checks...)
	slices.Sort(sorted)
	sameSet := slices.Equal(sorted, rec.NudgeCIChecks)
	if rec.NudgeHead == head {
		if !sameSet {
			return 0, true
		}
		return nudgeRepeatDue(rec, repeatAfter, now)
	}
	if sameSet {
		return 0, true
	}
	// Records written before the ledger existed count from the class.
	countedAt := rec.NudgeCIAt
	if countedAt.IsZero() {
		countedAt = rec.NudgeReasonAt
	}
	if cooldown > 0 && !countedAt.IsZero() && now.Sub(countedAt) < cooldown {
		return 0, true
	}
	return 1, true
}

// adoptionBound reports whether the hive is going to adopt this head
// whatever the author does next, so one notification (the adoption note)
// replaces the nudge (hivecommons/hive#18872). It is the nudge-side twin of
// delegatedecision.AdoptsImmediately: an author whose relay is online (or
// who has picked the rework up) is given the real grace and is nudged; an
// author with no reachable relay (registered but offline, or not registered
// here) is adopted on the AutoAdoption clock, which only needs the nudge to
// be recorded, not posted. Anything that could keep the adoption from
// happening (no presence source, a hold label, a fork guard, a workflow
// path, a person's PR, a maintainer policy other than adopt, a recorded
// block) keeps the nudge, so no author is left with no word at all.
func adoptionBound(rec stagelabels.Record, obs stageObservation, policy StageLabelPolicy, presence ContributorPresence, hasPresence bool) bool {
	if !policy.NudgeWithholdWhenAdopting || !policy.Adoption || !hasPresence || (presence.Registered && presence.Online) {
		return false
	}
	if obs.HeadSHA == "" || rec.AdoptionBlocked(obs.HeadSHA) != "" || adoptionBlocked(obs.Labels) != "" || adoptionForkGuardOnly(obs) {
		return false
	}
	if policy.maintainerPolicy() != config.AdoptionMaintainerPolicyAdopt || personAuthored(obs, policy) {
		return false
	}
	if authorUpdateOwedNow(rec, obs) {
		// The narrow agent case: the branch update is the author's to
		// push and the hive never adopts the head, so no adoption note
		// would ever speak for it and the nudge comment posts.
		return false
	}
	return !strings.Contains(nonEmpty(obs.Reason, obs.LaneReason), contributorLaneReasonWorkflowPath)
}

// nudgeContributor runs the stage-072 nudge for one observation. It returns
// the number of GitHub comments posted. When the hive is going to adopt the
// head anyway (adoptionBound) the nudge is recorded, so the adoption clock
// runs, and dispatched to the relay, but the GitHub comment is withheld
// (hivecommons/hive#18872); it is posted later if adoption does not happen.
// prevRec / hadPrev are the stage record as this pass started from it, before
// the pass's verdict write replaced a merge-train seat with the lane's own
// reason: the train-member withhold reads the seat from that record, because
// the post-write record can no longer carry it.
func (c *Engine) nudgeContributor(ctx context.Context, store *stagelabels.Store, key string, prevRec stagelabels.Record, hadPrev bool, obs stageObservation, policy StageLabelPolicy, presence ContributorPresence, hasPresence bool, now time.Time) (int, error) {
	rec, ok := store.Get(key)
	if !ok || obs.Author == "" {
		return 0, nil
	}
	// An archived repository is read-only: the nudge comment can never be
	// posted or rewritten, nor the PR fixed, so it is not attempted
	// (hivecommons/hive#21203).
	if c.archivedWrite(obs.Display, nil) {
		return 0, nil
	}
	checks, asks, human := nudgeDiagnosisRouted(obs.Reason, obs.Detail, obs.Route)
	noAdoption := authorUpdateOwedNow(rec, obs)
	if noAdoption {
		asks = withForkWorkflowUpdateAsk(asks)
	}
	// Name the checks first, so a fork guard among them is dropped below.
	checks = c.nameBareCIChecks(ctx, obs, checks)
	// A fork guard is a maintainer's to clear (hivecommons/hive#14273): the
	// author is never asked to fix it, and a head red on nothing else is not
	// nudged at all — no nudge, no adoption grace
	// (projectbluefin/utah-packages#869).
	if kept := withoutForkGuard(checks, obs.ForkGuardChecks); len(kept) < len(checks) {
		checks = kept
		if len(checks) == 0 && len(asks) == 0 {
			c.debug("stage labels: contributor nudge skipped, only a fork guard is red", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "checks", obs.ForkGuardChecks)
			return 0, nil
		}
	}
	if hadPrev && c.withholdsTrainMemberRework(prevRec, obs, checks, asks, human) {
		// A merge-train member waiting its turn whose only problem is its
		// base (hivecommons/hive#26263): the train rebases it when it
		// reaches the front, so no nudge, no fix task, no queue entry — a
		// worker's rebase would only go stale on the next sibling merge.
		// A member with a problem of its own fell through above: its
		// checks or asks are non-empty and it is nudged as today.
		return 0, nil
	}
	ciFailure := isCIFailureNudgeReason(obs.Reason)
	var ordinal int
	var due bool
	if ciFailure {
		// On one head the failing set only accumulates: the lane's reason
		// names whichever red check it saw first, and a set that shrank is
		// a flap, not news.
		if rec.NudgeReason == stagelabels.NudgeReasonCIFailure && rec.NudgeHead == obs.HeadSHA {
			checks = unionChecks(rec.NudgeCIChecks, checks)
		}
		ordinal, due = ciNudgeDue(rec, obs.HeadSHA, checks, policy.RenudgeInterval, policy.CIFailureCooldown, now)
	} else {
		ordinal, due = nudgeDue(rec, obs.HeadSHA, obs.Reason, policy.RenudgeInterval, now)
	}
	bound := adoptionBound(rec, obs, policy, presence, hasPresence)
	if !due {
		// A withheld nudge is owed to the author as soon as the adoption
		// that was to speak for this head is no longer certain.
		if bound || rec.NudgeWithheldHead == "" || rec.NudgeWithheldHead != obs.HeadSHA {
			return 0, nil
		}
		ordinal = 0
	}
	// A PR that works on a parked issue is not sent back for fixes: the
	// issue waits on a maintainer's decision, and a fix task would put an
	// agent to work on it anyway (hivecommons/hive#23793). The author is
	// told once, and nothing is queued.
	if parked, err := c.nudgeParkedIssueReason(ctx, obs); err != nil {
		c.warn("stage labels: reading the issues a PR works on failed, nudging anyway", "repo", obs.Display, "pr", obs.Number, "error", err)
	} else if parked != "" {
		return c.noteParkedIssue(ctx, store, key, rec, obs, parked, now)
	}
	// A runner-shutdown CI failure is answered with a failed-jobs re-run
	// through the Actions API, not a fix task (#22622): the contributor
	// cannot re-run anything (the relay's task token has no Actions write)
	// and the empty "retrigger CI" commit the task used to invite discards
	// the run's cache and starts every workflow from scratch. So is a head
	// the hive's own scanner triaged as transient (#22886): a step timeout
	// concludes `failure`, and every fix task on it ended with nothing to
	// change.
	transient := ciFailure && policy.TransientCITriaged != nil && policy.TransientCITriaged(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	if ciFailure && c.suppressNudgeWithCIRerun(ctx, obs, transient) {
		return 0, nil
	}
	// A head-only rewrite (ordinal 0) keeps the class's recorded count in
	// the marker; the author pushed, so it is not the stall reminder.
	shown := ordinal
	if shown == 0 {
		shown = max(rec.NudgeReasonCount, 1)
	}
	attempt := 0
	if ciFailure {
		attempt = ciNudgeAttempt(rec, obs.HeadSHA, checks, ordinal)
	}
	n := ContributorNudge{
		Owner: obs.Owner, Repo: obs.Repo, Display: obs.Display, Number: obs.Number,
		HeadSHA: obs.HeadSHA, Title: obs.Title, URL: obs.URL, Author: obs.Author, OpenedAt: obs.OpenedAt,
		Reason: obs.Reason, FailingChecks: checks, ReviewAsks: asks, HumanChangesRequested: human,
		Nudge: shown, Stalled: ordinal > 1, Attempt: attempt, NoAdoption: noAdoption,
	}
	// Another check going red on the head the relay already has as a
	// fix-pr task is folded into the comment, not dispatched again
	// (hivecommons/hive#17328); the recorded delivery mode keeps the
	// marker and prose honest.
	sameHeadFold := ordinal == 0 && rec.NudgeHead == obs.HeadSHA
	var out ContributorNudgeOutcome
	if sameHeadFold {
		out = ContributorNudgeOutcome{Mode: rec.NudgeMode, Online: rec.NudgeOnline}
	} else if c.contributorNudge != nil {
		out = c.contributorNudge.Nudge(ctx, n)
	}
	body := ContributorNudgeComment(n, out)
	// One nudge comment per PR (hivecommons/hive#17067): the hive's
	// existing comment carrying the marker is rewritten for a new head or
	// a changed reason; an edit notifies nobody, the relay dispatch above
	// is the interrupt.
	posted := 0
	if existing := c.findOwnEntryComment(ctx, obs, ContributorNudgeMarkerPrefix); existing != nil {
		store.NoteNudgeWithheld(key, "")
		if existing.GetBody() != body {
			if _, _, err := c.gh.Issues.EditComment(ctx, obs.Owner, obs.Repo, existing.GetID(), &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:gated
				if c.archivedWrite(obs.Display, err) {
					c.info("stage labels: repository is archived and read-only, skipping contributor nudges until restart; remove it from the configured repos", "repo", obs.Display, "pr", obs.Number)
					return 0, nil
				}
				c.warn("stage labels: contributor nudge edit failed", "repo", obs.Display, "pr", obs.Number, "error", err)
				return 0, err
			}
		}
	} else if bound {
		store.NoteNudgeWithheld(key, obs.HeadSHA)
		c.info("stage labels: contributor nudge withheld, the hive adopts this head anyway; the adoption note is the one notification", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", obs.Reason, "registered", presence.Registered)
	} else {
		store.NoteNudgeWithheld(key, "")
		if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
			if c.archivedWrite(obs.Display, err) {
				c.info("stage labels: repository is archived and read-only, skipping contributor nudges until restart; remove it from the configured repos", "repo", obs.Display, "pr", obs.Number)
				return 0, nil
			}
			c.warn("stage labels: contributor nudge failed", "repo", obs.Display, "pr", obs.Number, "error", err)
			return 0, err
		}
		posted = 1
	}
	// "queued" only says the author has a relay registered here; the work
	// sits in its queue whether or not that relay is connected. Counting it
	// as online gave an offline clanker the 2h online grace (#15566).
	store.MarkNudged(key, obs.HeadSHA, max(ordinal, 1), out.Online || out.Mode == "spawn" || out.Mode == "preempt" || out.Mode == "boundary", now)
	store.MarkNudgedReason(key, obs.Reason, ordinal, now)
	if ciFailure {
		store.MarkNudgedCIFailure(key, checks, obs.HeadSHA, nonEmpty(out.Mode, "comment"), attempt, ordinal == 1, now)
	}
	c.info("stage labels: contributor nudged", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "nudge", ordinal, "posted", posted == 1, "withheld", bound && posted == 0, "mode", nonEmpty(out.Mode, "comment"), "online", out.Online, "queue_depth", out.QueueDepth, "relay_failed", out.RelayFailed, "push_held", out.PushHeld, "reason", obs.Reason)
	return posted, nil
}

// baseConflictAsk is the one review ask a base-only reason carries: the
// rebase itself. It is not a problem of the member's own head, so the
// merge-train withhold reads past it (hivecommons/hive#26263).
const baseConflictAsk = "the branch conflicts with the base and needs a rebase"

// withholdsTrainMemberRework reports whether this nudge is base-only rework
// of a merge-train member waiting its turn (hivecommons/hive#26263) and the
// hand-out rule keeps it back: the train rebases the member when it reaches
// the front, so no nudge, no fix task, no queue entry — a worker's rebase
// would only go stale on the next sibling merge. The rule is the one #26363
// landed, hgithub.DecideMergeTrainHandout, read here from the stage
// record's seat — the record as the pass started from it, not the one the
// pass's verdict write just produced: a seated member the lane now reports
// "conflicting" has its seat reason replaced by that lane reason before the
// nudge runs, so the post-write record can never carry the seat the withhold
// is deciding on. checks / asks / human are the nudge's diagnosis: anything
// beyond the base-conflict ask means the member has a problem of its own
// and is nudged as today (the issue's rule 2) — the asks filter is the
// base-only reading, because nudgeDiagnosis maps exactly the base-only
// reasons onto baseConflictAsk and nothing else. A seat that waited past
// auto_merge.pr_overlap.train_member_max_wait_minutes is released the same
// way the lanes release it, and a pull request no train seats is nudged as
// today.
func (c *Engine) withholdsTrainMemberRework(rec stagelabels.Record, obs stageObservation, checks, asks []string, human bool) bool {
	policy := c.mergeTrainPolicyNow().Handout
	if !policy.Enabled {
		return false
	}
	if len(checks) > 0 || human {
		return false
	}
	// Every ask must be the base-conflict one, and there must be one: an
	// empty diagnosis (a reason nudgeDiagnosis maps to no check and no ask)
	// is not base-only rework, so it is not withheld by a vacuous pass.
	if len(asks) == 0 {
		return false
	}
	for _, a := range asks {
		if a != baseConflictAsk {
			return false
		}
	}
	mt, seated := prstage.ParseMergeTrain(rec.Reason)
	if !seated {
		return false
	}
	switch mt.State {
	case prstage.MergeTrainStateQueuedBehind, prstage.MergeTrainStateAdmitted:
	default:
		return false
	}
	d := hgithub.DecideMergeTrainHandout(hgithub.MergeTrainHandoutFacts{
		InTrain:      true,
		Front:        mt.Position == 1,
		Position:     mt.Position,
		Size:         mt.Size,
		BaseOnly:     true,
		WaitingSince: rec.EnteredAt,
	}, policy, c.clock())
	if !d.Withhold {
		return false
	}
	sig := fmt.Sprintf("withhold-train-rework:%s:%d:%s:%d/%d", obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA, mt.Position, mt.Size)
	if !c.mergeTrainLoggedOnce("nudge/"+obs.Owner+"/"+obs.Repo, sig) {
		c.info("stage labels: contributor nudge withheld, a merge-train member waiting its turn is rebased when it reaches the front",
			"repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", obs.Reason,
			"front", mt.Front, "position", mt.Position, "size", mt.Size)
	}
	return true
}

// mergeTrainLoggedOnce records sig under key in the engine's once-log and
// reports whether it was already recorded: true means "already logged, stay
// quiet". It shares the train's log map so the withhold line prints once per
// PR, head and standing instead of once per pass.
func (c *Engine) mergeTrainLoggedOnce(key, sig string) bool {
	if c == nil {
		return false
	}
	c.mergeTrainMu.Lock()
	defer c.mergeTrainMu.Unlock()
	if c.mergeTrainLogged == nil {
		c.mergeTrainLogged = map[string]string{}
	}
	prev := c.mergeTrainLogged[key]
	c.mergeTrainLogged[key] = sig
	return prev == sig
}

// nudgeParkedIssueReason reports an open linked issue's hold or park so the
// contributor does not get a fix task while the issue is off limits.
func (c *Engine) nudgeParkedIssueReason(ctx context.Context, obs stageObservation) (string, error) {
	if obs.Owner == "" || obs.Repo == "" || strings.TrimSpace(obs.Body) == "" {
		return "", nil
	}
	fullRepo := obs.Owner + "/" + obs.Repo
	closing := contributorLaneLinkedIssues(obs.Body, fullRepo)
	issues := append(slices.Clone(closing), referencedOnlyIssues(obs.Body, fullRepo, closing)...)
	if len(issues) == 0 {
		return "", nil
	}
	return c.referencedIssueReason(ctx, obs.Owner, obs.Repo, obs.Number, issues, closing, map[int]bool{}, sync.OnceValues(func() (string, bool) {
		return c.humanDecisionForHead(ctx, obs.Owner, obs.Repo, obs.Number, obs.HeadSHA)
	}))
}

// ParkedIssueNudgeComment renders the note a PR working on a parked issue
// gets in place of the fix nudge: no checks or asks, and no fix task.
func ParkedIssueNudgeComment(author, head, reason string) string {
	kind, n, label, _ := prstage.ParseLinkedIssueReason(reason)
	var b strings.Builder
	b.WriteString(contributorNudgeMarker(reason, head, 1, "comment", nil, 0))
	b.WriteString("\n")
	if kind == linkedIssueReasonHoldPrefix {
		fmt.Fprintf(&b, "@%s this PR works on #%d, which is on hold (`%s`). The hive will not queue fixes or merge it until a maintainer removes `%s` from #%d.\n", author, n, label, label, n)
		return b.String()
	}
	fmt.Fprintf(&b, "@%s this PR works on #%d, which is parked for a maintainer's decision (`%s`). ", author, n, label)
	b.WriteString("The hive will not queue fixes for it or merge it until that is decided.\n\n")
	fmt.Fprintf(&b, "Once a maintainer removes `%s` from #%d, or approves this PR's head, it returns to the normal path. Until then, please leave #%d to the maintainers rather than push more work on it.\n", label, n, n)
	return b.String()
}

// noteParkedIssue posts (or rewrites into) the PR's one nudge comment the
// parked-issue note, once per park, and dispatches nothing to the relay. It
// returns the number of comments posted.
func (c *Engine) noteParkedIssue(ctx context.Context, store *stagelabels.Store, key string, rec stagelabels.Record, obs stageObservation, reason string, now time.Time) (int, error) {
	if rec.NudgeReason == stagelabels.NudgeReasonSlug(reason) {
		return 0, nil
	}
	body := ParkedIssueNudgeComment(obs.Author, obs.HeadSHA, reason)
	posted := 0
	var err error
	if existing := c.findOwnEntryComment(ctx, obs, ContributorNudgeMarkerPrefix); existing != nil {
		if existing.GetBody() != body {
			_, _, err = c.gh.Issues.EditComment(ctx, obs.Owner, obs.Repo, existing.GetID(), &gh.IssueComment{Body: gh.Ptr(body)}) // writeback:gated
		}
	} else {
		_, _, err = c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}) // writeback:solicited replaces the contributor's one fix nudge, posted once per park on their own PR
		if err == nil {
			posted = 1
		}
	}
	if err != nil {
		if c.archivedWrite(obs.Display, err) {
			return 0, nil
		}
		c.warn("stage labels: parked-issue note failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	store.MarkNudgedReason(key, reason, 1, now)
	c.info("stage labels: contributor PR works on a parked issue, no fix task queued", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", reason, "posted", posted == 1)
	return posted, nil
}

// ciNudgeAttempt is the attempt count the CI-failure nudge comment shows:
// 1 for a fresh nudge or a changed failing set, one more than recorded
// for the same set on a new head, unchanged otherwise.
func ciNudgeAttempt(rec stagelabels.Record, head string, checks []string, ordinal int) int {
	switch {
	case ordinal == 1, !slices.Equal(sortedChecks(checks), rec.NudgeCIChecks):
		return 1
	case rec.NudgeCIHead != head:
		return max(rec.NudgeCIAttempts, 1) + 1
	}
	return max(rec.NudgeCIAttempts, 1)
}

func sortedChecks(checks []string) []string {
	out := append([]string(nil), checks...)
	slices.Sort(out)
	return out
}

// unionChecks is prev plus the names in cur not already present, in
// prev's order then cur's.
func unionChecks(prev, cur []string) []string {
	out := append([]string(nil), prev...)
	for _, c := range cur {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// withoutForkGuard drops the fork-guard checks from a nudge's failing
// checks; checks is returned unchanged when there is no guard.
func withoutForkGuard(checks, guard []string) []string {
	if len(guard) == 0 {
		return checks
	}
	var out []string
	for _, name := range checks {
		if !slices.Contains(guard, strings.TrimSpace(name)) {
			out = append(out, name)
		}
	}
	return out
}

// bareCIToken reports a failing-check entry that is the CI gate's own token
// ("check-failure", "status-error") rather than a check's name. The gate
// names no check when the base branch requires none (EvaluateCommitCI with
// a known-empty required set), so the nudge listed `check-failure` instead
// of the check that failed.
func bareCIToken(entry string) bool {
	return stagelabels.BareCIToken(entry)
}

// nameBareCIChecks replaces the CI gate's bare tokens in checks with the
// names of the checks that are red on the head. It reads the head's check
// digest only when a bare token is present, and keeps checks as they are
// when the digest cannot be read or names nothing.
func (c *Engine) nameBareCIChecks(ctx context.Context, obs stageObservation, checks []string) []string {
	if !slices.ContainsFunc(checks, bareCIToken) || obs.HeadSHA == "" {
		return checks
	}
	sum, err := c.summarizeChecks(ctx, obs.Owner, obs.Repo, obs.HeadSHA, func() map[string]bool { return nil })
	if err != nil || len(sum.Red) == 0 {
		return checks
	}
	out := make([]string, 0, len(checks)+len(sum.Red))
	for _, name := range checks {
		if !bareCIToken(name) {
			out = append(out, name)
		}
	}
	for _, name := range sum.Red {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// nudgeWithdrawnMarker follows the nudge marker on a nudge that was
// withdrawn, so the withdrawal edits each comment once.
const nudgeWithdrawnMarker = "<!-- hive:contributor-nudge-withdrawn -->"

// nudgeWithdrawReason reports a recorded reason that says the head's red is
// not the head's: an open shared-CI incident, or checks that are red on the
// base branch too. Both keep the PR out of 072 (SharedCIDeferredStage,
// BaseBranchRedStage), so a nudge already posted for the head is wrong.
func nudgeWithdrawReason(reason string) bool {
	return strings.HasPrefix(reason, stageReasonSharedCIIncident) || strings.HasPrefix(reason, stageReasonBaseBranchRed)
}

// WithdrawnNudgeComment renders the edit that replaces a nudge once its red
// is recognised as a shared incident's or the base branch's. It keeps the
// original marker line and drops the @-mention: an edit notifies nobody,
// and the correction is for whoever reads the thread.
func WithdrawnNudgeComment(previous, reason string) string {
	marker, _, _ := strings.Cut(previous, "\n")
	var b strings.Builder
	b.WriteString(marker + "\n" + nudgeWithdrawnMarker + "\n")
	b.WriteString("**Withdrawn:** this PR is not back in your court after all. ")
	if n, ok := strings.CutPrefix(reason, stageReasonSharedCIIncident); ok {
		fmt.Fprintf(&b, "The failing check is part of shared CI incident #%s, which affects other PRs too; this change did not break it. ", n)
		fmt.Fprintf(&b, "There is nothing to fix here: the PR is back on the normal path, and the hive re-runs the failed checks once #%s closes.\n", n)
		return b.String()
	}
	checks := strings.Split(strings.TrimPrefix(reason, stageReasonBaseBranchRed), ",")
	for i, name := range checks {
		checks[i] = "`" + strings.TrimSpace(name) + "`"
	}
	fmt.Fprintf(&b, "The failing checks (%s) are red on the base branch too; this change did not break them. ", strings.Join(checks, ", "))
	b.WriteString("There is nothing to fix here: the PR is back on the normal path, and the hive checks it again once the base branch is green.\n")
	return b.String()
}

// withdrawNudge edits this head's 072 nudge comments in place once the
// stage pass reads the head's red as a shared CI incident or the base
// branch's (nudgeWithdrawReason), and forgets the nudge so a genuine return
// to 072 on the same head is nudged afresh. The nudge goes out the moment a
// PR enters 072, and the scanner's incident marker can land minutes later:
// without this the PR left 072 but the thread kept saying "the hive will not
// merge it until the head changes" (hivecommons/hive#17003). The record is
// only cleared once every comment is edited, so a failed read or edit is
// retried on the next pass.
func (c *Engine) withdrawNudge(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation) {
	rec, ok := store.Get(key)
	if !ok || obs.HeadSHA == "" || rec.NudgeCount == 0 || rec.NudgeHead != obs.HeadSHA || !nudgeWithdrawReason(obs.Reason) {
		return
	}
	f := &engineStatusForge{e: c, owner: obs.Owner, repo: obs.Repo, number: obs.Number}
	comments, err := f.ListComments(ctx)
	if err != nil {
		c.warn("stage labels: could not list comments to withdraw the contributor nudge", "repo", obs.Display, "pr", obs.Number, "error", err)
		return
	}
	headField := " head=" + obs.HeadSHA + " "
	edited := 0
	for _, cm := range comments {
		// The marker carries the reason slug before the head
		// (ContributorNudgeMarker), so match the prefix and the head field
		// rather than one fixed spelling.
		marker, _, _ := strings.Cut(cm.Body, "-->")
		if !cm.Own || !strings.HasPrefix(cm.Body, ContributorNudgeMarkerPrefix+" ") || !strings.Contains(marker, headField) || strings.Contains(cm.Body, nudgeWithdrawnMarker) {
			continue
		}
		// Rewrites the hive's own nudge; an edit notifies nobody.
		if err := f.EditComment(ctx, cm.ID, WithdrawnNudgeComment(cm.Body, obs.Reason)); err != nil {
			c.warn("stage labels: contributor nudge withdrawal failed", "repo", obs.Display, "pr", obs.Number, "error", err)
			return
		}
		edited++
	}
	store.WithdrawNudge(key, obs.HeadSHA)
	c.info("stage labels: contributor nudge withdrawn", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", obs.Reason, "comments_edited", edited)
}

// resolveNudge tells the sink a PR that was in stage 072 last cycle has
// left it (new head went green, closed, merged, adopted), and reports the
// follow-up the keep owes: a PR whose running fix task the sink kept
// because a check started again on the same head (fixRunsWhileChecksPending
// in the dashboard hub) has stopped waiting on that check — it left
// ReviewPending, or stays there for a reason that no longer waits on a
// check, or the check it waits on runs on a newer head. The checks
// finished, so the task ends and its push key is revoked instead of
// waiting out the worker's lease, which let a worker push a new head over
// a green or reviewed one (review of hivecommons/hive#27141). A PR that
// sits at Reviewed for a check that still runs, or fell from there back to
// ReviewPending, is reported on every pass too (reviewedWaitsOnCheck
// below): the sink keeps a failed-check fix task there, and only the report
// lets it see the wait end. The stage pass notes its activity — the PR's
// own head — before it calls this, so the head-move report is judged
// against the head the pass just saw, not the one the pass before it did.
func (c *Engine) resolveNudge(ctx context.Context, rec stagelabels.Record, had bool, next stagelabels.Stage, obs stageObservation) {
	if c.contributorNudge == nil || !had {
		return
	}
	if rec.Stage != stagelabels.ReturnedToContributor && !leftReviewPendingAfterPendingCheck(rec, next, obs) && !reviewedWaitsOnCheck(rec, next) {
		return
	}
	c.contributorNudge.Resolve(ctx, obs.Owner, obs.Repo, obs.Number)
}

// leftReviewPendingAfterPendingCheck reports that rec sat in ReviewPending
// only because a check started again on a head that had just left 072 (the
// trailing hop came from 072 with a reason that waits on a check, the move
// the sink keeps a running fix task for), and that wait is over. It is
// over when the pass moves the PR anywhere but back to 072 (the head is as
// red as it was, so the task goes on) or to ReviewPending itself while a
// check still runs on the head the keep was granted for. A PR that stays
// at ReviewPending for a reason that no longer waits on a check — a green
// head waiting only on review reads review-gate:…, and a same-stage reason
// change appends no hop, so the trailing hop still names the finished
// check; a pending reason rewritten to ci-reporting-unverified after an
// API read error still waits, while a confirmed ci-reporting-stalled check
// has stopped without a verdict — or whose check now runs on a head the
// keep was not granted for is reported. next is the stage the pass moved
// the PR to, or None when the PR left the ladder entirely (merged,
// closed); obs carries the head and reason this pass classified the PR at
// next, which is what the stage pass writes to the record the sink reads.
// The reason judgement is cistatus.ReasonAwaitsCheck, the same one the
// hub's keep (fixRunsWhileChecksPending) uses, so a removal this report
// asks for is never re-kept.
func leftReviewPendingAfterPendingCheck(rec stagelabels.Record, next stagelabels.Stage, obs stageObservation) bool {
	if rec.Stage != stagelabels.ReviewPending || next == stagelabels.ReturnedToContributor || len(rec.History) == 0 {
		return false
	}
	hop := rec.History[len(rec.History)-1]
	if hop.Stage != stagelabels.ReviewPending || hop.From != stagelabels.ReturnedToContributor ||
		!cistatus.ReasonAwaitsCheck(hop.Reason) {
		return false
	}
	if next != stagelabels.ReviewPending {
		return true
	}
	// Still at ReviewPending: the wait goes on only while a check is not
	// yet finished on the head the keep was granted for. The reason this
	// pass read names what the PR now waits on, and a head other than the
	// hop's is not the head the kept dispatch works on.
	if !cistatus.ReasonAwaitsCheck(obs.Reason) {
		return true
	}
	return hop.Head != "" && obs.HeadSHA != "" && !strings.EqualFold(obs.HeadSHA, hop.Head)
}

// reviewedWaitsOnCheck reports that rec sits at stage Reviewed for a reason
// that still waits on a check — the state the sink kept a failed-check fix
// task at (fixRunsForFailedCheck in the dashboard hub) when the reviewers
// approved the head while its other checks still ran — or fell from there
// back to ReviewPending (the approval was withdrawn or dismissed) and still
// waits, where the sink keeps the task too. resolveNudge reports from there
// on every pass, so the sink sees the wait end — a new head, or a reason
// that no longer waits on a check — and ends the task, revoking its push
// key, instead of the task riding out the worker's lease and pushing over a
// head the reviewers already approved (the risk hivecommons/hive#27141
// fixed; review of hivecommons/hive#27794). rec is the record the pass
// started from, so the pass that ends the wait still reads the reason that
// earned the keep and reports, and later passes stay quiet; the sink reads
// the record the pass has already written, whose reason or head ends the
// keep. A move back to 072 is not reported: the PR is the contributor's
// again and the nudge path owns its queue entry.
func reviewedWaitsOnCheck(rec stagelabels.Record, next stagelabels.Stage) bool {
	if next == stagelabels.ReturnedToContributor || !cistatus.ReasonAwaitsCheck(rec.Reason) {
		return false
	}
	if rec.Stage == stagelabels.Reviewed {
		return true
	}
	return rec.Stage == stagelabels.ReviewPending && len(rec.History) > 0 &&
		rec.History[len(rec.History)-1].From == stagelabels.Reviewed
}

// TrustedHuman071MarkerPrefix opens the one comment a trusted human author
// gets when their PR enters stage 071 (hivecommons/hive#13636); the head keeps
// it idempotent per push.
const TrustedHuman071MarkerPrefix = "<!-- hive:human-071-note"

// human071SupersededMarker follows the marker line of a trusted human's 071
// comment rewritten by SupersededHuman071Comment, so it is edited once.
const human071SupersededMarker = "<!-- hive:human-071-note-superseded -->"

// SupersededHuman071Comment is what a normal-mode 071 note comment is
// rewritten to once the PR has left 071 for next. It keeps the original
// marker line and drops the @-mention and the "held at" text: an edit
// notifies nobody, and the correction is for whoever reads the thread.
func SupersededHuman071Comment(previous string, next stagelabels.Stage) string {
	marker, _, _ := strings.Cut(previous, "\n")
	var b strings.Builder
	b.WriteString(marker + "\n" + human071SupersededMarker + "\n")
	b.WriteString("**Superseded:** this PR is no longer at `" + stagelabels.NeedsAuthor.Label() + "`")
	if label := next.Label(); label != "" {
		b.WriteString("; it is now at `" + label + "`")
	}
	b.WriteString(". The hold this note described no longer applies.\n")
	return b.String()
}

// TrustedHuman071Comment renders the entry note: why the PR is held at 071
// (conflict / sign-off / failing checks / requested changes) and what the
// hive does next.
func TrustedHuman071Comment(n ContributorNudge, stage stagelabels.Stage) string {
	return TrustedHuman071Note(n, stage, true)
}

// TrustedHuman071Note is TrustedHuman071Comment with the @-mention optional:
// in quiet notification mode the author is mentioned once per cause, and a
// re-render for a new head with the same cause names them without the @.
//
// The author's mention is the only deliberate one. The diagnosis quotes
// check names and review text the hive did not write, so that part is
// neutralised (advisory.NeutralizeMentions) and never notifies the people
// it happens to name.
func TrustedHuman071Note(n ContributorNudge, stage stagelabels.Stage, mention bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s head=%s -->\n", TrustedHuman071MarkerPrefix, n.HeadSHA)
	at := "@"
	if !mention {
		at = ""
	}
	fmt.Fprintf(&b, "%s%s this PR is held at `%s` and the hive will not merge it yet.\n\n", at, n.Author, stage.Label())
	var d strings.Builder
	if len(n.FailingChecks) > 0 {
		d.WriteString("**Failing checks:**\n")
		for _, c := range n.FailingChecks {
			fmt.Fprintf(&d, "- `%s`\n", c)
		}
	}
	if len(n.ReviewAsks) > 0 {
		d.WriteString("**Why:**\n")
		for _, a := range n.ReviewAsks {
			fmt.Fprintf(&d, "- %s\n", a)
		}
	}
	b.WriteString(advisory.NeutralizeMentions(d.String()))
	b.WriteString("\nNext: the hive does not push to your branch. Push a new head (or reply here); CI and the review swarm re-run automatically and the PR returns to the normal path.\n")
	return b.String()
}

// noteTrustedHuman071 posts TrustedHuman071Comment once per head for a
// trusted human PR in 071, and once more when the PR comes back to 071
// after leaving retired the note (hivecommons/hive#20866). A requires_human verdict no longer parks a
// person's PR at 071 (it is the maintainer's decision at 085,
// hivecommons/hive#20750), so the trusted-author lane's "will still merge"
// note rides the 085 comment instead. It returns the number of comments
// posted.
func (c *Engine) noteTrustedHuman071(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, policy StageLabelPolicy, now time.Time) (int, error) {
	rec, ok := store.Get(key)
	if !ok || obs.Author == "" || obs.HeadSHA == "" {
		return 0, nil
	}
	if rec.NudgeHead == obs.HeadSHA && !rec.Human071NoteRetired {
		return 0, nil
	}
	checks, asks, human := nudgeDiagnosisRouted(obs.Reason, obs.Detail, obs.Route)
	if len(checks) == 0 && len(asks) == 0 && obs.Reason != "" {
		asks = append(asks, obs.Reason)
	}
	n := ContributorNudge{
		Owner: obs.Owner, Repo: obs.Repo, Display: obs.Display, Number: obs.Number,
		HeadSHA: obs.HeadSHA, Title: obs.Title, URL: obs.URL, Author: obs.Author, OpenedAt: obs.OpenedAt,
		Reason: obs.Reason, FailingChecks: checks, ReviewAsks: asks, HumanChangesRequested: human, Nudge: 1,
	}
	// Normal mode: every head is a fresh comment with a mention; the note
	// posted again on a return to 071 with the same head mentions only for
	// a new cause, as the author was already asked. Quiet mode: one section
	// of the status comment, rewritten per head, and the author is
	// @-mentioned only when the cause changed since the last mention — a
	// new head failing the same way is the same ask.
	mention := (!policy.QuietNotifications && rec.NudgeHead != obs.HeadSHA) || rec.MentionDue(obs.Reason)
	body := TrustedHuman071Note(n, stagelabels.NeedsAuthor, mention)
	posted, err := c.postStageNoteMentioning(ctx, policy, obs, prstatus.KeyHuman071Note, body)
	if err != nil {
		c.warn("stage labels: trusted human 071 note failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	store.MarkNudged(key, obs.HeadSHA, 1, false, now)
	store.MarkHuman071NoteRetired(key, false)
	if mention {
		store.MarkMentioned(key, obs.Reason)
	}
	c.info("stage labels: trusted human told why the PR is at 071", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "reason", obs.Reason, "mention", mention)
	return posted, nil
}
