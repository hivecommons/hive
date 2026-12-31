package delegatedecision

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// The decision glossary: every rule slug, verdict/action and blocker reason
// the delegate (or the merge queue it hands off to) can name, in plain words
// an operator who has never read the hive's source can act on. This is the
// ONE source for operator-facing text — the dashboard toast and popover,
// the PR comment, the tooltip and the JS mirror in index.html
// (STAGE_TRACKER_DECISION_GLOSSARY, checked against GlossaryJSON by test)
// all read it — so a slug such as `contributor-offline` or `supersede` is
// never shown bare. Owner evidence (2026-10-28, hivecommons/hive#14822):
// "I have no idea what I need to do from the language and comments in
// there. a) why couldn't hive decide, b) what does supersede mean?"

// GlossaryKind classifies an entry.
type GlossaryKind string

// Glossary entry kinds.
const (
	// GlossaryRule is a Decision.Rule slug (why the delegate chose).
	GlossaryRule GlossaryKind = "rule"
	// GlossaryAction is a verdict or action the delegate takes (what it chose).
	GlossaryAction GlossaryKind = "action"
	// GlossaryReason is a lane / park reason that stops the chosen action
	// from taking effect (why it is stuck).
	GlossaryReason GlossaryKind = "reason"
)

// GlossaryEntry is one slug in plain words. Plain is a short phrase that
// fits a toast headline in parentheses ("adopted (the author hasn't been
// reachable since the nudge)"); Detail is one full sentence for a
// popover, tooltip or PR comment. Aliases are other spellings of the same
// slug (lane tokens, label names) that resolve to this entry.
type GlossaryEntry struct {
	Slug   string       `json:"slug"`
	Kind   GlossaryKind `json:"kind"`
	Plain  string       `json:"plain"`
	Detail string       `json:"detail"`
	// IssuePlain / IssueDetail are the words for the same slug when the
	// item is an ISSUE; empty means Plain / Detail fit both kinds. A
	// decision of `approve` on a PR is "approved for merge"; on an issue
	// nothing merges — it is "approved to proceed — an agent may claim
	// it" (hive's own spoke showed the PR words on issue #15021).
	IssuePlain  string   `json:"issue_plain,omitempty"`
	IssueDetail string   `json:"issue_detail,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
}

// Slugs the glossary and its callers share. Rule slugs live beside the
// rules in policy.go / llm.go; these are the action and reason slugs the
// stuck-decision path coins.
const (
	GlossarySupersede      = "supersede"
	GlossaryAdopt          = "adopt"
	GlossaryChangesRequest = "changes_requested"
	GlossarySentinel       = "sentinel"
	GlossaryConflicting    = "conflicting"
	GlossaryCIRed          = "ci-red"
	GlossaryAuthorOnline   = "author-online"
	GlossaryHold           = "hold"
	GlossaryDCO            = "dco"
	GlossaryNeedsHuman     = "needs-human"
	GlossaryNoEffect       = "no-effect"
	GlossaryAdoptionOff    = "adoption-disabled"
	GlossaryStillParked    = "still-parked"
	GlossaryBehind         = "behind"
	GlossaryNotMergedYet   = "not-merged-yet"
	GlossaryNotClosedYet   = "not-closed-yet"
	GlossaryNoNewCommit    = "no-new-commit"
	// Author-lane reasons for a recorded direction: who was told, and what
	// the lane last did (hivecommons/hive#24094 / #24152).
	GlossaryAuthorLaneWaiting   = "author-lane-waiting"
	GlossaryAuthorLaneFailed    = "author-lane-failed"
	GlossaryAuthorLaneMissing   = "author-lane-missing"
	GlossaryAuthorLaneNewCommit = "author-lane-new-commit"
	GlossarySelfDecision        = "self-decision-read-as-changes"
	GlossaryEffectUnknown       = "effect-unknown"
	GlossaryHumanMerge          = "human-merge" // 090: no lane vouches for the author (hivecommons/hive#15078)
	// Adoption-execution reasons (hivecommons/hive#15188): what the
	// adoption engine did with a recorded adopt-supersede.
	GlossaryWorkflowPath      = "workflow-path"
	GlossaryAdoptionExecuting = "adoption-executing"
	GlossaryAdoptionUndone    = "adoption-undone"
	GlossaryBlocker           = "blocker"
	GlossaryParkLabelStuck    = "park-label-stuck" // 045 park label outlived the approval it recorded (hivecommons/hive#15252)
	glossaryFallbackUnknown   = "the hive did not say why"
)

var glossary = []GlossaryEntry{
	// Rules — why the delegate chose what it chose.
	{Slug: RuleContributorOffline, Kind: GlossaryRule, Plain: "the author hasn't been reachable since the nudge",
		Detail: "The PR's author (or their clanker or hive) has been offline since the hive nudged them, so the hive takes the work over instead of waiting. The decision itself names which: the author's clanker, a connected hive, or the author."},
	{Slug: RuleCoveredByOtherPR, Kind: GlossaryRule, Plain: "a person's or the hive's PR already covers the issue; closed as a duplicate, not adopted",
		Detail: "Another open PR from a person or from the hive covers the same issue (or a person or the hive holds a live claim on it). Adoption takes over work a contributor abandoned, and this work is not abandoned, so the hive closes the contributor PR as a duplicate with a thank-you note and credit instead of opening a copy beside it. Green first, then earlier-opened only breaks ties between PRs of equal trust."},
	{Slug: RuleAlreadyFixed, Kind: GlossaryRule, Plain: "the issue was already fixed by a merged PR; closed as superseded",
		Detail: "The issue this PR fixes is already closed and a merged PR closed it (or a merged PR declares it supersedes this one), so nothing is left to deliver. The hive closes the PR as superseded with a note naming the merging PR and any files only the closed one changed; it never adopts it. A person's own PR is closed once somebody confirms the close in the preview."},
	{Slug: RuleMergeableAsIs, Kind: GlossaryRule, Plain: "mergeable and green; approved as it is, no adoption",
		Detail: "The head is mergeable with green CI, so no adoption is needed: the hive approves it as it is, and it merges by the repo's merge path — the merge queue where the hive merges, a person where the repo's auto-merge is off."},
	{Slug: RuleRebaseThenMerge, Kind: GlossaryRule, Plain: "only conflicts block it; a rebase then merge",
		Detail: "Conflicts are the only blocker. The unattended rebase-then-merge path lands with hivecommons/hive#15104; until then the ladder records this rung and moves on."},
	{Slug: RuleReturnToContributor, Kind: GlossaryRule, Plain: "the author's clanker or hive is connected; returned to them with the fix list",
		Detail: "The author's clanker or hive is connected (or has picked the rework up), so the hive hands the PR back to them with the exact fix list instead of adopting it."},
	{Slug: RuleBlockerResolved, Kind: GlossaryRule, Plain: "what the issue was blocked on is done",
		Detail: "Every issue it waited on is closed and every pull request it waited on is merged, so the hive took the blocked label off."},
	{Slug: RuleStaleClaim, Kind: GlossaryRule, Plain: "the worker's claim showed no progress",
		Detail: "A worker held the issue past the claimed stage's expected time with no open pull request — none was opened, or the one the claim waited on closed or merged — and no recent comment, so the hive released the claim and other workers may take it."},
	{Slug: RuleClaimAlreadyDone, Kind: GlossaryRule, Plain: "the hive had already verified the work as done",
		Detail: "The issue carried the hive's own verified-done label, so the hive closed it."},
	{Slug: RuleProposalAccepted, Kind: GlossaryRule, Plain: "the proposal says what done means, so it was accepted as written",
		Detail: "An open proposal with acceptance criteria, or with evidence of the problem it prevents, is accepted as written and offered to workers."},
	{Slug: "dedupe", Kind: GlossaryRule, Plain: "an older issue already tracks this",
		Detail: "An older issue already tracks the same work; one thread keeps it moving."},
	{Slug: "fix-then-merge", Kind: GlossaryRule, Plain: "the branch isn't mergeable yet",
		Detail: "The branch cannot merge as it is (conflicts, red CI or a missing sign-off); the hive told the author agent exactly what to fix."},
	{Slug: RuleAdoptedFixer, Kind: GlossaryRule, Plain: "the hive adopted this PR; its own fixer addresses the finding",
		Detail: "The hive adopted this PR in place and owns its branch, so the reviewer's finding and any blocker go to the hive's own fixer — not back to the contributor and not to a person. No action is needed."},
	{Slug: RuleAdoptedSecurityFinding, Kind: GlossaryRule, Plain: "the hive adopted this PR, but the security finding is a person's call",
		Detail: "The hive adopted this PR in place, but the reviewer's finding is the security review's. That policy call is a person's: read the finding and reply /hive decision with the instruction for the hive's fixer, or close the PR."},
	{Slug: RuleAdoptedPushRefused, Kind: GlossaryRule, Plain: "the hive adopted this PR but cannot push its branch",
		Detail: "The hive adopted this PR, but it cannot push the branch: it recorded fork-rehome-refused, the fork allows no maintainer edits or the PR changes a fenced file (" + prstage.FencedFileList + " — the workflow-file fence's list), or its fixer reported the push was refused. Where the hive can move the head itself (an editable fork whose diff leaves fenced files alone, with no sentinel alert, hold or pause, reviewer hand-off or fork-guarded check; a test-deleting diff keeps its merge a person's) it now takes the work over on its own branch instead of asking anyone; where a guard holds (a locked fork, a workflow-path change, a hold or hive-pause/<id> pause, an open sentinel alert, a reviewer hand-off, a step the App cannot take), the author is offline, so a person pushes the fix or closes the PR."},
	{Slug: RuleAbandonedStale, Kind: GlossaryRule, Plain: "the PR went quiet past the abandon threshold; close it as stale or take it over",
		Detail: "A contributor PR parked waiting on its author (071) or on an adoption the hive could not push (085) has had no push, comment or review from anyone but the hive for longer than governor.labels.stage.abandon_after. Nothing the hive can do moves it. The hive recommends closing it as stale, with a note on how to reopen, or a person taking it over; it never closes or takes it over on its own."},
	{Slug: RuleReReviewPending, Kind: GlossaryRule, Plain: "the reviewer who asked for changes has to look again; there is nothing left to fix",
		Detail: "The author pushed after the change request, or the review was requested again, and nothing else is owed on this head. GitHub keeps the old change request blocking until that reviewer reviews again or a maintainer dismisses it, so sending the PR back would give a worker nothing to do. The hive recommends the re-review and keeps the PR parked; it never dismisses a person's review."},
	{Slug: RuleReviewerHandoff, Kind: GlossaryRule, Plain: "the adjudicator handed this head to a maintainer; the step it named is shown, not sent to a worker",
		Detail: "The reviewer lane's adjudicator ruled on exactly this head and handed it to a maintainer with one named step (a job only a maintainer can re-run, a fix that belongs on the base branch, and the like). Neither the author nor a worker can take that step, so the hive shows it and keeps the PR parked instead of sending someone to make CI green. Do the step, then reply /hive approve or remove the reviewer-handoff and needs-human labels; a new head voids the hand-off and the ordinary rules apply again."},
	{Slug: RuleReviewerHandoffConfirmed, Kind: GlossaryRule, Plain: "the hand-off's step was to confirm the adjudicator's own repair or de-escalation; the hive carried it out",
		Detail: "The adjudicator's hand-off asked a maintainer to confirm its own repair or de-escalation and reply /hive approve. The head is green with nothing else owed and the needs-human it kept was the hive's own — the one hold /hive approve lifts — so the hive carried that confirmation out itself: reviewer-passed on, reviewer-handoff off, and the head released. The merge still waits on every ordinary gate."},
	{Slug: RuleForkGuard, Kind: GlossaryRule, Plain: "only a fork-guarded check is red; a maintainer's step, not the author's or the hive's fixer's",
		Detail: "Every red check on this fork PR refuses it only because its head is in a fork, and nothing else is owed. Neither the author nor the hive's fixer can turn such a check green, since both push to the fork's branch, so the hive hands the PR to neither. It recommends that a maintainer review the change, then do what the check's own message asks (run or admit it for this head, or push the branch to the base repository), or close the PR. The PR stays parked. When other items are owed too, they go to their owner as usual and the direction names the fork-guarded check as the maintainer's step after them."},
	{Slug: RuleReturnToAuthor, Kind: GlossaryRule, Plain: "a person pushed this PR; the hive asked them, not adopted it",
		Detail: "The PR was pushed by a person (author/human or one of this hive's owners), so the hive never adopts it. It told the author by name what to fix (rebase, sign-off, CI) and relayed the reviewer's question."},
	{Slug: RuleTrustedAuthorChangeRequest, Kind: GlossaryRule, Plain: "a change request on a trusted author's own PR; the hive posts it itself, never a note to the author",
		Detail: "The PR was pushed by a trusted author (one of this hive's owners, or a writer on the repository), so the person a change request would go to is the owner the dialog asks. The hive posts the change request itself, in its own words, and records the direction for the author's own agent to carry; if nothing carries it, the takeover clock takes the work over. Nobody is asked to approve a note to themselves (hivecommons/hive#27736)."},
	{Slug: RuleHumanOnly, Kind: GlossaryRule, Plain: "only a person can answer this; the hive keeps it parked for the owner",
		Detail: "The ask is a person's alone: a security review routed the change to a person, or the issue carries the human-only marker or label. A default approve would hand it to an agent that cannot act on it, so the hive labels it needs-owner and leaves it parked until a person decides or closes it."},
	{Slug: RuleSecurityReadOnlyScopes, Kind: GlossaryRule, Plain: "the security hold was only an added read-only workflow permission; proved from the diff and released",
		Detail: "The security review handed this PR to a person only because the workflow newly grants a permission at read level. The hive proved from the diff that read-level permission lines are the entire change — never write, never id-token, no triggers, no new actions — that every other perspective approved, and that checks are green, so it released the hold itself. The decision text and the audit row name the exact permission lines. Off unless the operator turns on decisions.delegate.requires_human_default_approve.read_only_scopes."},
	{Slug: "owner-only", Kind: GlossaryRule, Plain: "only the hive owner can do this",
		Detail: "This needs a secret, token or organization permission that only the hive owner holds; the hive cannot do it for you.", Aliases: []string{"owner_only"}},
	{Slug: RuleOnePRPerIssue, Kind: GlossaryRule, Plain: "two PRs fix the same issue; the merge queue keeps one",
		Detail: "Two open PRs declare the same closing issue. The merge queue carries one PR per issue — a green head first, then the earlier-opened — and the other closes as superseded with credit."},
	{Slug: "prefer-contributor", Kind: GlossaryRule, Plain: "a contributor's PR and a hive PR do the same work",
		Detail: "A contributor's PR and a hive-authored PR cover the same work; the hive prefers the contributor's when it is mergeable and current."},
	{Slug: "rail-hold", Kind: GlossaryRule, Plain: "the item is on hold",
		Detail: "The item carries the hold label; the hive never acts on a held item until a person releases the hold."},
	{Slug: "sentinel-trusted", Kind: GlossaryRule, Plain: "security-sensitive files changed, but the author is trusted",
		Detail: "Security-sensitive files changed; because the author is trusted the hive approved, but a person must still remove the sentinel label before it merges."},
	{Slug: "sentinel-untrusted", Kind: GlossaryRule, Plain: "security-sensitive files changed; a maintainer must approve",
		Detail: "Security-sensitive files changed in a PR from an author without write access; a maintainer must review and approve it."},
	{Slug: "hive-policy", Kind: GlossaryRule, Plain: "this changes the hive's own rules",
		Detail: "This changes the hive's own settings, governance or security posture; the hive only recommends and the owner confirms."},
	{Slug: "workflows-handoff", Kind: GlossaryRule, Plain: "handed to the lane whose token can push workflow files",
		Detail: "The App grants workflows: write. The issue is routed to a capable lane for the next scheduler pass."},
	{Slug: "capability-gap", Kind: GlossaryRule, Plain: "the GitHub App lacks a permission; deciding cannot clear it",
		Detail: "The blocker is a missing GitHub App permission (for example `workflows`). Approving a direction would only re-apply needs-human, so the park stays until the owner grants the permission or a person applies the change. A claim that workflow files cannot be pushed is not a gap when the hive checked that it can push them in that repository: the App installation grants `workflows: write` and an enabled lane whose token carries it serves the repository."},
	{Slug: "review-backlog", Kind: GlossaryRule, Plain: "the PR closed without merging, so the issue stays open",
		Detail: "The fixing PR closed unmerged; the issue stays open and is re-triaged rather than auto-closed."},
	{Slug: RuleVerifiedDone, Kind: GlossaryRule, Plain: "the hive had already verified the issue is done; closed as completed",
		Detail: "The hive verified this issue is done but had not closed it, and the row asked whether to. The hive closed it as completed; reopen it if work remains."},
	{Slug: "flaky-test", Kind: GlossaryRule, Plain: "a flaky test, quarantined with a retry",
		Detail: "The failure is a flaky test: it is quarantined with a retry and a separate deflake task is filed, so it blocks nothing."},
	{Slug: "ci-ratchet", Kind: GlossaryRule, Plain: "a CI hygiene gate, landed as a ratchet",
		Detail: "A new CI hygiene gate lands as a ratchet: it records today's baseline and fails only on increases, so existing work is never blocked."},
	{Slug: "design-proposal", Kind: GlossaryRule, Plain: "a proposal with clear acceptance criteria, accepted as written",
		Detail: "The proposal states concrete acceptance criteria, so it is accepted as written; anything not stated keeps today's behaviour."},
	{Slug: "reporter-trust", Kind: GlossaryRule, Plain: "the hold on an unknown reporter is cleared because the fix is sound",
		Detail: "The PR was held until the reporter's trust was known; its fix is green and mergeable, so the hold is cleared."},
	{Slug: "small-low-risk", Kind: GlossaryRule, Plain: "a small, low-risk change on a green branch",
		Detail: "The change is small and low-risk (docs, CI pins, text, workflow hygiene) and CI is green, so it is approved."},
	{Slug: "selfreport-operator-action", Kind: GlossaryRule, Plain: "a spoke self-report only its operator can fix; not code work",
		Detail: "The issue is a fleet self-report (expired login, credentials, disk, network, App setup) whose remedy is on the reporting spoke. The hive tells that spoke's owner what to do and keeps it out of the actionable set; no agent is sent to code."},
	{Slug: "proposal-approve-evidence", Kind: GlossaryRule, Plain: "a proposal backed by an incident or a repeated class; approved",
		Detail: "The hive-filed proposal names an incident it would have prevented, or prior instances of the same class fixed one at a time, so its cost is justified and it is approved as proposed."},
	{Slug: "proposal-not-now", Kind: GlossaryRule, Plain: "a hive-filed proposal with no incident or recurrence behind it; declined for now",
		Detail: "The proposal shows neither an incident it would have prevented nor a repeated class it would end, so its value is speculative. The hive declines it for now and closes it as not planned; re-propose with evidence."},
	{Slug: RuleAdvisoryResolved, Kind: GlossaryRule, Plain: "a hive advisory whose items are all resolved; closed as completed",
		Detail: "The issue is a hive advisory (a dedupe checklist or triage note) and every item it lists is closed or merged, so nothing is left to read; the hive closes it as completed."},
	{Slug: RuleAdvisoryInProgress, Kind: GlossaryRule, Plain: "a hive advisory the hive is still working; nothing to decide",
		Detail: "The issue is a hive advisory whose items are still being worked: the sweep ticks each as it closes or merges and closes the advisory when all are resolved. Nothing is written and nobody is parked on it."},
	{Slug: RuleRecommendedOption, Kind: GlossaryRule, Plain: "the issue offers options and recommends one; the hive went with that one",
		Detail: "The issue asks its owner to choose between options and recommends one. The hive went with the recommended option and named it in the recorded decision, so the agent that claims the issue builds that option, not one it picks itself."},
	{Slug: RuleCompetingOptions, Kind: GlossaryRule, Plain: "the issue asks a person to choose between options; the hive does not pick",
		Detail: "The issue offers competing options and recommends none. Choosing between them is the owner's call, so the hive did not decide: use Give direction to name the option, or reply `/hive decision <option>` on the issue."},
	{Slug: RuleCIPending, Kind: GlossaryRule, Plain: "CI is still running on this branch; nothing to decide yet",
		Detail: "The pull request's checks have not finished and none has failed, so there is no fix to ask for and no green head to approve. The hive writes nothing and leaves it parked; decide again once the checks finish."},
	{Slug: RuleMidFlight, Kind: GlossaryRule, Plain: "checks or review are still running on this branch's current head; nothing decided",
		Detail: "CI is running, or the review of the current head is queued or unfinished, so a decision now would rest on a head nobody has finished checking. The hive writes nothing; decide once CI and review finish on that head."},
	{Slug: "default-approve", Kind: GlossaryRule, Plain: "no special rule applies; the hive took its own recommendation",
		Detail: "No owner rule singles this issue out, so the hive went with its own recommendation — the reversible choice that keeps work moving."},
	{Slug: "default-release", Kind: GlossaryRule, Plain: "no special rule applies; a green branch is approved",
		Detail: "No owner rule holds this PR back; its branch is green and a merge is reversible, so it is approved."},
	{Slug: RuleLLM, Kind: GlossaryRule, Plain: "decided by the hive's model under the owner's rules",
		Detail: "No mechanical rule applied, so the hive's model decided under the owner's standing rules; the same safety rails applied."},

	// Actions / verdicts — what the delegate chose.
	{Slug: GlossarySupersede, Kind: GlossaryAction, Plain: "close this PR and open a fresh hive-authored PR with the same commits",
		Detail:  "Supersede means the hive closes this PR and opens a fresh hive-authored PR carrying the same commits and sign-off, then finishes it itself.",
		Aliases: []string{string(VerdictAdoptSupersede), string(ActionAdoptSupersede), "adopted", "supersede-now", LabelAdoptSupersede}},
	{Slug: GlossaryAdopt, Kind: GlossaryAction, Plain: "hive takes over finishing this PR",
		Detail: "Adopt means the hive takes over finishing this PR: it rebases, fixes CI and merges it, keeping the author's commits and sign-off."},
	{Slug: string(VerdictApprove), Kind: GlossaryAction, Plain: "approved for merge",
		Detail:      "The hive approved it; the merge queue merges it once every check passes.",
		IssuePlain:  "approved to proceed — an agent may claim it",
		IssueDetail: "The hive approved the direction; the issue leaves Needs decision and an agent may claim it. Nothing is merged.",
		Aliases:     []string{"approved", string(ActionApproveReview)}},
	{Slug: string(VerdictDirection), Kind: GlossaryAction, Plain: "told the author agent what to change",
		Detail:      "The hive recorded direction for the author agent, which pushes a new commit with that change.",
		IssuePlain:  "gave direction on the issue",
		IssueDetail: "The hive recorded direction on the issue; the agent that claims it works from that direction.",
		Aliases:     []string{"directed"}},
	{Slug: string(VerdictCloseDuplicate), Kind: GlossaryAction, Plain: "closed as a duplicate",
		Detail: "Closed because an older item already tracks the same work.", Aliases: []string{string(ActionCloseDuplicate)}},
	{Slug: string(VerdictCloseSuperseded), Kind: GlossaryAction, Plain: "closed because another PR carries the work",
		Detail:      "Closed because another PR carries the same work; the author is credited there.",
		IssuePlain:  "closed because another issue carries the work",
		IssueDetail: "Closed because another issue already tracks the same work; the discussion continues there.",
		Aliases:     []string{"closed", "superseded"}},
	{Slug: string(VerdictQuarantineFlaky), Kind: GlossaryAction, Plain: "quarantined the flaky test",
		Detail: "The flaky test is quarantined with a retry and a deflake task is filed."},
	{Slug: string(VerdictAcceptRatchet), Kind: GlossaryAction, Plain: "accepted as a ratchet",
		Detail: "Accepted as a ratchet: baseline recorded now, failures only on increases."},
	{Slug: string(VerdictAcceptProposal), Kind: GlossaryAction, Plain: "accepted the proposal as written",
		Detail: "The proposal is accepted as written with its stated defaults."},
	{Slug: string(VerdictRecommendOnly), Kind: GlossaryAction, Plain: "recommended only; a person confirms",
		Detail: "The hive only recommended; the item stays parked until a person confirms.", Aliases: []string{"recommended"}},
	{Slug: string(VerdictOperatorAction), Kind: GlossaryAction, Plain: "told the spoke owner what to do; nothing for an agent here",
		Detail: "The hive named the spoke owner and the one action they take (for example re-authenticate the provider). The item stays parked, gets no approved-direction, and clears when the report stops recurring."},
	{Slug: string(VerdictNotNow), Kind: GlossaryAction, Plain: "declined for now; closed as not planned",
		Detail:  "The hive declined the proposal for now and closed it as not planned, with the reason and what evidence would reopen it.",
		Aliases: []string{string(ActionCloseNotNow)}},
	{Slug: string(VerdictClose), Kind: GlossaryAction, Plain: "closed as completed; its items are tracked by the hive",
		Detail:  "The hive closed the advisory as completed: every item it listed is resolved, or the hive's sweep tracks the rest.",
		Aliases: []string{string(ActionCloseCompleted)}},
	{Slug: string(VerdictRefused), Kind: GlossaryAction, Plain: "did not decide",
		Detail: "The hive did not decide this item; its safety rails stopped it (for example, the item is on hold)."},
	{Slug: string(ActionCommentDecision), Kind: GlossaryAction, Plain: "recorded the decision on GitHub",
		Detail: "The hive posted the decision as a `/hive decision` comment, the way a maintainer would."},
	{Slug: string(ActionLabelsAdd), Kind: GlossaryAction, Plain: "added labels", Detail: "The hive added labels to the item."},
	{Slug: string(ActionLabelsRemove), Kind: GlossaryAction, Plain: "removed labels", Detail: "The hive removed labels from the item."},
	{Slug: string(ActionLink), Kind: GlossaryAction, Plain: "cross-linked a related item", Detail: "The hive left a comment linking a related issue or PR."},

	// Reasons — why the chosen action has not taken effect.
	{Slug: GlossaryChangesRequest, Kind: GlossaryReason, Plain: "a reviewer asked for changes; a new commit is needed",
		Detail:  "A reviewer asked for changes on this branch. Approving cannot override that: only a new commit, or a maintainer merging by hand, moves it.",
		Aliases: []string{"changes-requested", "contributor-lane:changes-requested", "human-changes-requested", "reviewer-verdict:request_changes", "request_changes"}},
	{Slug: GlossarySelfDecision, Kind: GlossaryReason, Plain: "hive's own decision comment was read as a reviewer asking for changes",
		Detail: "The merge queue read the hive's own `/hive decision` comment as a reviewer asking for changes, so the decision blocked the PR it meant to advance (hivecommons/hive#14822). A new commit or a maintainer merge clears it."},
	{Slug: GlossarySentinel, Kind: GlossaryReason, Plain: "security-sensitive files changed; a maintainer must approve",
		Detail:  "Security-sensitive files changed. The hive never merges until a maintainer reviews and removes the sentinel label.",
		Aliases: []string{"sentinel-alert", "contributor-lane:sentinel-blocked", "sentinel-blocked"}},
	{Slug: GlossaryConflicting, Kind: GlossaryReason, Plain: "the branch conflicts with the base branch",
		Detail: "The branch has merge conflicts with the base branch; it needs a rebase before anything can merge.", Aliases: []string{"dirty", "conflict"}},
	{Slug: GlossaryCIRed, Kind: GlossaryReason, Plain: "CI is failing on this branch",
		Detail: "Required checks are failing on this branch; nothing merges until they are green.", Aliases: []string{"ci-failing", "checks-failing", "red"}},
	{Slug: GlossaryBehind, Kind: GlossaryReason, Plain: "the branch is behind the base branch",
		Detail: "The branch is behind the base branch and must be updated before it can merge."},
	{Slug: GlossaryAuthorOnline, Kind: GlossaryReason, Plain: "the author's clanker or hive is connected, so hive won't take the PR over",
		Detail: "Adoption is for authors whose clanker or hive has gone offline; this author's is connected, so the hive leaves the PR with them."},
	{Slug: GlossaryHold, Kind: GlossaryReason, Plain: "on hold; the hive does nothing until it is released",
		Detail:      "The PR is on hold. The hive does nothing with it until a person releases the hold.",
		IssueDetail: "The issue is on hold. No agent claims it until a person releases the hold."},
	{Slug: GlossaryDCO, Kind: GlossaryReason, Plain: "a commit is missing its sign-off",
		Detail: "A commit on the branch is missing its Developer Certificate of Origin sign-off; the author must sign it off.", Aliases: []string{"dco-missing"}},
	{Slug: GlossaryNeedsHuman, Kind: GlossaryReason, Plain: "marked needs-human; a person must remove the label",
		Detail:  "The item is marked needs-human: automated fixes ran out or a person flagged it. The hive waits until the label is removed.",
		Aliases: []string{"label:needs-human", "requires_human"}},
	{Slug: GlossaryWorkflowPath, Kind: GlossaryReason, Plain: "the PR edits " + prstage.FencedFileList + "; the hive will not publish those edits, so it cannot adopt it",
		Detail:  "The PR changes " + prstage.FencedFileList + ". A workflow or action file would run with this repository's context once pushed to a branch here, and the boundary guard's rule files and golden pins set what that CI enforces, so the hive never publishes those edits on a branch of this repository, whatever the App's permissions. A maintainer pushes the fix to the PR's own branch and merges it, or cherry-picks it onto a maintainer-owned branch, or closes it as superseded.",
		Aliases: []string{"contributor-lane:workflow-path", "adoption-stalled:contributor-lane:workflow-path"}},
	{Slug: "capability:workflows-permission", Kind: GlossaryReason, Plain: "the reporting token cannot push workflow changes",
		Detail: "Check the GitHub App's `workflows: write` grant in App settings and the reporting agent's token tier. The trusted tier carries this permission when the App grants it."},
	{Slug: GlossaryAdoptionExecuting, Kind: GlossaryReason, Plain: "the adoption engine is carrying it out",
		Detail: "The decision is recorded and the adoption engine picks it up on its next stage pass (a few minutes): it pushes the commits to a hive branch and opens the hive's copy. Nothing to do yet."},
	{Slug: GlossaryAdoptionUndone, Kind: GlossaryReason, Plain: "the hive's copy was closed without merging and the adoption was undone",
		Detail: "The hive opened its copy, but the copy was closed without merging and a fresh one could not be opened, so the adoption was undone and the PR is back in its normal flow. Re-run the decision to adopt it again, or act on GitHub."},
	{Slug: GlossaryAdoptionOff, Kind: GlossaryReason, Plain: "adoption is switched off on this hive",
		Detail: "Stage adoption is disabled on this hive (governor.labels.stage.adoption), so a request to take a PR over is never carried out."},
	{Slug: GlossaryBlocker, Kind: GlossaryReason, Plain: "the hive can't do this itself",
		Detail:  "The item is blocked on something the hive cannot do: a permission the GitHub App lacks, or a step only a person may take. No decision clears it; grant the permission (and re-check) or do the step by hand (hivecommons/hive#15099).",
		Aliases: []string{"capability", "human-only"}},
	{Slug: GlossaryParkLabelStuck, Kind: GlossaryReason, Plain: "waiting for your decision; the park label is still on the issue",
		Detail: "The hive approved the issue and applied approved-direction, but the stage/045-needs-decision park label was never removed, so the scanner still skips the issue. Lift the park (it removes the label through the hive's audited label path) or re-evaluate the issue so the stage engine re-reads it."},
	{Slug: GlossaryStillParked, Kind: GlossaryReason, Plain: "the item is still waiting on a person",
		Detail: "The item is still parked for a person's decision; the recorded decision did not move it."},
	{Slug: GlossaryNotMergedYet, Kind: GlossaryReason, Plain: "the merge queue hasn't merged it",
		Detail: "The hive approved it but the merge queue has not merged it; its lane reason says what still blocks it."},
	{Slug: GlossaryNotClosedYet, Kind: GlossaryReason, Plain: "the close didn't land",
		Detail: "The hive decided to close it, but it is still open; the close call did not land."},
	{Slug: GlossaryNoNewCommit, Kind: GlossaryReason, Plain: "no new commit has been pushed",
		Detail: "The hive gave direction, but no new commit has been pushed yet."},
	{Slug: GlossaryAuthorLaneWaiting, Kind: GlossaryReason, Plain: "the author lane was told and has not pushed a new commit",
		Detail: "The hive told the author lane what to change, and that lane has not pushed a new commit on this branch since. It is still the lane's to fix, so nothing is being taken over yet."},
	{Slug: GlossaryAuthorLaneFailed, Kind: GlossaryReason, Plain: "the author lane was told but its run failed",
		Detail: "The hive told the author lane what to change, and that lane's last run reported an error instead of a new commit. The branch is unchanged; re-run the decision or act on GitHub."},
	{Slug: GlossaryAuthorLaneMissing, Kind: GlossaryReason, Plain: "no author lane carries a direction on this PR",
		Detail: "The hive recorded a direction, but this PR has no author agent, clanker or fixer to carry it: a person pushed this branch, so the direction has nowhere to go. Leave a changes-requested review on GitHub or fix it by hand."},
	{Slug: GlossaryAuthorLaneNewCommit, Kind: GlossaryReason, Plain: "a new commit landed since the ask",
		Detail: "The author lane pushed a new commit after the direction was recorded, so the ask was carried out. Any stall is now about CI on the new head, not about the author being silent."},
	{Slug: GlossaryHumanMerge, Kind: GlossaryReason, Plain: "no merge lane vouches for this PR's author; a maintainer merges",
		Detail:  "The PR is ready, but its author is not a collaborator and holds no trusted or merger tier, so no merge lane vouches for them and the hive never merges it unattended. A maintainer approves it (Approve and let hive merge — hive merges on the next tick once CI is green — or Merge PR…), or trusts the author under 👥 Contributors.",
		Aliases: []string{"untrusted-author", "ready-for-human-merge", "contributor-lane:author-association", "author-association"}},
	{Slug: GlossaryNoEffect, Kind: GlossaryReason, Plain: "the decision hasn't taken effect",
		Detail: "The hive recorded this decision, but what it was supposed to cause has not happened within the expected time."},
	{Slug: GlossaryEffectUnknown, Kind: GlossaryReason, Plain: glossaryFallbackUnknown,
		Detail: "The hive could not tell from the lane reason why the decision has not taken effect."},
}

var glossaryIndex = func() map[string]*GlossaryEntry {
	idx := make(map[string]*GlossaryEntry, len(glossary)*2)
	for i := range glossary {
		e := &glossary[i]
		idx[normalizeGlossarySlug(e.Slug)] = e
		for _, a := range e.Aliases {
			idx[normalizeGlossarySlug(a)] = e
		}
	}
	return idx
}()

func normalizeGlossarySlug(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// Glossary returns every entry, sorted by kind then slug.
func Glossary() []GlossaryEntry {
	out := append([]GlossaryEntry(nil), glossary...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Slug < out[j].Slug
	})
	return out
}

// Explain looks a slug (or alias) up. The lane-reason prefix the adoption
// engine adds ("adoption-stalled:…") and a trailing ":detail" are stripped
// before the lookup so a composed lane token still resolves.
func Explain(slug string) (GlossaryEntry, bool) {
	key := normalizeGlossarySlug(slug)
	if key == "" {
		return GlossaryEntry{}, false
	}
	if e, ok := glossaryIndex[key]; ok {
		return *e, true
	}
	if rest, ok := strings.CutPrefix(key, "adoption-stalled:"); ok {
		if e, found := glossaryIndex[rest]; found {
			return *e, true
		}
		key = rest
	}
	if i := strings.LastIndex(key, ":"); i > 0 {
		if e, ok := glossaryIndex[key[i+1:]]; ok {
			return *e, true
		}
	}
	// A family token ("blocker:capability:workflows-permission") resolves
	// to its family the way the SPA's stageTrackerPlainWords does.
	if i := strings.Index(key, ":"); i > 0 {
		if e, ok := glossaryIndex[key[:i]]; ok {
			return *e, true
		}
	}
	return GlossaryEntry{}, false
}

// Plain is the short phrase for a slug. An unknown slug is humanised
// (dashes and underscores become spaces) so a bare token is never shown;
// an empty slug is "".
func Plain(slug string) string {
	if e, ok := Explain(slug); ok {
		return e.Plain
	}
	return humanizeSlug(slug)
}

// Detail is the one-sentence explanation for a slug; falls back to Plain.
func Detail(slug string) string {
	if e, ok := Explain(slug); ok {
		return e.Detail
	}
	return humanizeSlug(slug)
}

// PlainOn is Plain for an item of kind: an issue takes the entry's
// IssuePlain when it has one, a PR (or an unknown kind) the PR words.
func PlainOn(slug string, kind Kind) string {
	if e, ok := Explain(slug); ok {
		if kind == KindIssue && e.IssuePlain != "" {
			return e.IssuePlain
		}
		return e.Plain
	}
	return humanizeSlug(slug)
}

// DetailOn is Detail for an item of kind (see PlainOn).
func DetailOn(slug string, kind Kind) string {
	if e, ok := Explain(slug); ok {
		if kind == KindIssue && e.IssueDetail != "" {
			return e.IssueDetail
		}
		return e.Detail
	}
	return humanizeSlug(slug)
}

// RulePlain is Plain for a Decision.Rule; "" for an empty rule.
func RulePlain(rule string) string {
	if strings.TrimSpace(rule) == "" {
		return ""
	}
	return Plain(rule)
}

// VerdictPlain is Plain for a verdict (PR words).
func VerdictPlain(v Verdict) string {
	return Plain(string(v))
}

// VerdictPlainOn is Plain for a verdict on an item of kind.
func VerdictPlainOn(v Verdict, kind Kind) string {
	return PlainOn(string(v), kind)
}

func humanizeSlug(slug string) string {
	s := strings.TrimSpace(slug)
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("-", " ", "_", " ", ":", ": ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// GlossaryJSON renders the glossary as the JSON object the SPA mirrors
// (STAGE_TRACKER_DECISION_GLOSSARY in index.html): slug → {kind, plain,
// detail[, issue_plain, issue_detail]}, with every alias as its own key
// pointing at the same words, so the browser resolves a token exactly the
// way Explain / PlainOn do.
func GlossaryJSON() string {
	type entry struct {
		Kind        GlossaryKind `json:"kind"`
		Plain       string       `json:"plain"`
		Detail      string       `json:"detail"`
		IssuePlain  string       `json:"issue_plain,omitempty"`
		IssueDetail string       `json:"issue_detail,omitempty"`
	}
	m := map[string]entry{}
	for _, e := range glossary {
		v := entry{Kind: e.Kind, Plain: e.Plain, Detail: e.Detail, IssuePlain: e.IssuePlain, IssueDetail: e.IssueDetail}
		m[e.Slug] = v
		for _, a := range e.Aliases {
			m[a] = v
		}
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}
