package dashboard

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/hivecommons/hive/pkg/blocker"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A blocked verdict (#7924) means nothing in the task's repository can change
// until something OUTSIDE it lands, and the relay backs it with the repo's
// `blocked` label — a gate only a human lifts. hivecommons/hive#11775/#11776
// showed the failure mode of trusting that verdict verbatim: a contributor's
// agent could not push to its fork (the task token lacked the `workflow`
// scope), printed `HIVE_VERDICT: blocked — the push to my fork is rejected…`,
// and the relay dutifully labelled both issues `blocked`. Nothing outside the
// repository was in the way; the contributor's own tooling was. Every hive in
// the fleet then withheld the issues (the `blocked` label is a workflow gate
// for the spoke's scanner too) with no PR behind them and no release coming.
//
// The hub is the authority on what a completion means, so it reclassifies a
// blocked verdict whose reason describes the CONTRIBUTOR'S OWN tooling —
// push rejected, token scope, credentials, permission, the gh/git wrappers,
// a stale fork — as an ordinary idle completion (short cooldown, re-offered
// to another contributor), lifts the `blocked` label the relay just applied,
// and says so once on the issue so the next reader knows why.

// blockedVerdictToolingFailurePattern matches the vocabulary of a contributor
// environment failing — not of an external dependency being absent. Each
// alternative is anchored on a word that does not appear in a genuine
// "waiting on another repo's release" reason.
var blockedVerdictToolingFailurePattern = regexp.MustCompile(`(?i)(?:` +
	`\bpush(?:ed|ing)?\b.{0,80}\b(?:rejected|denied|refused|failed|forbidden|not permitted)\b|` +
	`\b(?:rejected|denied|refused|failed|cannot|can't|could not|unable to)\b.{0,40}\bpush\b|` +
	`\b(?:token|credential|PAT)s?\b.{0,60}\b(?:lacks?|lacking|missing|without|does not (?:have|carry|include|grant)|doesn't (?:have|carry|include|grant)|no|insufficient)\b.{0,40}\b(?:scope|permission)s?\b|` +
	`\b(?:workflow|repo|write)\s+scope\b|` +
	`\bHTTP\s*40[13]\b|\b40[13]\s+forbidden\b|\b401\s+unauthorized\b|` +
	`\bpermission denied\b|` +
	`\bauthentication failed\b|` +
	`\b(?:gh|go|git)[\s-]wrapper\b|` +
	`\bfork(?:'s)?\b.{0,80}\b(?:behind|out[\s-]of[\s-]date|stale|sync(?:ed|ing)?|diverged)\b|` +
	`\bsync(?:ing)?\b.{0,40}\bfork\b|` +
	// hivecommons/hive#24385: the contributor's own GitHub credential refused
	// by policy ("GH_TOKEN fine-grained token lifetime exceeds 366 days",
	// "org rejects PAT", "upstream PR could not be created because ... PAT").
	// Each names the contributor's credential (contributorCredentialNoun),
	// never a repository secret or setting, which stays an owner-action block.
	contributorCredentialNoun + `.{0,120}\b(?:lifetime|expir(?:ed|es|y|ation)|revoked|rejected|refused|not (?:allowed|accepted|permitted)|forbidden|denied|invalid|disallow(?:s|ed)?|policy|exceeds?)\b|` +
	`\b(?:org|organi[sz]ation)s?\b.{0,40}\b(?:rejects?|rejected|refuses?|refused|forbids?|forbidden|blocks?|blocked|disallows?|disallowed|does not (?:allow|accept)|doesn't (?:allow|accept))\b.{0,40}` + contributorCredentialNoun + `|` +
	`(?:\b(?:cannot|can't|could not|couldn't|unable to|failed to)\s+(?:create|open)\b.{0,60}\b(?:PR|pull request)s?\b|\b(?:PR|pull request)s?\b.{0,60}\b(?:could not|couldn't|cannot|can't) be (?:created|opened)\b).{0,120}(?:` + contributorCredentialNoun + `|\bHTTP\s*40[13]\b|\b40[13]\b)` +
	`)`)

// contributorCredentialNoun names the contributor's own GitHub credential:
// the GH_TOKEN the agent runs with, a personal access token, or "my token".
// A bare "token" or GITHUB_TOKEN is left out on purpose: those are as often a
// repository secret or the Actions token, whose fix is an owner's
// (hivecommons/hive#24385).
const contributorCredentialNoun = `(?:\bGH_TOKEN\b|\bPATs?\b|\bpersonal access tokens?\b|\bfine[\s-]grained (?:personal access )?tokens?\b|\b(?:my|the contributor'?s?|the task) (?:GitHub |gh |own )?(?:token|credentials?)\b)` // #nosec G101 -- a regex fragment that matches the words "token"/"credential" in text, not a credential value

// toolingBlockedReleaseTimeout bounds the detached GitHub work the release
// does: one label removal, one comment search, at most one comment.
const toolingBlockedReleaseTimeout = 30 * time.Second

// toolingBlockedReleaseMarker tags the release comment so it is posted once
// per issue and a later reader (human or hive) can find it.
const toolingBlockedReleaseMarker = "<!-- hive:blocked-released kind=tooling -->"

// isBlockedVerdictToolingFailure reports whether a blocked verdict's reason
// describes the contributor's own tooling failing rather than an external
// dependency.
func isBlockedVerdictToolingFailure(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false
	}
	return blockedVerdictToolingFailurePattern.MatchString(reason)
}

// reasonlessBlockedReleaseMarker tags the release comment for a blocked
// verdict that gave no reason at all.
const reasonlessBlockedReleaseMarker = "<!-- hive:blocked-released kind=no-reason -->"

// nothingCheckableBlockedReleaseMarker tags the release comment for a blocked
// verdict whose reason names nothing the hive can check (hivecommons/hive
// #29179): the report is refused and the issue stays actionable.
const nothingCheckableBlockedReleaseMarker = "<!-- hive:blocked-released kind=nothing-checkable -->"

// blockedReportMustNamePrompt is the task-prompt half of that refusal
// (hivecommons/hive#29179, rule 3): it tells the worker what a blocked report
// has to name — an issue or pull request, a person's action, an outside event
// or a date — and that one naming nothing the hive can check is refused, so
// the issue stays workable. The relay (bin/contributor-relay.js) and the hub
// (reclassifyToolingBlockedVerdict below) both refuse such a report; the task
// prompt (contribute_task_prompt.go) says so before the worker prints one.
const blockedReportMustNamePrompt = "A blocked report must NAME what it waits on — an issue or pull " +
	"request, a person's action, an outside event or a date. One that " +
	"names nothing the hive can check ('cannot proceed', 'too complex', " +
	"'out of scope') is refused: it changes nothing, and the issue is " +
	"offered to another contributor. "

// blockedVerdictFooterLineRE matches the lines a relay appends to every
// comment (`---`, the 🐝 Hive Agent footer): they say nothing about what
// the issue waits on.
var blockedVerdictCommentRE = regexp.MustCompile(`(?s)<!--.*?-->`)

var blockedVerdictFooterLineRE = regexp.MustCompile(`(?i)^\s*(?:-{3,}|.*🐝.*|.*\*\*hive agent\*\*.*)\s*$`)

// isBlockedVerdictReasonless reports whether a blocked verdict's reason says
// nothing: empty, or only HTML comments, footer lines and punctuation.
// projectbluefin/utah#1002 was labelled `blocked` 30 seconds after a relay
// comment that was the footer alone; nothing could say what it waited on.
// A step request marker is not noise of that kind: it is an ask in comment
// form — the structured way a worker asks the hive for one of its own steps
// (hivecommons/hive#27719) — so a reason carrying one is not reasonless
// however little else it says, and isBlockedVerdictNothingCheckable reads the
// step and keeps the report (a marker naming no requestable step falls to the
// nothing-checkable ground below, which refuses it with its own note).
func isBlockedVerdictReasonless(reason string) bool {
	if blocker.HasStepRequest(reason) {
		return false
	}
	reason = blockedVerdictCommentRE.ReplaceAllString(reason, " ")
	for _, line := range strings.Split(reason, "\n") {
		if blockedVerdictFooterLineRE.MatchString(line) {
			continue
		}
		for _, r := range line {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

// hivecommons/hive#29179, rule 3: a worker's blocked report that names
// nothing the hive can check is refused — no item, person, date, outside
// event, ask, hive step or CI — so the issue stays workable. Such a report
// from a relay older than the refusal already applied the `blocked` label
// with an owner-action marker nothing can lift; the hub lifts it here, as it
// does for a tooling failure. Every pattern below names something CHECKABLE;
// a reason matching none of them is the refusal set ("cannot proceed", "too
// complex", a bare giving-up). The hive-step ask is the one check that is not
// a regex: blocker.HiveStepFor (src/pkg/blocker/step_request.go) is the Go
// copy of the relay's isHiveStepBlockedReason, and a reason asking for one of
// the hive's own automatic steps names something the hive can check (and do).
// Keep in sync with isNothingCheckableBlockedReason in
// bin/contributor-relay.js, which refuses the report at the relay before any
// label is written. A tooling-failure reason is never refused on this ground:
// the callers below classify it first (isBlockedVerdictToolingFailure), and so
// does the lane path's recordLaneIssueBlockedOutcome
// (worker_finding_blocked_on.go), the same guard the relay's
// detectHiveVerdicts has.
var (
	blockedCheckableItemRE    = regexp.MustCompile(`(?i)\b[\w.-]+/[\w.-]+#\d+|(?:^|[\s(])#\d+|\bupstream\b|\brelease[sd]?\b|\bpublish(?:es|ed|ing)?\b`)
	blockedCheckablePersonRE  = regexp.MustCompile(`(?i)\b(?:persons?|people|humans?|owners?|maintainers?|admins?(?:istrators?)?|operators?)\b`)
	blockedCheckableDateRE    = regexp.MustCompile(`(?i)\b(?:[12][0-9]{3}-(?:0?[1-9]|1[0-2])-(?:0?[1-9]|[12][0-9]|3[01])|(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+[0-9]{1,2}|[0-9]{1,2}\s+(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*|(?:in|after|within)\s+[0-9]+\s+(?:day|week|month|year)s?|next\s+(?:week|month|quarter|year)|end\s+of\s+(?:the\s+)?(?:week|month|quarter|year)|q[1-4](?:\s+[12][0-9]{3})?)\b`)
	blockedCheckableWaitRE    = regexp.MustCompile(`(?i)\b(?:wait(?:s|ing|ed)?\s+(?:on|for|until)|depend(?:s|ent|ed)?\s+on|await(?:s|ing|ed)?|rel(?:y|ies|ied)\s+on|block(?:s|ed|ing)?\s+(?:on|by|until)|held\s+until|not\s+before|no\s+sooner\s+than|pending)\b`)
	blockedCheckableAskRE     = regexp.MustCompile(`(?i)\b(?:need(?:s|ed|ing)?|requir(?:e|es|ed|ing)|must|missing|lack(?:s|ed|ing)?|without|has\s+no|have\s+no|there\s+is\s+no|not\s+(?:possible|supported|available|implemented|written|documented|ready)|cannot\s+be|can'?t\s+be|no\s+way\s+to|grant(?:s|ed|ing)?|permissions?|access|approv(?:e|es|al|als|ed|ing)|enable(?:d|s)?|allow(?:s|ed|ing)?|configur(?:e|ed|ation|ations)|settings?|instal(?:l|led|ls)|secrets?|credentials?|reject(?:s|ed|ion|ions)?|refus(?:e|es|ed|al)|deni(?:ed|es)|fail(?:s|ed|ure|ures)?|errors?|expired|unavailable|disabled)\b`)
	blockedCheckableOutsideRE = regexp.MustCompile(`(?i)\b(?:outside|external|vendor(?:s|ed)?|third[-\s]party)\b`)
	blockedCheckableStepRE    = regexp.MustCompile(`(?i)\bre-?run|rebas(?:e|es|ed|ing)|/retest|merge\s+the\s+base|open\s+(?:the|a)\s+pull\s+request`)
	blockedCheckableCIRE      = regexp.MustCompile(`(?i)\b(?:ci|checks?|workflows?|jobs?|builds?|pipelines?)\b`)
)

// isBlockedVerdictNothingCheckable reports whether a blocked verdict's reason
// names nothing the hive can check: no item, person, date, wait, ask, outside
// event, hive step or CI. Empty is left to isBlockedVerdictReasonless, which
// is checked first and has its own release note.
func isBlockedVerdictNothingCheckable(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false
	}
	// A reason that asks for one of the hive's own automatic steps (a re-run,
	// a rebase, "update the branch with its base", a `hive:request step=`
	// marker) names a step the blocked sweep takes itself
	// (hivecommons/hive#27719): checkable, so not refused. The relay's
	// isHiveStepBlockedReason is the JS copy of this check.
	if _, ok := blocker.HiveStepFor(reason); ok {
		return false
	}
	for _, re := range []*regexp.Regexp{
		blockedCheckableItemRE, blockedCheckablePersonRE, blockedCheckableDateRE,
		blockedCheckableWaitRE, blockedCheckableAskRE, blockedCheckableOutsideRE,
		blockedCheckableStepRE, blockedCheckableCIRE,
	} {
		if re.MatchString(reason) {
			return false
		}
	}
	return true
}

// reclassifyToolingBlockedVerdict demotes to idle a blocked verdict whose
// reason is a contributor-side tooling failure, that gives no reason at all,
// or that names nothing the hive can check (hivecommons/hive#29179: the
// report is refused and the issue stays workable). reportedPR is the pull
// request URL the report carries beside it, if any: a report that stands
// beside a pull request names that pull request (hivecommons/hive#27874,
// #27909 — a draft left beside the report, or a pull request opened before
// the task), so the nothing-checkable ground does not refuse it and the
// hub's beside-PR booking decides what the report becomes. The tooling and
// reasonless grounds still apply beside a pull request. The second return
// reports whether it did so; every other verdict passes through unchanged.
func reclassifyToolingBlockedVerdict(verdict, reason, reportedPR string) (string, bool) {
	if verdict != completionVerdictBlocked {
		return verdict, false
	}
	if isBlockedVerdictToolingFailure(reason) || isBlockedVerdictReasonless(reason) ||
		(isBlockedVerdictNothingCheckable(reason) && strings.TrimSpace(reportedPR) == "") {
		return completionVerdictIdle, true
	}
	return verdict, false
}

// blockedReleaseMarker is the release comment's marker for reason. A
// tooling-failure reason keeps the tooling marker even when its vocabulary
// matches no checkable regex ("HTTP 403"): the tooling ground is checked
// first, so a push refusal is never mislabelled as a report that named
// nothing (the relay's detectHiveVerdicts guards nothingCheckable the same
// way).
func blockedReleaseMarker(reason string) string {
	if isBlockedVerdictReasonless(reason) {
		return reasonlessBlockedReleaseMarker
	}
	if !isBlockedVerdictToolingFailure(reason) && isBlockedVerdictNothingCheckable(reason) {
		return nothingCheckableBlockedReleaseMarker
	}
	return toolingBlockedReleaseMarker
}

// toolingBlockedReleaseComment is the one comment the hub leaves when it lifts
// a tooling-failure `blocked` label. The marker makes the post idempotent.
func toolingBlockedReleaseComment(reporter, reason string) string {
	reporter = strings.TrimSpace(reporter)
	who := "a contributor's agent"
	if reporter != "" {
		who = "@" + reporter + "'s agent"
	}
	if isBlockedVerdictReasonless(reason) {
		return fmt.Sprintf("%s\nHive: %s reported this issue blocked but gave no reason, so nothing names what it would wait on. The `%s` label it applied has been removed and the issue stays actionable for other contributors.",
			reasonlessBlockedReleaseMarker, who, blockedWorkflowLabel)
	}
	// The tooling ground is checked first (see blockedReleaseMarker): a
	// tooling reason whose vocabulary matches no checkable regex keeps the
	// tooling comment and its credential-problem signal.
	if !isBlockedVerdictToolingFailure(reason) && isBlockedVerdictNothingCheckable(reason) {
		return fmt.Sprintf("%s\nHive: %s reported this issue blocked, but the reason names nothing the hive can check — no issue or pull request, person's action, outside event or date — so the report is refused. The `%s` label it applied has been removed and the issue stays actionable for other contributors. Reported reason: %s",
			nothingCheckableBlockedReleaseMarker, who, blockedWorkflowLabel, sanitizeReportedReason(reason))
	}
	reason = sanitizeReportedReason(reason)
	body := fmt.Sprintf("%s\nHive: %s reported this issue blocked, but the reason describes the contributor's own tooling rather than an external dependency, so the `%s` label it applied has been removed and the issue stays actionable for other contributors. Reported reason: %s",
		toolingBlockedReleaseMarker, who, blockedWorkflowLabel, reason)
	if reason == "" {
		body = strings.TrimSuffix(body, " Reported reason: ")
	}
	return body
}

// releaseToolingBlockedIssue lifts the `blocked` label a relay applied for a
// tooling-failure verdict and leaves the release comment once. Runs detached
// from the read loop; callers `go` it. A missing GitHub client or an API
// error is logged — the verdict has already been booked as idle, so the
// cooldown still re-offers the issue; only the label gate would then need a
// human.
func (h *ContributeWSHub) releaseToolingBlockedIssue(task *WSTaskAssign, reporter, reason string) {
	if h == nil || task == nil || task.Kind != "issue" || task.Repo == "" || task.Number <= 0 || task.ExternalID != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolingBlockedReleaseTimeout)
	defer cancel()
	err := h.releaseToolingBlockedLabel(ctx, task.Repo, task.Number, reporter, reason)
	if err != nil {
		h.logger.Warn("[contribute-ws] tooling-failure blocked verdict: could not release the blocked label",
			"repo", task.Repo, "number", task.Number, "reporter", reporter, "error", err)
		return
	}
	h.logger.Info("[contribute-ws] tooling-failure blocked verdict: released the blocked label",
		"repo", task.Repo, "number", task.Number, "reporter", reporter)
}

func (h *ContributeWSHub) releaseToolingBlockedLabel(ctx context.Context, repo string, number int, reporter, reason string) error {
	if h.toolingBlockedReleaser != nil {
		return h.toolingBlockedReleaser(ctx, repo, number, reporter, reason)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return ghpkg.ErrNoGitHubClient
	}
	client := h.server.deps.GHClient
	ours, err := client.BlockedLabelAppliedByHive(ctx, repo, number)
	if err != nil {
		return err
	}
	if !ours {
		// A human-applied `blocked` is theirs to lift.
		return nil
	}
	if err := client.RemoveLabel(ctx, repo, number, blockedWorkflowLabel); err != nil {
		return err
	}
	posted, err := client.IssueCommentsContain(ctx, repo, number, blockedReleaseMarker(reason))
	if err != nil {
		return err
	}
	if posted {
		return nil
	}
	return client.CreateIssueComment(ctx, repo, number, toolingBlockedReleaseComment(reporter, reason))
}
