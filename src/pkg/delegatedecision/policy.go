// Package delegatedecision is the hive's owner-delegate decider: the pure
// rules behind the activity monitor's "Let hive decide" action (Decide… ›
// Let hive decide) on an issue or pull request parked at
// stage/085-needs-decision or stage/045-needs-decision. The hive makes the
// decision itself, acting as the owner's delegate under the owner's standing
// operating rules (PolicyText), and the dashboard records it exactly as a
// human decision would be recorded — a `/hive decision <text>` comment, the
// park labels lifted, the auto-merge queue approval when a PR is released —
// stamped with Marker so the audit log can tell a delegated decision from a
// human one.
//
// Everything here is deterministic and side-effect free: Decide classifies
// an Input into a Decision whose Actions are drawn from the closed allowed
// set (ActionKind), and ApplyRails strips whatever the safety rails forbid.
// Executing the actions is the dashboard's job
// (pkg/dashboard/api_repo_item_decide_delegated.go). The non-mechanical
// cases — a reviewer question with no rule to answer it — fall to the
// decisive default the owner gives his assistant ("go with the
// recommendation; pick the reversible option"). When the LLM step is enabled,
// RunWithLLM (llm.go) asks the owner-delegate decider turn about exactly
// those default cases and runs its validated answer through the same rails.
package delegatedecision

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// PolicyName is the policy identifier the audit marker carries.
const PolicyName = "owner-delegate"

// MarkerPrefix opens the HTML comment stamped on every delegated decision.
const MarkerPrefix = "<!-- hive:delegated-decision"

// PolicyText is the owner's standing operating rules, verbatim, including
// the contributor-adequacy rail adopted in hivecommons/hive#13998: the single
// place the delegate's policy lives. The docs
// (src/docs/dashboard-sections.md, "Let hive decide") quote it from here and
// the rules in Decide implement it one clause at a time.
const PolicyText = `Owner-delegate policy (how the owner decides; the hive applies these as his delegate):

- Be decisive; except for the safety rails below, never ask the owner a question back. Pick the option that keeps work moving and is reversible.
- PRs: prefer an adequate human/contributor PR over a hive duplicate — if both exist and the contributor's is mergeable and current, recommend a human comparison of issue coverage, checks and review approval; keep the hive PR open and parked until adequacy is confirmed, and never close it solely on an issue reference. Otherwise supersede the contributor's with the hive's and close theirs with credit. Approve small, necessary, low-risk changes (CI pins, RBAC read-only adds, warning text, workflow hygiene) once the sentinel finding is checked and explained as intended. Sensitive-path sentinel alerts on trusted-author PRs: approve with a one-line "reviewed, intended" rationale. Clear reporter-trust holds when the fixing PR is sound.
- Contributors offline: adopt now in supersede mode — do not wait for a deadline (hivecommons/hive#13975).
- Issues: dedupe aggressively (close the newer duplicate with "Duplicate of #N", cross-link overlaps); secrets / PAT / org-permission items are owner-only → label needs-owner + decision-needed with one comment stating the exact owner action, and stop opening more failure issues for that root cause; flaky tests → quarantine with retry + a deflake task rather than block; CI hygiene gate proposals (actionlint, duplication ratchets, link-checker allowlists) → approve as ratchets (baseline, fail only on increases; warning-only briefly, then enforce); design proposals with concrete acceptance criteria → accept as proposed with explicit defaults; "review backlog items blocked on their PR" → never auto-close when the PR closes unmerged (drop the relation, comment, re-triage); a fleet self-report whose remedy is the operator's (an expired provider login, credentials, disk, network, App setup on the reporting spoke) is not code work → tell that spoke's owner(s) exactly what to do, no approved-direction, no implementer, keep it out of the actionable set, and never post the same direction twice; a hive-filed proposal is paid for by evidence → approve it when it cites an incident it would have prevented or prior instances of the same class fixed one at a time, otherwise decline it for now (comment the reason, close as not planned; re-propose with evidence) — a person's proposal is never declined this way; a hive advisory (a dedupe checklist, a triage note) is never work for a person → the hive ticks its items as they close and closes it as completed when all are resolved; while items remain open nothing is written.
- Record the decision as a "/hive decision <text>" comment on the item (and the auto-merge queue approval on the PR head when the decision is to release a PR), remove stage/085-needs-decision, add triage/accepted where applicable, and stamp the delegated-decision marker so it is auditable.
- Safety rails: never merge a PR (the auto-merge engine does that per repo settings); never act on an item carrying hold; never grant org membership, secrets or permissions (always the owner); leave an item untouched when the question is a policy or scope change to the hive itself (settings, governance docs, security posture) — post "hive recommends: …; owner to confirm" instead and keep 085.`

// Kind is the item kind.
type Kind string

// Item kinds.
const (
	KindIssue Kind = "issue"
	KindPR    Kind = "pr"
)

// ActionKind is the closed set of actions a delegated decision may carry.
// Anything else is refused by ApplyRails. Merging, granting membership or
// secrets and clearing the sentinel label have no kind at all, so they can
// never be requested.
type ActionKind string

// The allowed action kinds.
const (
	// ActionCommentDecision posts the `/hive decision <Text>` comment (with
	// the rationale and Marker) and lifts the park on an issue (parking
	// labels off, approved-direction on).
	ActionCommentDecision ActionKind = "comment-decision"
	// ActionApproveReview releases a PR the way the dashboard's queue action
	// does: an Approve review on the head plus the auto-merge label, so the
	// auto-merge engine merges it per repo settings. The delegate never
	// merges.
	ActionApproveReview ActionKind = "approve-review"
	// ActionLabelsAdd adds Labels.
	ActionLabelsAdd ActionKind = "labels-add"
	// ActionLabelsRemove removes Labels (never hold).
	ActionLabelsRemove ActionKind = "labels-remove"
	// ActionCloseDuplicate closes the item as a duplicate of / superseded by Target.
	ActionCloseDuplicate ActionKind = "close-as-duplicate"
	// ActionLink cross-links the item to Target with a comment.
	ActionLink ActionKind = "link"
	// ActionAdoptSupersede queues "adopt now in supersede mode" for a
	// contributor PR whose author is offline.
	ActionAdoptSupersede ActionKind = "adopt-supersede"
	// ActionRecommendOnly posts "hive recommends: …; owner to confirm" and
	// keeps the park.
	ActionRecommendOnly ActionKind = "recommend-only"
	// ActionCloseNotNow posts the "not now" reason and closes the issue as
	// not planned: the established way a declined proposal leaves the
	// tracker (the dashboard's Won't-fix path).
	ActionCloseNotNow ActionKind = "close-not-now"
	// ActionCloseCompleted closes a hive advisory whose checklist items are
	// all resolved, as completed (hivecommons/hive#15754).
	ActionCloseCompleted ActionKind = "close-completed"
)

// AllowedActions is the allowed set in a fixed order.
var AllowedActions = []ActionKind{
	ActionCommentDecision, ActionApproveReview, ActionLabelsAdd, ActionLabelsRemove,
	ActionCloseDuplicate, ActionLink, ActionAdoptSupersede, ActionRecommendOnly, ActionCloseNotNow, ActionCloseCompleted,
}

// Action is one step of a decision.
type Action struct {
	Kind   ActionKind `json:"kind"`
	Labels []string   `json:"labels,omitempty"`
	Target int        `json:"target,omitempty"`
	Text   string     `json:"text,omitempty"`
}

// Verdict names the decision outcome.
type Verdict string

// Verdicts.
const (
	VerdictApprove         Verdict = "approve"
	VerdictDirection       Verdict = "direction"
	VerdictCloseDuplicate  Verdict = "close-duplicate"
	VerdictCloseSuperseded Verdict = "close-superseded"
	VerdictOwnerOnly       Verdict = "owner-only"
	VerdictQuarantineFlaky Verdict = "quarantine-flaky"
	VerdictAcceptRatchet   Verdict = "accept-ratchet"
	VerdictAcceptProposal  Verdict = "accept-proposal"
	VerdictAdoptSupersede  Verdict = "adopt-supersede"
	VerdictRecommendOnly   Verdict = "recommend-only"
	VerdictRefused         Verdict = "refused"
	// VerdictOperatorAction: not code work — the reporting spoke's owner
	// acts (re-authenticates, grants, frees disk). The item keeps its park
	// and never reaches an implementer lane.
	VerdictOperatorAction Verdict = "operator-action"
	// VerdictNotNow declines a hive-filed proposal for now: no incident or
	// recurrence justifies its cost yet; closed as not planned.
	VerdictNotNow Verdict = "not-now"
	// VerdictClose closes a hive advisory as completed: its checklist
	// items are all resolved, so nothing is left for a person to read.
	VerdictClose Verdict = "close"
)

// Advisory rule names (hivecommons/hive#15754).
const (
	// RuleAdvisoryResolved: every item of the advisory's checklist is
	// resolved; the delegate closes it as completed.
	RuleAdvisoryResolved = "advisory-resolved"
	// RuleAdvisoryInProgress: items remain open; the hive's sweep is
	// working them, so the delegate writes nothing and keeps it open.
	RuleAdvisoryInProgress = "advisory-in-progress"
)

// Verified-done rule name (#26500): not an advisory rule — the pending
// question is whether to close an issue the hive already verified as done,
// so the delegate closes it instead of answering the issue body's options.
const (
	// RuleVerifiedDone: the row asks whether to close an issue the hive
	// already verified as done; the delegate closes it as completed.
	RuleVerifiedDone = "verified-done"
)

// Mid-flight rule names (hivecommons/hive#18889): a head whose checks have
// not finished is not a head the delegate may release.
const (
	// RuleCIPending: the PR's checks are still running with none failed, so
	// no fix is owed and no approval is earned; the delegate writes nothing.
	RuleCIPending = "ci-pending"
	// RuleMidFlight: the dashboard's server-side guard — CI is running or
	// the review is incomplete on the current head — answered before any
	// decider ran.
	RuleMidFlight = "mid-flight"
)

// AdvisoryChecklist is the progress of a hive advisory's checklist: how
// many of its items are resolved. Total 0 is an advisory without items.
type AdvisoryChecklist struct {
	Resolved int
	Total    int
}

// Labels the delegate writes or reads.
const (
	// LabelAdoptSupersede is the durable request consumed by the adoption engine.
	LabelAdoptSupersede = "adoption/supersede"
	// RuleCapabilityGap is the recommend-only rule for a blocker no decision
	// can clear: the GitHub App lacks a permission (hivecommons/hive#15099).
	RuleCapabilityGap = "capability-gap"
	LabelNeedsOwner   = "needs-owner"
	// LabelHold is a person's "do not merge / do not act" label. The
	// delegate reads it (the hold rail) but never adds or lifts it
	// (hivecommons/hive#18468).
	LabelHold = "hold"
	// LabelDecisionNeeded is the hive's own gate label for an item blocked
	// on a human decision (github.DefaultDecisionNeededLabel). The delegate
	// applies it instead of `hold`; it blocks merges like `hold` and the
	// delegate never lifts it either.
	LabelDecisionNeeded = "decision-needed"
	LabelTriageAccepted = "triage/accepted"
	LabelFlakyTest      = "flaky-test"
)

// The two decision parks are stage labels, so their spellings are derived
// from the stage table (pkg/stagelabels owns the family; the consumer
// contract test pins the derivation).
var (
	// LabelNeedsDecision is stage/085-needs-decision.
	LabelNeedsDecision = stagelabels.NeedsDecision.Label()
	// LabelIssueNeedsDecision is the issue-side park (hivecommons/hive#15021),
	// stage/045-needs-decision.
	LabelIssueNeedsDecision = stagelabels.IssueNeedsDecision.Label()
)

// CompetingPR is another open PR for the same work.
type CompetingPR struct {
	Number       int
	HiveAuthored bool
	Mergeable    bool
	Current      bool
	// HeldDuplicate: the merge queue holds this competitor out of the
	// train as a duplicate of the item (same `Fixes #N`,
	// hivecommons/hive#15395); the item is the PR the queue kept.
	HeldDuplicate bool
	// PersonAuthored: a person pushed it (author/human, or one of this
	// hive's owners). With HiveAuthored it is the trust that lets the
	// competitor cover a contributor PR's issue (RuleCoveredByOtherPR,
	// hivecommons/hive#18900): a contributor copy never beats either.
	PersonAuthored bool
}

// Input is everything the delegate reads about one parked item.
type Input struct {
	Repo    string
	Number  int
	Kind    Kind
	Title   string
	Body    string
	HeadSHA string
	Labels  []string
	// Reasons are the park reasons; Question is the reviewer's decision
	// question, when one was recorded.
	Reasons  []string
	Question string
	// Options are the alternatives an issue offers its owner, read from its
	// body or the hive's park comment; RecommendedOption is the Label of the
	// one that text recommends, "" when it names none.
	Options           []Option
	RecommendedOption string
	// VerifiedDone: the question pending on the issue is "the hive verified
	// this is done, close it?". It is answered before the body's options.
	VerifiedDone bool
	// ConflictingRecommendation describes a comment by a person with write
	// access, posted after the park text (anywhere in the thread for a
	// contributor worker's ask) the options and the recommendation were
	// read from, that offers different options or recommends a different
	// option: the competing-options rule then leaves the choice to a person
	// instead of approving the older recommendation.
	ConflictingRecommendation string
	// RecommendedOptionClosedPRs lists the same-repo PRs the recommended
	// option names that are closed, so the preview says the direction it
	// points at is gone.
	RecommendedOptionClosedPRs []int
	// SignOffQuestion: the caller classified Question as a policy sign-off
	// using the reviewer's wording and the head's changed files. Scope and
	// follow-up questions remain eligible for the superseder auto-decision.
	SignOffQuestion bool
	// Author is the PR's / issue's GitHub login, for plain-words answers.
	Author string
	// HiveAuthored: the hive opened the PR / filed the issue.
	HiveAuthored bool
	// VerifiedRelayAuthor: the author's login runs a registered relay whose
	// contributor profile has proved it owns that login (GitHubVerifiedAt,
	// not revoked) — the proof the PR decision paths demand
	// (prOpenedByClanker), so a direction on the PR reaches the author's
	// own hive. An author/human stamp outranks it.
	VerifiedRelayAuthor bool
	// TrustedAuthor: the author is the hive or holds write on the repo.
	TrustedAuthor bool
	// SentinelAlert: the sentinel label is on; SentinelReason says why.
	SentinelAlert  bool
	SentinelReason string
	// CIGreen / Conflicting / DCOMissing describe a PR head. CIPending
	// refines a head that is not green: its checks are still running and
	// none has failed, so no fix is owed and "CI is red" is not true of it
	// (hivecommons/hive#15722's preview said so of a green head whose only
	// pending context was tide).
	CIGreen     bool
	CIPending   bool
	Conflicting bool
	DCOMissing  bool
	// Small: a size/XS or size/S PR (also read from the labels).
	Small bool
	// LowRiskPaths: every changed file is CI config, workflow, docs, text or
	// read-only RBAC.
	LowRiskPaths bool
	// ContributorOnline: the author is reachable (relay heartbeat / recent
	// activity); false for an external author who went quiet.
	ContributorOnline bool
	// HumanAuthor: the PR carries the author/human label — a person pushed
	// it themselves. OwnerAuthor: the author is one of this hive's owners
	// (dashboard.authorized_users). Neither has a hive that can be "offline",
	// and the delegate never adopts their work (hivecommons/hive#15202).
	HumanAuthor bool
	OwnerAuthor bool
	// DuplicateOf is the older issue this one duplicates (0 = none known).
	DuplicateOf int
	// Overlaps lists issues that overlap without duplicating.
	Overlaps []int
	// Competing lists the other open PRs for the same work.
	Competing []CompetingPR
	// IssueClaimHolder names a person or hive agent holding a live claim on
	// an issue this PR closes ("" = none), IssueClaimIssue is that issue:
	// work a person or the hive already holds is not adopted from a
	// contributor (hivecommons/hive#18900).
	IssueClaimHolder string
	IssueClaimIssue  int
	// TrainDuplicateOf is the open PR the merge queue kept for the same
	// issue when it held this one as a duplicate (0 = not held);
	// TrainDuplicateIssue is that issue (hivecommons/hive#15395).
	TrainDuplicateOf    int
	TrainDuplicateIssue int
	// ClaimConflictWith is the open PR in another merge lane that claims
	// the same issue as this one while no decision is recorded, so the
	// queue admits neither (0 = none); ClaimConflictIssue is that issue
	// (hivecommons/hive#15810).
	ClaimConflictWith  int
	ClaimConflictIssue int
	// ReporterTrustHold: the park is the reporter-trust gate on the fixing PR.
	ReporterTrustHold bool
	// AdoptionStalled: a contributor PR whose adoption parked at 085.
	AdoptionStalled bool
	// AdoptionGraceElapsed: a contributor PR at 072 whose offline grace
	// has run out and whose adoption the engine holds (maintainer policy,
	// or nothing moved). The delegate picks Adopt now
	// (RuleAdoptNow) rather than wait any longer (hivecommons/hive#15038).
	AdoptionGraceElapsed bool
	// ForkRehomeRefused: the adoption engine declined this contributor
	// PR's current head as a fork it cannot push to and never copies into
	// the base repository (stagelabels.Record.ForkRehomeRefused). An
	// adopt-supersede, Adopt now included, cannot take it over, so the
	// ladder's adoption rung is skipped for it.
	ForkRehomeRefused bool
	// WorkflowPath: the PR edits a fenced file — a CI workflow / action
	// definition, a workflow boundary guard rule file or a pinned workflow
	// golden file (read from its file list or from an
	// `adoption-stalled:…workflow-path` park reason). The adoption fence
	// refuses to publish any of those from the hive, whatever the App's
	// permissions, so supersede-adoption is refused: deciding to adopt
	// cannot take effect (hivecommons/hive#15188, #28724).
	WorkflowPath bool
	// WorkflowsPushable: the hive checked that it can land a
	// .github/workflows change in this repository. The App installation
	// grants `workflows: write` and an enabled lane whose token carries it
	// serves the repository. An agent writing "the hive's token cannot
	// change workflow files" is then describing its own lane's ceiling, not
	// a missing App permission (Danathar/goodreads-mcp#440).
	WorkflowsPushable bool
	// BlockedOnPRClosed: a review-backlog item whose PR closed unmerged.
	BlockedOnPRClosed bool
	// SupersededBy names the merged PR that closed this PR's closing claim
	// (or that declares `Supersedes #N`); nil when none is known
	// (hivecommons/hive#15289). ReferenceOnly is set when the PR only
	// references the closed issue, and the ladder then does not treat it as
	// already fixed (hivecommons/hive#24338).
	SupersededBy *MergedCloser
	// DiffEmpty: the PR's diff against its base is empty (+0/−0, no
	// changed files) — with SupersededBy that is the already-landed case
	// (hivecommons/hive#15732), and the preview says so instead of
	// talking about the author's trust.
	DiffEmpty bool
	// AuthorTooling: what the author drives (hive / clanker / person);
	// picks the words a decision uses for them (AuthorWord).
	AuthorTooling AuthorTooling
	// ReworkPickedUp: the author's relay has claimed or pushed the
	// requested rework (hivecommons/hive#15280's signal), so they are
	// responsive even without recent activity.
	ReworkPickedUp bool
	// OwnerConfirmed: a person read this decision in the dialog and pressed
	// its button. A close that otherwise only gets recommended, because a
	// person pushed the PR, is then theirs to have made: the hive does it.
	OwnerConfirmed bool
	// RepoPaused: the repo is under an operator pause; a decision that
	// would write (close) is recommend-only instead.
	RepoPaused bool
	// Advisory is set for a hive advisory issue (triage/advisory, a dedupe
	// checklist): not work, the hive's sweep ticks and closes it itself.
	Advisory *AdvisoryChecklist
	// AdoptedByHive: the hive adopted this contributor PR in place (stage
	// 074, contributor-lane:adopted-by-hive) and its fix lane owns the
	// branch, so a direction is the hive's own fixer's to carry out — not
	// the contributor's (hivecommons/hive#15722: "send #15722 back to its
	// author" on a PR the hive had adopted).
	AdoptedByHive bool
	// AdoptedPushRefused names why the hive cannot push the adopted PR's
	// branch (fork-rehome-refused, a fork without maintainer edits or with
	// a fenced-file diff, a recorded capability blocker); "" when it can.
	// The fixer cannot carry out a direction then (projectbluefin/utah#919,
	// projectbluefin/testsuite#1037).
	AdoptedPushRefused string
	// ForkGuardChecks are the head's red checks that refuse the PR only
	// because it is from a fork (hivecommons/hive#14273): a maintainer's
	// step, never part of a fix list, since neither the author nor an
	// in-place adoption can turn them green. A `fork-guard:<checks>` park
	// reason in Reasons names guarded checks too. RedChecks are the checks
	// red on this head by name: a guard counts only for a check named
	// there (park reasons are not tied to a head, so with none named there
	// is no guard), and a red check the guard does not name is still owed.
	ForkGuardChecks []string
	RedChecks       []string
	// ReviewerRequiresHuman: the recorded park reason is the reviewer
	// swarm's requires_human on the current head; ReviewerFinding is what
	// the review found ("the reviewer marked this change high-risk"), and
	// SecurityFinding says that finding is the security review's — a
	// policy call no fixer can make for a person.
	ReviewerRequiresHuman bool
	ReviewerFinding       string
	SecurityFinding       bool
	// ChangesRequestedBy are the maintainers whose standing GitHub review
	// asks for changes: their latest opinionated review is
	// CHANGES_REQUESTED, the request that keeps GitHub's reviewDecision at
	// CHANGES_REQUESTED and blocks the merge. The hive's own reviews are
	// not listed; HeadReviewVerdict carries the swarm's.
	ChangesRequestedBy []string
	// ReReviewFrom is ChangesRequestedBy when every one of those reviewers
	// has the next move: their review was requested again, or their change
	// request is on an older commit and the hive parked this head for their
	// re-review. Empty while any of the requests is still the author's to
	// answer.
	ReReviewFrom []string
	// HeadReviewVerdict is the review swarm's aggregate verdict on the
	// current head ("changes_requested", "requires_human", …); "" when the
	// head has none recorded.
	HeadReviewVerdict string
	// ReviewerHandoff: the adjudicator's hand-off still stands on this
	// head — the reviewer lane recorded its verdict for exactly this head
	// and left the one step to a maintainer (a HAND-OFF, or a repair or
	// de-escalation that kept needs-human), or the in-pod adjudicator
	// relayed a hand-off verdict for exactly this head and applied the
	// label itself. ReviewerHandoffStep is that
	// step as the verdict posted it ("" when the record predates the step
	// being recorded). ReviewerHandoffConfirm marks the step that is the
	// maintainer's confirmation of the adjudicator's own repair or
	// de-escalation — the one hand-off step the hive can carry out itself,
	// by releasing the head once nothing else is owed on it — and only for
	// a kept hold the gather attributed to the hive itself, the one hold a
	// trusted merger's /hive approve lifts (never on an adopted head whose
	// reviewer swarm still requires a person). The caller sets these only
	// while the recorded ruling — or the relayed verdict review — covers
	// the head; a new head leaves them
	// unset, so the ordinary rules apply again
	// (hivecommons/hive#28783).
	ReviewerHandoff        bool
	ReviewerHandoffStep    string
	ReviewerHandoffConfirm bool
	// HiveSuperseding: the hive App's own superseding copy of another PR
	// (hive-authored, body declares `Supersedes #N`). The owner's rule is
	// that it auto-merges with no operator decision; HiveSupersederHardStop
	// is the one stagelabels.HiveSupersederHardStop* token that parked it
	// anyway ("" when the park is an ordinary one the rule overrides).
	HiveSuperseding        bool
	HiveSupersederHardStop string
	// Abandoned: the PR's stage record carries the idle clock's abandoned
	// flag (governor.labels.stage.abandon_after): a contributor PR parked
	// at 071 needs-author or at an adoption-stalled 085 with no outside
	// activity past the threshold. AbandonedReason is the rendered reason
	// with its age and original blocker ("abandoned 9d: check-failing:unit").
	Abandoned       bool
	AbandonedReason string
	// HumanOnly names why the ask is a person's alone ("" = it is not):
	// the structured human-only marker or label on an issue
	// (gfi.HumanOnlyMarker, `human-only`), or a governor follow-up that
	// carries a security review's hand-off to a person. The caller sets it;
	// RuleHumanOnly keeps such an item parked for the owner instead of
	// approving it for an agent that cannot act (hivecommons/hive#19229).
	HumanOnly string
	// SecurityRequiresPerson: the PR head's review aggregate says the
	// security perspective itself routed it to a person
	// (review.Aggregate.SecurityRequiresPerson), a structured field rather
	// than the reviewer's wording.
	SecurityRequiresPerson bool
	// SecuritySoleHoldout: the security perspective is the only one that
	// withheld approval (every other perspective approved) and the review
	// left no in-scope finding, open question or provenance / licence call
	// on the head — condition 1 of the read-only workflow permission
	// release (hivecommons/hive#27328). Set by the caller from the head's
	// own aggregate; never guessed here.
	SecuritySoleHoldout bool
	// SecurityHoldSoaked: that verdict has stood for the sensitive-path soak
	// (decisions.delegate.requires_human_default_approve.sensitive_soak).
	// Set by the caller, so a decision an operator starts waits for the
	// soak like the sweep's own.
	SecurityHoldSoaked bool
	// SecurityReadOnlyScopes lists the exact workflow permission lines
	// (e.g. "actions: read") the diff adds at read level, proved by
	// review.WorkflowPermissionsReadOnlyAdditions. The caller sets it only
	// when the operator opted in
	// (decisions.delegate.requires_human_default_approve.read_only_scopes)
	// and the whole change proved to be read-level workflow permissions;
	// RuleSecurityReadOnlyScopes releases the head on it.
	SecurityReadOnlyScopes []string
	// Irreversible: the ask cannot be undone (a delete, a force-push, a
	// revocation). The delegate never auto-approves such an item; the caller
	// may set it from the item's own framing, and the free-text guard in
	// reversibleOption covers the common cases on its own.
	Irreversible bool
}

// RuleHumanOnly keeps an item whose ask only a person can answer (a
// security review routed to a person, a human-only marker) parked for the
// owner: no default approve, no agent, needs-owner on it.
const RuleHumanOnly = "person-only"

// Human-only reasons the caller may set on Input.HumanOnly.
const (
	// HumanOnlySecurityReview: the security review routed the work to a
	// person (on a PR head, or quoted by the governor follow-up it filed).
	HumanOnlySecurityReview = "security review routed to a person"
)

// RuleSecurityReadOnlyScopes releases a head the security review routed to
// a person when the only thing that hold was about is an added read-only
// workflow permission: the caller proved the entire diff to be workflow
// `permissions:` lines with read-level additions (never `write`, never
// `id-token`, no triggers, no new actions), the security perspective was
// the sole holdout, and the head passes the standing gates (trusted
// author who is not the owner, green checks, DCO, no sentinel alert, the
// sensitive soak). Opt-in behind
// decisions.delegate.requires_human_default_approve.read_only_scopes,
// which the caller checked before setting SecurityReadOnlyScopes
// (hivecommons/hive#27328).
const RuleSecurityReadOnlyScopes = "security-read-only-scopes"

// CIRed reports a head that is not green because a check failed (or none
// ever reported), as opposed to one still waiting on running checks.
func (in Input) CIRed() bool { return !in.CIGreen && !in.CIPending }

// Swarm verdicts on the head that hold it back from the merge queue.
const (
	headVerdictChangesRequested = "changes_requested"
	headVerdictRequiresHuman    = "requires_human"
)

// ChangeRequest names the standing request for changes on the PR, in
// plain words: a maintainer's GitHub review, else the swarm's verdict on
// the current head. "" when nothing asks for changes.
func (in Input) ChangeRequest() string {
	if len(in.ChangesRequestedBy) > 0 {
		return "the changes " + strings.Join(in.ChangesRequestedBy, ", ") + " requested on GitHub"
	}
	if strings.EqualFold(strings.TrimSpace(in.HeadReviewVerdict), headVerdictChangesRequested) {
		return "the changes the hive's review requested on this head"
	}
	return ""
}

// HeadNeedsPerson: the swarm's verdict on the current head is
// requires_human, a question for a person rather than a change request.
func (in Input) HeadNeedsPerson() bool {
	return strings.EqualFold(strings.TrimSpace(in.HeadReviewVerdict), headVerdictRequiresHuman)
}

// RuleAdoptNow is the rule name of the grace-elapsed Adopt now decision;
// the dashboard runs it as a forced adoption (Adopt now), not a queued one.
const RuleAdoptNow = "grace-elapsed-adopt-now"

// Decision is what the delegate decided and how to record it.
type Decision struct {
	Verdict   Verdict  `json:"verdict"`
	Rule      string   `json:"rule"`
	Text      string   `json:"text"`
	Rationale string   `json:"rationale"`
	Actions   []Action `json:"actions"`
	// Refusals lists the actions ApplyRails removed and why.
	Refusals []string `json:"refusals,omitempty"`
	// KeepsPark is true when the item stays at 085/045 (recommend-only,
	// owner-only, refused).
	KeepsPark bool `json:"keeps_park"`
	// Ladder is the contributor-PR rung the decision landed on and why
	// the rungs above it did not apply (hivecommons/hive#15289).
	Ladder *Ladder `json:"ladder,omitempty"`
	// Option is the issue's option the decision goes with, when it offered
	// several (RuleRecommendedOption).
	Option *Option `json:"option,omitempty"`
}

// Marker is the audit stamp every delegated comment carries.
func Marker(hiveID string) string {
	hiveID = strings.TrimSpace(hiveID)
	if hiveID == "" {
		hiveID = "unknown"
	}
	return fmt.Sprintf("%s by=%s policy=%s -->", MarkerPrefix, hiveID, PolicyName)
}

// IsDelegatedComment reports whether a comment body carries the marker.
func IsDelegatedComment(body string) bool {
	return strings.Contains(body, MarkerPrefix)
}

var (
	secretsRE    = regexp.MustCompile(`(?i)\b(secrets?|PATs?|personal access tokens?|org(?:anization)? (?:membership|permissions?|admin|owner)|token scopes?|GITHUB_TOKEN|credentials?|app installation|billing)\b`)
	flakyRE      = regexp.MustCompile(`(?i)\b(flak(?:y|e|iness)|intermittent(?:ly)? fail\w*|non-?deterministic test)\b`)
	ratchetRE    = regexp.MustCompile(`(?i)\b(actionlint|ratchet|duplication (?:gate|threshold|check)|link[- ]?checker|allow-?list|lint gate|hygiene gate|shellcheck|yamllint|markdownlint)\b`)
	proposalRE   = regexp.MustCompile(`(?i)\bacceptance criteria\b`)
	hivePolicyRE = regexp.MustCompile(`(?i)\b(hive\.ya?ml|governance|security posture|hive (?:settings?|config(?:uration)?|policy|policies)|CODEOWNERS|required checks?|autonomy level|acmm level|issue[_ ]filter|hive-filed|unacknowledged proposals?)\b`)
	// ownerMarkersRE names subjects that are the owner's alone even when they
	// read as work: a token, a secret, an RBAC/permission check, branch
	// protection, Private Vulnerability Reporting, a repository setting, a
	// credential or a rotation. Auto-approving one produces an "approved"
	// label nobody can act on, so the delegate sets owner-only instead
	// (hivecommons/hive#25600, #25271; historical #872, #3652, #621).
	ownerMarkersRE = regexp.MustCompile(`(?i)\b(?:tokens?|secrets?|rbac|branch protection|private vulnerability reporting|repo(?:sitory)? settings?|credentials?|rotat(?:e|ed|ing|ion))\b`)
	// appPermissionRE preserves the park for App permissions that have no
	// specific capability kind in the blocker ledger, and for free-text
	// workflow headlines ("the App cannot push workflows") that name no
	// permission or path shape the ledger's workflows rule recognises.
	appPermissionRE = regexp.MustCompile(`(?i)\b(?:app(?: token)?|installation|github app)\b[^\n]{0,80}\b(?:cannot|can't|lacks?|missing|without|no)\b[^\n]{0,60}\b(?:workflows?|permissions?)\b`)
	// prOwnerGrantTitleRE: a PR title that opens (after an emoji and a
	// conventional-commit prefix) with a verb that grants or sets
	// something, the only title shape that is an owner ask on a PR.
	prOwnerGrantTitleRE = regexp.MustCompile(`(?i)^[^\pL\pN]*(?:[\pL\pN]+(?:\([^)]*\))?!?:\s*)?(?:add|grant|set|rotate|provision|create|regenerate|renew|re-?scope|revoke)\b`)
	// prOwnerSubjectRE: subjects that stay the owner's in a PR review
	// question even without ask wording. Only the bare words token, secret
	// and credential need prOwnerAskRE, because a code question names those
	// in passing (hivecommons/hive#25414, #25422). Keep it in sync with
	// ownerMarkersRE and secretsRE: it is their union minus the ask-gated
	// words, so a new owner subject must be added to all of them or the PR
	// question path drifts from the issue path.
	prOwnerSubjectRE = regexp.MustCompile(`(?i)\b(?:rbac|branch protection|private vulnerability reporting|repo(?:sitory)? settings?|rotat(?:e|ed|ing|ion)|PATs?|personal access tokens?|org(?:anization)? (?:membership|permissions?|admin|owner)|token scopes?|GITHUB_TOKEN|app installation|billing)\b`)
	// prOwnerAskRE: a PR review question that asks the owner to carry out a
	// credential or permission action. It is matched against the question
	// only; park reasons are read directly through ownerMarkersRE and
	// secretsRE. A PR is a code change,
	// so naming a token, secret or credential in its review question is not
	// by itself an owner ask: "should this endpoint land with a new
	// bearer-token issuer?" or "is this the intended credential-delivery
	// rule?" are code decisions the delegate answers, and matching the bare
	// word parked two such PRs owner-only with a "rotate the token named in
	// the title" note that named no token (hivecommons/hive#25414, #25422).
	prOwnerAskRE = regexp.MustCompile(`(?i)(?:\b(?:owner|maintainer)s?\b[^\n]{0,60}\b(?:add|set|grant|rotate|provision|regenerate|renew|re-?scope|revoke|provide|create|approve|confirm)\b|\b(?:needs?|requires?)\b[^\n]{0,30}\b(?:secrets?|PATs?|tokens?|credentials?|permissions?|membership)\b|\b(?:can|could|would|should)\s+(?:you|the owner|a maintainer)\b|\b(?:please|kindly)\b[^\n]{0,40}\b(?:add|set|grant|rotate|provision|regenerate|renew|provide|create)\b)`)
	// issueOwnerAskRE: a body line that asks for the credential or permission
	// work itself: a verb that sets or grants it, or a statement that it is
	// missing. An issue body names credentials in passing far more often than
	// it asks for one, and that alone parked a proposal mentioning "TTS
	// credentials" as the owner's (quorum#263). Taking one away, or moving
	// it, is credential work as much as setting one.
	issueOwnerAskRE = regexp.MustCompile(`(?i)(?:\b(?:add|set(?: up)?|grant|rotate|provision|regenerate|renew|re-?scope|revoke|create|configure|enable|turn on|store|replace|update|refresh|generate|supply|install|mint|remove|move|migrate|delete|drop|disable|transfer)\b[^\n.]{0,60}|\b(?:needs?|requires?|lacks?|missing|without|no)\b[^\n.]{0,40})\b(?:secrets?|PATs?|personal access tokens?|credentials?|rbac|branch protection|private vulnerability reporting|repo(?:sitory)? settings?|org(?:anization)? (?:membership|permissions?|admin|owner)|token scopes?|GITHUB_TOKEN|app installation|billing)\b|\b(?:secret|credential|PAT|GITHUB_TOKEN|token)s?\b[^\n.]{0,40}\b(?:expired|is missing|must be (?:set|rotated|renewed|added|removed|moved|deleted)|needs? (?:to be )?(?:set|rotated|rotating|renewed|added|removed|moved|deleted)|lacks?)\b`)
	duplicateOfRE   = regexp.MustCompile(`(?i)\bduplicate of #(\d+)`)
	blockedOnPRRE   = regexp.MustCompile(`(?i)\b(review backlog|blocked on (?:its|their|the) PR)\b`)
)

// Classifier labels.
const (
	labelKindProposal = "kind/proposal"
	labelProposal     = "proposal"
	labelRFC          = "rfc"
	labelKindDesign   = "kind/design"
	labelGovernance   = "governance"
	labelFlaky        = "flaky"
	labelSizeXS       = "size/xs"
	labelSizeS        = "size/s"
)

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

func hasAnyLabel(labels []string, wants ...string) bool {
	for _, w := range wants {
		if hasLabel(labels, w) {
			return true
		}
	}
	return false
}

// text joins the fields the keyword rules read.
func (in Input) text() string {
	return strings.Join(append([]string{in.Title, in.Body, in.Question}, in.Reasons...), "\n")
}

// IsSmall reports a small PR from the input or its size labels.
func (in Input) IsSmall() bool {
	return in.Small || hasAnyLabel(in.Labels, labelSizeXS, labelSizeS)
}

// duplicateTarget is DuplicateOf, else the first "Duplicate of #N" found in
// the item's text.
func (in Input) duplicateTarget() int {
	if in.DuplicateOf > 0 {
		return in.DuplicateOf
	}
	if m := duplicateOfRE.FindStringSubmatch(in.text()); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// headline joins the title, the reviewer's question and the park reasons:
// the short fields the owner reads first.
func (in Input) headline() string {
	return strings.Join(append([]string{in.Title, in.Question}, in.Reasons...), "\n")
}

// HivePolicyChange reports whether the question is a policy or scope change
// to the hive itself: those are the owner's to confirm.
func HivePolicyChange(in Input) bool {
	if hasLabel(in.Labels, labelGovernance) {
		return true
	}
	return hivePolicyRE.MatchString(in.headline())
}

// CapabilityGap reports a needs-human whose blocker is a missing GitHub App
// capability rather than an open question. Shared ledger inference handles
// known capability kinds; a generic App-permission guard keeps other missing
// permissions parked. Human-only blockers are handled by the ledger. Prose
// claiming the workflows permission is missing is not a gap when the hive
// checked that it can push workflow files here (WorkflowsPushable).
func CapabilityGap(in Input) bool {
	isCapability := func(text string) bool {
		k, ok := blocker.Infer(text)
		if ok && k == blocker.CapabilityWorkflowsPermission && in.WorkflowsPushable {
			return false
		}
		return ok && k.IsCapability() || appPermissionRE.MatchString(text)
	}
	return isCapability(in.headline()) ||
		in.Kind == KindIssue && isCapability(firstLines(in.Body, 12))
}

// ownerMarker reports an item whose subject is the owner's alone: a token,
// secret, RBAC/permission check, branch protection, Private Vulnerability
// Reporting, repository setting, credential or rotation. It is the explicit
// owner-only short-circuit: such an item is never offered or auto-approved,
// because only the owner can carry the change out.
func ownerMarker(in Input) bool {
	if in.Kind == KindPR {
		// A PR review question only counts as an ask when it asks the owner to
		// act: a code question that happens to name a token or a credential
		// parked two code reviews owner-only with a "rotate the token named in
		// the title" note that named no token (#25414, #25422). A park reason
		// is the lane's own classification, so it is still read directly.
		return ownerMarkersRE.MatchString(strings.Join(in.Reasons, "\n")) ||
			prOwnerSubjectRE.MatchString(in.Question) ||
			prOwnerAskRE.MatchString(in.Question) && ownerMarkersRE.MatchString(in.Question) ||
			prOwnerGrantTitleRE.MatchString(in.Title) && ownerMarkersRE.MatchString(in.Title)
	}
	return ownerMarkersRE.MatchString(in.headline()) || ownerAskLine(in) != ""
}

// ownerAskLine is the opening body line of an issue that asks for something
// only the owner can do, "" when none does.
func ownerAskLine(in Input) string {
	if in.Kind != KindIssue {
		return ""
	}
	for _, line := range strings.Split(firstLines(in.Body, 12), "\n") {
		if issueOwnerAskRE.MatchString(line) {
			return strings.Trim(strings.TrimSpace(line), "-*# ")
		}
	}
	return ""
}

// OwnerOnly reports a secrets / PAT / org-permission item. On an issue the
// title, question, park reasons and the body's opening lines are read. A PR
// is a code change, so its title names its topic, not an ask: a PR titled
// "credential stripping for http clients" is a code review, not "set the
// secret named in the title" (hivecommons/hive#19226). A PR is owner-only
// when a park reason names a secret / PAT / permission, when the question
// names any other owner subject such as RBAC or a rotation (prOwnerSubjectRE),
// when the question asks the owner to act on a bare token, secret or
// credential (prOwnerAskRE), or when its title leads with a
// grant verb ("Add org membership for bot"). Naming a credential in the
// review question is not enough on its own, or a code review of an endpoint
// that mints tokens would be parked as an owner secret grant (#25414,
// #25422).
func OwnerOnly(in Input) bool {
	if ownerMarker(in) {
		return true
	}
	if in.Kind == KindPR {
		// A park reason is the lane's classification of what the item needs,
		// so a credential named there still parks owner-only ("GITHUB_TOKEN
		// lacks packages:write"). A review question must ask for owner action.
		return secretsRE.MatchString(strings.Join(in.Reasons, "\n")) ||
			prOwnerAskRE.MatchString(in.Question) && secretsRE.MatchString(in.Question) ||
			prOwnerGrantTitleRE.MatchString(in.Title) && secretsRE.MatchString(in.Title)
	}
	return secretsRE.MatchString(in.headline())
}

// securityChangeRE is an ask to grant, change or expose a credential or a
// security control. It adds to issueOwnerAskRE the words that are too common
// there: a bare token, exposing one, and loosening a check.
var securityChangeRE = regexp.MustCompile(`(?i)\b(?:grant|issue|mint|rotate|renew|revoke|regenerate|provision|share|expose|publish|print|leak|store|add|set|replace|change|remove|delete|disable|enable|bypass|skip|weaken|relax|loosen|turn off|allow)\b[^\n.]{0,40}\b(?:tokens?|secrets?|credentials?|(?:api|signing|private|deploy) keys?|security (?:checks?|controls?|gates?|polic(?:y|ies)|reviews?|scans?|settings?)|sentinel|sandbox(?:ing)?)\b`)

// TouchesSecurity reports an issue whose own ask is to grant, change or expose
// a credential or a security control, so the hive does not move it by itself.
// Naming one is not enough: hivecommons/hive#24795 waits for an upstream
// product and only mentions a "bad-credential exit". The line between an ask
// and a mention is the one OwnerOnly draws for a body (issueOwnerAskRE) and for
// a review question (prOwnerSubjectRE: subjects that are the owner's however
// they are named); it is applied to the title and the park reasons as well. A
// label says what an issue is about, not what it asks, and is not read.
func TouchesSecurity(in Input) bool {
	if prOwnerSubjectRE.MatchString(in.headline()) || ownerAskLine(in) != "" {
		return true
	}
	for _, line := range strings.Split(in.headline()+"\n"+firstLines(in.Body, 12), "\n") {
		if issueOwnerAskRE.MatchString(line) || securityChangeRE.MatchString(line) {
			return true
		}
	}
	return false
}

func firstLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// Decide applies the policy to one item. The result has not yet been run
// through ApplyRails; callers use Run.
func Decide(in Input) Decision {
	if in.Kind == KindPR {
		return decidePR(in)
	}
	return decideIssue(in)
}

func decisionComment(text string) Action { return Action{Kind: ActionCommentDecision, Text: text} }

func ownerOnlyDecision(in Input, rationale string) Decision {
	action := ownerAction(in)
	// Only the reviewer's question asks anyone to act: a PR title or body can
	// describe branch protection in passing. A question that also names a
	// credential keeps the credential advice.
	if in.Kind == KindPR && strings.Contains(strings.ToLower(in.Question), "branch protection") && !secretsRE.MatchString(in.Question) {
		action = "verify the repository's branch protection and answer the reviewer's question before releasing the hold"
		rationale = "a repository administrator must verify branch protection"
	}
	text := ownerStepLead + action
	return Decision{
		Verdict: VerdictOwnerOnly, Rule: "owner-only", Text: text, Rationale: rationale, KeepsPark: true,
		Actions: []Action{
			{Kind: ActionLabelsAdd, Labels: []string{LabelNeedsOwner, LabelDecisionNeeded}},
			{Kind: ActionRecommendOnly, Text: text},
		},
	}
}

// humanOnlyDecision keeps an item parked for the owner: the ask is one no
// delegate decision and no agent can answer, so approving it only sends it
// to an agent that claims it and drops it again (hivecommons/hive#19229).
func humanOnlyDecision(ref, why string) Decision {
	text := ownerStepLead + ref + " needs a person (" + why + "); read it yourself, then decide it or close it"
	return Decision{
		Verdict: VerdictRecommendOnly, Rule: RuleHumanOnly, Text: text, KeepsPark: true,
		Rationale: "the ask is a person's alone (" + why + "); a default approve would hand it to an agent that cannot act on it",
		Actions: []Action{
			{Kind: ActionLabelsAdd, Labels: []string{LabelNeedsOwner}},
			{Kind: ActionRecommendOnly, Text: text},
		},
	}
}

// readOnlyScopesRelease is the one release of a security-routed head
// (hivecommons/hive#27328): the caller proved the diff only adds read-level
// workflow permission scopes (Input.SecurityReadOnlyScopes, set only under
// the read_only_scopes opt-in) and that the security perspective was the
// sole holdout (Input.SecuritySoleHoldout). It re-checks what the input
// carries — the soak, a trusted (or hive) author who is not the owner, green
// checks, DCO, no sentinel alert — and keeps the head a person's whenever
// anything is missing: this function only ever removes a human hold, so it
// fails closed. Every path to a delegated decision comes through here, so
// one an operator starts meets the same gates as the sweep's.
func readOnlyScopesRelease(in Input, ref string) (Decision, bool) {
	if !in.SecurityRequiresPerson || !in.SecuritySoleHoldout || len(in.SecurityReadOnlyScopes) == 0 {
		return Decision{}, false
	}
	if in.SentinelAlert || !in.CIGreen || in.DCOMissing || !in.TrustedAuthor || in.OwnerAuthor || !in.SecurityHoldSoaked {
		return Decision{}, false
	}
	scopes := strings.Join(in.SecurityReadOnlyScopes, ", ")
	text := "approve " + ref + ": the security review's only hold was the added read-only workflow permission (" + scopes + "); proved from the diff, every other perspective approved, checks green"
	return releasePR(RuleSecurityReadOnlyScopes, text,
		"decisions.delegate.requires_human_default_approve.read_only_scopes (off by default) releases a security hand-off whose entire diff is workflow `permissions:` lines with read-level additions — never write, never id-token, no triggers, no new actions (hivecommons/hive#27328)"), true
}

func decideIssue(in Input) Decision {
	ref := "#" + strconv.Itoa(in.Number)
	if in.Advisory != nil {
		return advisoryDecision(ref, *in.Advisory)
	}
	// A self-report whose remedy is the spoke operator's comes first: its
	// body names tokens and credentials, which would otherwise read as an
	// owner-only secrets item and hold it forever.
	if sr, ok := ParseSelfReport(in.Title, in.Body); ok {
		if remedy, ops := selfreportOpsClass(sr.Class); ops {
			return operatorActionDecision(sr, remedy)
		}
	}
	if HivePolicyChange(in) {
		return recommendOnly("hive-policy", "this changes the hive's own policy or scope (settings, governance, security posture); the owner confirms those", hivePolicyRecommendation(in))
	}
	if CapabilityGap(in) {
		return recommendOnly(RuleCapabilityGap, "the blocker is a missing GitHub App permission; approving a direction would un-park the item only for the same needs-human to be re-applied, so the park stays until the permission changes",
			"grant the App the missing permission (for example `workflows`) or have a human apply the change, then re-check; hive cannot clear this by deciding")
	}
	if OwnerOnly(in) {
		return ownerOnlyDecision(in, "secrets, PATs and org permissions are the owner's alone; the hive stops opening further failure issues for this root cause")
	}
	if why := strings.TrimSpace(in.HumanOnly); why != "" {
		return humanOnlyDecision(ref, why)
	}
	if target := in.duplicateTarget(); target > 0 && target < in.Number {
		text := fmt.Sprintf("Duplicate of #%d", target)
		return Decision{
			Verdict: VerdictCloseDuplicate, Rule: "dedupe", Text: text,
			Rationale: fmt.Sprintf("the older issue #%d already tracks this; one thread keeps the work moving", target),
			Actions:   []Action{{Kind: ActionCloseDuplicate, Target: target, Text: text}},
		}
	}
	if in.VerifiedDone {
		text := "close " + ref + ": the hive verified it is done"
		return Decision{
			Verdict: VerdictClose, Rule: RuleVerifiedDone, Text: text,
			Rationale: "the pending question is whether to close an issue the hive verified as done, not which of its options to build",
			Actions:   []Action{{Kind: ActionCloseCompleted, Text: text}},
		}
	}
	if in.BlockedOnPRClosed || blockedOnPRRE.MatchString(in.text()) && strings.Contains(strings.ToLower(in.text()), "unmerged") {
		return approveIssue("review-backlog", "keep "+ref+" open: drop the relation to the closed PR, note it here and re-triage; a review-backlog item is never auto-closed when its PR closes unmerged",
			"the PR closing unmerged leaves the work undone")
	}
	// Every rule below approves a direction. An issue that offers a choice
	// is approved only as the option it recommends, never as a bare one.
	if d, ok := competingOptionsDecision(in); ok {
		return d
	}
	if hasLabel(in.Labels, labelFlaky) || flakyRE.MatchString(in.Title) || flakyRE.MatchString(firstLines(in.Body, 6)) {
		d := approveIssue("flaky-test", "quarantine the flaky test with a retry and file a deflake task; do not block on it",
			"a flaky test blocks nothing by policy — quarantine with retry, deflake separately")
		d.Verdict = VerdictQuarantineFlaky
		d.Actions = append([]Action{{Kind: ActionLabelsAdd, Labels: []string{LabelFlakyTest}}}, d.Actions...)
		return d
	}
	if ratchetRE.MatchString(in.Title) || ratchetRE.MatchString(firstLines(in.Body, 10)) {
		d := approveIssue("ci-ratchet", "approve as a ratchet: record the baseline now, fail only on increases, warning-only for one release then enforce",
			"CI hygiene gates land as ratchets so they never block existing work")
		d.Verdict = VerdictAcceptRatchet
		return d
	}
	if hasAnyLabel(in.Labels, labelKindProposal, labelProposal, labelRFC) && proposalRE.MatchString(in.Body) {
		d := approveIssue("design-proposal", "accept as proposed with the explicit defaults stated in the acceptance criteria; anything not stated keeps today's behaviour",
			"a proposal with concrete acceptance criteria is decided by accepting it as written")
		d.Verdict = VerdictAcceptProposal
		return d
	}
	if IsProposal(in.Title, in.Labels) {
		if kind, detail, ok := ProposalEvidence(in.Title, in.Body); ok {
			return approveIssue("proposal-approve-evidence", "approve as proposed: "+detail+", so the cost of the gate is already paid for",
				"the proposal carries "+kind+" evidence — "+detail+" — which is what justifies a new gate")
		}
		if hiveFiled(in) {
			return notNowDecision(ref)
		}
	}
	d := approveIssue("default-approve", "go with the recommendation; where options remain, take the one that keeps work moving and is reversible",
		"no owner rule singles this out; the standing default is the hive's own recommendation")
	for _, n := range sortedInts(in.Overlaps) {
		d.Actions = append(d.Actions, Action{Kind: ActionLink, Target: n, Text: fmt.Sprintf("overlaps #%d", n)})
	}
	return d
}

// hivePolicyRecommendation is the sentence the owner reads on a hive-policy
// item: a real recommendation, in the owner's terms, not "no rule applies".
func hivePolicyRecommendation(in Input) string {
	if in.Kind != KindIssue {
		return "accept the proposal as written with its stated defaults, or close it as won't-fix if it widens the hive's write scope"
	}
	rec := "approve `" + strings.TrimSpace(in.Title) + "` as proposed"
	lower := strings.ToLower(in.Body)
	if strings.Contains(lower, "proposal") && (strings.Contains(lower, "acknowledg") || strings.Contains(lower, "approved-direction")) {
		rec += " — proposals nobody has acknowledged should not be actionable"
	}
	if strings.Contains(lower, "opt-in") {
		rec += "; make it default-on for the lanes it names rather than opt-in"
	}
	return rec
}

// operatorActionDecision answers a self-report whose fix is the spoke
// owner's: one comment naming who does what, no approved-direction, no
// implementer, the park kept so the actionable set never sees it.
func operatorActionDecision(sr SelfReport, remedy string) Decision {
	text := operatorActionPrefix + sr.OperatorInstruction(remedy)
	return Decision{
		Verdict: VerdictOperatorAction, Rule: "selfreport-operator-action", Text: text,
		Rationale: "the `" + sr.Class + "` self-report is not code work: the remedy is on the reporting spoke, so handing it to an implementer agent only loops back here; it closes itself once the report stops recurring (or `/fixed`)",
		KeepsPark: true,
		Actions: []Action{
			{Kind: ActionLabelsAdd, Labels: []string{LabelNeedsOwner}},
			{Kind: ActionRecommendOnly, Text: text},
		},
	}
}

// ciPendingDecision declines to release a PR whose checks are still
// running: nothing is written and the PR stays parked until they finish.
func ciPendingDecision(ref string) Decision {
	return Decision{
		Verdict: VerdictRefused, Rule: RuleCIPending,
		Text:      "wait on " + ref + ": CI is still running on the current head",
		Rationale: "CI is still running on the current head, so there is nothing yet to approve; decide again once the checks finish",
		KeepsPark: true,
	}
}

// notNowDecision declines a hive-filed proposal that shows neither an
// incident nor a recurrence: the reason is posted and the issue is closed
// as not planned, the way a declined proposal leaves the tracker.
// advisoryDecision decides a hive advisory (hivecommons/hive#15754). Its
// items are the hive's own work: while any is open nothing is written and
// the advisory stays open (not parked — the tracker never parks one); once
// all are resolved it is closed as completed.
func advisoryDecision(ref string, adv AdvisoryChecklist) Decision {
	if adv.Total > 0 && adv.Resolved < adv.Total {
		return Decision{
			Verdict: VerdictRefused, Rule: RuleAdvisoryInProgress,
			Text:      fmt.Sprintf("keep %s open: the hive is working its items (%d/%d resolved)", ref, adv.Resolved, adv.Total),
			Rationale: fmt.Sprintf("the hive is working the items (%d/%d resolved); the advisory closes itself when all are", adv.Resolved, adv.Total),
			KeepsPark: true,
		}
	}
	text := fmt.Sprintf("close %s: its items are tracked by the hive", ref)
	rationale := "an advisory is a note, not work; nothing waits on it"
	if adv.Total > 0 {
		text = fmt.Sprintf("close %s: all %d items are resolved", ref, adv.Total)
		rationale = fmt.Sprintf("all %d of the advisory's items are resolved; nothing is left to read", adv.Total)
	}
	return Decision{
		Verdict: VerdictClose, Rule: RuleAdvisoryResolved, Text: text, Rationale: rationale,
		Actions: []Action{{Kind: ActionCloseCompleted, Text: text}},
	}
}

func notNowDecision(ref string) Decision {
	text := "not now: no incident or recurrence justifies the cost of " + ref + " yet; re-propose with the incident or the repeated instances it would have prevented"
	return Decision{
		Verdict: VerdictNotNow, Rule: "proposal-not-now", Text: text,
		Rationale: "a hive-filed proposal is paid for by evidence; without an incident it would have prevented or a class it would end, the cost is speculative",
		Actions:   []Action{{Kind: ActionCloseNotNow, Text: text}},
	}
}

func approveIssue(rule, text, rationale string) Decision {
	return Decision{
		Verdict: VerdictApprove, Rule: rule, Text: text, Rationale: rationale,
		Actions: []Action{decisionComment(text), {Kind: ActionLabelsAdd, Labels: []string{LabelTriageAccepted}}},
	}
}

func recommendOnly(rule, rationale, recommendation string) Decision {
	text := recommendLead + recommendation + "; owner to confirm"
	return Decision{
		Verdict: VerdictRecommendOnly, Rule: rule, Text: text, Rationale: rationale, KeepsPark: true,
		Actions: []Action{{Kind: ActionRecommendOnly, Text: text}},
	}
}

// tokenWordRE is a token named as a word: "patch" names none.
var tokenWordRE = regexp.MustCompile(`(?i)\b(?:pats?|scopes?)\b|token`)

// ownerAction names the exact thing the owner must do for an owner-only item.
// A fixed sentence is used only where what it says is checked: the
// membership, token or secret it names is in the item's title, question or
// park reasons, and the labels it tells the owner to remove are on the item.
// Where nothing is checked, the item's own question says what is left, and
// who does it stays a person (hivecommons/hive#27810: "Set or rotate the
// secret named in the title or question" on an issue that named no secret
// and carried neither label).
func ownerAction(in Input) string {
	// The labels the owner is told to remove: only the ones on the item.
	var remove []string
	for _, label := range []string{LabelDecisionNeeded, LabelNeedsOwner} {
		if hasLabel(in.Labels, label) {
			remove = append(remove, "`"+label+"`")
		}
	}
	step := func(what string) string {
		if len(remove) == 0 {
			return what
		}
		return what + ", then remove " + strings.Join(remove, " and ")
	}
	if line := ownerAskLine(in); line != "" && !ownerMarkersRE.MatchString(in.headline()) && !secretsRE.MatchString(in.headline()) {
		// The body says what is needed: repeat it instead of guessing.
		return step("do what the issue asks (\"" + strings.ReplaceAll(line, "@", "") + "\")")
	}
	t := strings.ToLower(strings.Join([]string{in.Title, in.Question, strings.Join(in.Reasons, " ")}, " "))
	switch {
	case strings.Contains(t, "org") && (strings.Contains(t, "member") || strings.Contains(t, "permission")):
		return step("grant or adjust the organization membership/permission the item names")
	case tokenWordRE.MatchString(t):
		return step("rotate or re-scope the token the item names, in the hive's secret store")
	case strings.Contains(t, "secret"):
		return step("set or rotate the secret the item names")
	}
	// No fixed sentence is checked against this item: what is left is said in
	// its own words, and a person does it.
	if own := askpolicy.PlainLogins(strings.TrimSpace(in.Question)); own != "" {
		return step("do what it asks, yourself: " + own)
	}
	if line := ownerAskLine(in); line != "" {
		return step("do what the issue asks (\"" + strings.ReplaceAll(line, "@", "") + "\")")
	}
	return "a person does this one; the hive may not"
}

func decidePR(in Input) Decision {
	ref := "#" + strconv.Itoa(in.Number)
	if HivePolicyChange(in) {
		return recommendOnly("hive-policy", "this PR changes the hive's own policy or scope; the owner confirms those", "approve "+ref+" as written if the change is intended, else request changes")
	}
	if OwnerOnly(in) {
		return ownerOnlyDecision(in, "secrets, PATs and org permissions are the owner's alone")
	}
	if d, ok := decideHiveSuperseder(in, ref); ok {
		return d
	}
	// A head the security review routed to a person is a person's to read,
	// whatever else holds: no release, no fixer direction — with one
	// narrow, owner-accepted exception (hivecommons/hive#27328): a hold
	// whose entire diff is proved to be read-level workflow permission
	// additions. The adopted-in-place branch below says the same in its own
	// words (RuleAdoptedSecurityFinding), so it keeps that case.
	if !in.AdoptedByHive {
		why := strings.TrimSpace(in.HumanOnly)
		if why == "" && in.SecurityRequiresPerson {
			if d, ok := readOnlyScopesRelease(in, ref); ok {
				return d
			}
			why = HumanOnlySecurityReview
		}
		if why != "" {
			return humanOnlyDecision(ref, why)
		}
	}
	// The adjudicator's hand-off stands on this head: the step it names is
	// a person's (or the confirmation the delegate can carry out itself
	// once nothing else is owed), never a worker's "make CI green"
	// (hivecommons/hive#28783).
	if d, ok := decideReviewerHandoff(in, ref); ok {
		return d
	}
	if in.SentinelAlert {
		if !in.TrustedAuthor {
			return recommendOnly("sentinel-untrusted", "a sentinel alert on a PR from an author without write access is a human review", "review the sentinel finding on "+ref+" and remove the sentinel label if intended")
		}
		reason := strings.TrimSpace(in.SentinelReason)
		if reason == "" {
			reason = "sensitive path"
		}
		text := "reviewed, intended: " + reason + " — trusted author, change is as intended"
		return Decision{
			Verdict: VerdictApprove, Rule: "sentinel-trusted", Text: text,
			Rationale: "a sensitive-path sentinel alert on a trusted author's PR is approved with a one-line rationale; the sentinel label itself is only cleared by a person, so the merge follows once it is removed",
			Actions:   []Action{decisionComment(text), {Kind: ActionApproveReview}},
		}
	}
	// Two open PRs for one issue in different lanes (hivecommons/hive#15810):
	// the queue holds both and the hive only names the choice.
	if d, ok := decideClaimConflict(in, ref); ok {
		return d
	}
	// Two open PRs for one issue (hivecommons/hive#15395): the merge
	// queue already picked the survivor (green first, then earlier); the
	// held one closes as superseded, the kept one is released.
	if d, ok := decideTrainDuplicate(in, ref); ok {
		return d
	}
	// A head parked on DCO or the reporter-trust gate must clear that gate
	// before a competing-PR rule can release or supersede it.
	if !in.DCOMissing && !in.ReporterTrustHold {
		if d, ok := decideCompeting(in, ref); ok {
			return d
		}
	}
	// A contributor PR the idle clock flagged abandoned: nothing the hive
	// can do moves it, so a person closes it as stale or takes it over.
	// Recommend-only; it never closes.
	if d, ok := decideAbandoned(in, ref); ok {
		return d
	}
	// A head whose only blocker left is a fork-guarded check: neither the
	// fixer nor the author can turn it green, so the maintainer's step is
	// recommended and the park kept (hivecommons/hive#14273).
	if d, ok := decideForkGuard(in, ref); ok {
		return d
	}
	// A PR the hive adopted in place is the hive's own to fix: the
	// reviewer's finding and the head's blockers go to the fixer, never
	// "back to the author" (hivecommons/hive#15722).
	if d, ok := decideAdoptedByHive(in, ref); ok {
		return d
	}
	// The only thing left is a reviewer looking again: their step, never a
	// fix for a worker.
	if d, ok := decideReReview(in, ref); ok {
		return d
	}
	// The contributor-PR ladder (hivecommons/hive#15289): already fixed →
	// mergeable as-is → rebase-then-merge → return to contributor →
	// adopt-supersede, in that order, so a PR whose issue a merged PR
	// already closed is closed as superseded rather than adopted. A
	// person's PR leaves the ladder after the already-fixed rung.
	if d, ok := decideLadder(in, ref); ok {
		return d
	}
	// A person pushed this PR themselves (an owner, or author/human):
	// it is theirs to fix, never the hive's to adopt (hivecommons/hive#15202).
	if in.PersonAuthored() {
		if d, ok := decideReturnToAuthor(in, ref); ok {
			return d
		}
	}
	if !in.HiveAuthored && !in.PersonAuthored() && !in.ContributorOnline && in.WorkflowPath && (in.AdoptionStalled || in.AdoptionGraceElapsed || in.Conflicting || in.CIRed() || in.DCOMissing) {
		// The adoption engine refuses to publish a contributor's fenced-
		// file edits from the App (contributor-lane:workflow-path,
		// hivecommons/hive#28724), so an adopt-supersede here is decided
		// and never executed (hivecommons/hive#15188). Same rule as the
		// issue-side gap (#15127) so the tracker routes it to the
		// capability blocker.
		return recommendOnly(RuleCapabilityGap, "the PR edits "+prstage.FencedFileList+", and the hive never publishes those edits on a branch of this repository, so the adoption fence refuses to supersede it; deciding to adopt cannot take effect",
			"a person pushes the fix to the PR's own branch and merges "+ref+" on GitHub, or cherry-picks it onto a maintainer-owned branch, or closes it as superseded")
	}
	if in.ReporterTrustHold && in.CIGreen && !in.Conflicting && !in.DCOMissing {
		d := releasePR("reporter-trust", "approve "+ref+": the fixing PR is sound, so the reporter-trust hold is cleared", "a reporter-trust hold is cleared when the fixing PR is sound")
		d.Actions = append(d.Actions, Action{Kind: ActionLabelsAdd, Labels: []string{LabelTriageAccepted}})
		return d
	}
	if fix := fixList(in); len(fix) > 0 {
		return fixThenMerge(in, fix)
	}
	// CIRed is false while checks are merely pending, so fixList above names
	// nothing for a head still running its checks; without this the two
	// approvals below ("green head") fired on a head that was not green
	// (hivecommons/hive#18889).
	if in.CIPending {
		return ciPendingDecision(ref)
	}
	// The approvals below are for a green head. fixList names every red
	// check someone can fix, so a red head still here is red only on a fork
	// guard: the maintainer's step, never an approval (hivecommons/hive#14273).
	if in.CIRed() {
		return forkGuardDecision(in, ref)
	}
	if in.IsSmall() || in.LowRiskPaths {
		return releasePR("small-low-risk", "approve "+ref+": small, necessary, low-risk change on a green head", "small low-risk changes (CI pins, read-only RBAC, warning text, workflow hygiene) are approved once checked")
	}
	what := "nothing blocks it"
	if in.ReviewerRequiresHuman {
		what = "reviewer question answered with the reversible default"
	}
	return releasePR("default-release", "approve "+ref+": green head, "+what+" — proceed as implemented", "no owner rule holds this back; a merge is reversible and keeps work moving")
}

// RuleAdoptedFixer: the hive adopted the PR in place, so the reviewer's
// finding and the head's blockers are its own fixer's to address; no person
// and no contributor is asked. RuleAdoptedSecurityFinding is the one case
// the fixer cannot settle alone: the security review withheld approval,
// and that policy call is a person's (hivecommons/hive#15722).
const (
	RuleAdoptedFixer           = "adopted-fixer"
	RuleAdoptedSecurityFinding = "adopted-security-finding"
	// RuleAdoptedPushRefused: the hive adopted the PR but cannot push its
	// branch and the author is offline, so a person pushes or closes it.
	RuleAdoptedPushRefused = "adopted-push-refused"
)

// ruleFixThenMerge is fixThenMerge's rule name.
const ruleFixThenMerge = "fix-then-merge"

// decideAdoptedByHive is the adopted-in-place branch of decidePR. The hive
// owns the branch, so "send it back to its author" is wrong — the hive is
// the author now. A reviewer requires_human or a head blocker becomes a
// direction the hive's fixer carries out; a security finding is named in
// full and left to a person. A green, unquestioned adopted head falls
// through to the ordinary rules.
func decideAdoptedByHive(in Input, ref string) (Decision, bool) {
	if in.Kind != KindPR || !in.AdoptedByHive || in.HiveAuthored || in.PersonAuthored() {
		return Decision{}, false
	}
	finding := strings.TrimSpace(in.ReviewerFinding)
	if in.ReviewerRequiresHuman && in.SecurityFinding {
		what := "the security review withheld approval"
		if finding != "" {
			what = finding
		}
		return recommendOnly(RuleAdoptedSecurityFinding,
			"the hive adopted "+ref+" and owns its branch, but the reviewer's finding is a security one — "+what+" — and that policy call is a person's, not the fixer's",
			"read the finding on "+ref+" ("+what+") and reply `/hive decision <instruction>` for the hive's fixer to carry out, or close it"), true
	}
	var fix []string
	if in.ReviewerRequiresHuman {
		item := "address the reviewer's finding"
		if finding != "" {
			item += " (" + finding + ")"
		}
		fix = append(fix, item)
	}
	fix = append(fix, fixList(in)...)
	if len(fix) == 0 {
		return Decision{}, false
	}
	if why := strings.TrimSpace(in.AdoptedPushRefused); why != "" {
		return decideAdoptedPushRefused(in, ref, why, fix), true
	}
	text := "hive's fixer: " + strings.Join(fix, ", ") + " on " + ref + "; " + in.thenMerges()
	return Decision{
		Verdict: VerdictDirection, Rule: RuleAdoptedFixer, Text: text,
		Rationale: "the hive adopted " + ref + " in place and owns its branch, so the reviewer's finding is the hive's own fixer's to address — not the contributor's and not a person's (hivecommons/hive#15722)",
		Actions:   []Action{decisionComment(text)},
	}, true
}

// decideAdoptedPushRefused answers an adopted PR whose branch the hive
// cannot push. A connected author can push it, so it goes back to them with
// the fix list; otherwise only a person can, so the park stays with the one
// who asked, with the reason.
func decideAdoptedPushRefused(in Input, ref, why string, fix []string) Decision {
	if in.ContributorOnline || in.ReworkPickedUp {
		who := in.AuthorWord()
		text := who + " is connected and the hive cannot push " + ref + " (" + why + "): " + strings.Join(fix, ", ") + " on " + ref + "; " + in.thenMerges()
		return Decision{
			Verdict: VerdictDirection, Rule: RuleReturnToContributor, Text: text,
			Rationale: "the hive adopted " + ref + " but cannot push its branch — " + why + " — and " + who + " is connected, so the fix list goes back to them",
			Actions:   []Action{decisionComment(text)},
		}
	}
	step := ""
	if guarded := in.ForkGuarded(); len(guarded) > 0 {
		step = ", then acts on " + forkGuardCheckWords(guarded) + ","
	}
	return recommendOnly(RuleAdoptedPushRefused,
		"the hive adopted "+ref+" but cannot push its branch — "+why+" — so its fixer cannot carry out a direction, and "+in.OfflineWording(),
		"a maintainer pushes the fix to "+ref+" ("+strings.Join(fix, ", ")+")"+step+" or closes it; the hive cannot")
}

// RuleAbandonedStale: a contributor PR the idle clock flagged abandoned
// (governor.labels.stage.abandon_after). The hive recommends closing it as
// stale or a person taking it over and keeps the park; it never closes.
const RuleAbandonedStale = "abandoned-stale"

// decideAbandoned answers an abandoned contributor PR. A PR whose author's
// relay has picked the rework up is not abandoned in fact, so it falls
// through to the ordinary rules; so do the hive's own PRs, which never carry
// the flag. Closing or taking over someone's work is the owner's call
// (hivecommons/hive#17292), so the answer is always recommendOnly.
func decideAbandoned(in Input, ref string) (Decision, bool) {
	if in.Kind != KindPR || !in.Abandoned || in.HiveAuthored || in.ReworkPickedUp {
		return Decision{}, false
	}
	why := strings.TrimSpace(in.AbandonedReason)
	if why == "" {
		why = "abandoned past the idle threshold"
	}
	return recommendOnly(RuleAbandonedStale,
		ref+" is "+why+" — parked with no push, comment or review from anyone but the hive for longer than governor.labels.stage.abandon_after, and nothing the hive can push moves it; closing or taking over another author's work is a person's call",
		"close "+ref+" as stale (say how to reopen), or have a person take it over; the hive does neither on its own"), true
}

// RuleHiveSuperseder is the owner's superseder rule: "if a pr is superseded
// by a pr that a hive agent creates, it should auto merge" — the only
// exception being the sentinel or some other emergent problem with the PR.
const RuleHiveSuperseder = "hive-superseder-automerge"

// decideHiveSuperseder applies RuleHiveSuperseder to the hive's own
// superseding PR. Without a hard stop or a recorded sign-off question the
// PR is released (the lane merges it once CI/review are clean; an ordinary
// reviewer finding is the fixer's, not a decision). A hard stop or a
// sign-off question keeps the park and is named in the recommendation.
func decideHiveSuperseder(in Input, ref string) (Decision, bool) {
	if in.Kind != KindPR || !in.HiveSuperseding {
		return Decision{}, false
	}
	if stop := strings.TrimSpace(in.HiveSupersederHardStop); stop != "" {
		return recommendOnly(RuleHiveSuperseder,
			"the hive's superseding PR auto-merges by the owner's rule, except for the sentinel or an emergent problem — and this one has one: "+stop,
			"look at "+ref+" ("+stop+"): clear the stop (acknowledge the sentinel finding, release the hold, or fix the head) and the lane merges it; else close it"), true
	}
	if question := strings.TrimSpace(in.Question); in.SignOffQuestion && question != "" {
		return recommendOnly(RuleHiveSuperseder,
			"the hive's superseding PR has a recorded reviewer sign-off question; sign-off is still required even without a hard stop",
			"answer the reviewer's question on "+ref+": "+question), true
	}
	if in.SentinelAlert {
		return Decision{}, false
	}
	return releasePR(RuleHiveSuperseder,
		"approve "+ref+": hive-authored superseding PR — auto-merging once CI/review are clean (owner rule: a PR the hive creates to supersede another auto-merges; reviewer findings go to the fixer)",
		"the owner's rule: a PR the hive creates to supersede another auto-merges with no operator decision; only the sentinel or an emergent problem (hold, exhausted fixes, red CI, unresolvable conflict) parks it"), true
}

// RuleOnePRPerIssue: the merge queue carries one PR per issue; the one it
// held as a duplicate closes as superseded by the one it kept.
const RuleOnePRPerIssue = "one-pr-per-issue"

// RuleSameIssueClaimConflict: two open PRs in different merge lanes claim
// one issue and nobody has decided which lands; the queue admits neither
// and the hive names the choice without making it (hivecommons/hive#15810).
const RuleSameIssueClaimConflict = "same-issue-claim-conflict"

// decideClaimConflict is the recommend-only answer for a PR the merge
// queue holds on an undecided same-issue claim: the hive's own PR and a
// trusted human's PR for hivecommons/hive#15773 both marched toward merge
// because each lane saw only its own. The hive does not pick — it names
// the two PRs and the two ways out; Approve on one row admits that PR,
// Close as superseded on the other ends the conflict.
func decideClaimConflict(in Input, ref string) (Decision, bool) {
	if in.Kind != KindPR || in.ClaimConflictWith <= 0 {
		return Decision{}, false
	}
	other := fmt.Sprintf("#%d", in.ClaimConflictWith)
	issue := "the same issue"
	if in.ClaimConflictIssue > 0 {
		issue = fmt.Sprintf("issue #%d", in.ClaimConflictIssue)
	}
	return recommendOnly(RuleSameIssueClaimConflict,
		fmt.Sprintf("%s and %s both claim %s from different merge lanes; the merge queue admits neither until one is closed or approved, so two implementations of one fix never both land", ref, other, issue),
		fmt.Sprintf("keep %s, close %s — or keep %s, close %s; the hive will not pick", other, ref, ref, other)), true
}

// decideTrainDuplicate resolves a same-issue pair the merge queue split
// (hivecommons/hive#15395). The queue's pick stands: it picks between
// heads at the merge gate and keeps the pick until the kept PR closes or
// is blocked for good (hivecommons/hive#17439). Deciding on the held PR
// closes it as superseded by the kept one, with a comment; deciding on
// the kept PR releases it and names the duplicate the queue holds. A
// paused repo only gets the recommendation.
func decideTrainDuplicate(in Input, ref string) (Decision, bool) {
	if in.Kind != KindPR {
		return Decision{}, false
	}
	issue := ""
	if in.TrainDuplicateIssue > 0 {
		issue = fmt.Sprintf(" for issue #%d", in.TrainDuplicateIssue)
	}
	if in.TrainDuplicateOf > 0 {
		winner := fmt.Sprintf("#%d", in.TrainDuplicateOf)
		text := fmt.Sprintf("superseded by %s: both PRs fix the same issue%s; the merge queue carries one PR per issue and kept %s (green first, then the earlier-opened)", winner, issue, winner)
		rationale := fmt.Sprintf("%s and %s declare the same closing issue%s; the merge queue holds one PR per issue and kept %s, so %s closes as superseded with credit", ref, winner, issue, winner, ref)
		if in.RepoPaused {
			return recommendOnly(RuleOnePRPerIssue, rationale+"; the repo is paused, so the hive only recommends", "close "+ref+" as superseded by "+winner), true
		}
		note := fmt.Sprintf("Thank you for this PR. %s fixes the same issue%s and the merge queue carries one PR per issue; it kept %s (green first, then the earlier-opened), so the hive is closing this one as superseded. Your work is credited on the issue.", winner, issue, winner)
		return Decision{
			Verdict: VerdictCloseSuperseded, Rule: RuleOnePRPerIssue, Text: text,
			Rationale: rationale,
			Actions:   []Action{{Kind: ActionCloseDuplicate, Target: in.TrainDuplicateOf, Text: note}},
		}, true
	}
	for _, other := range in.Competing {
		if !other.HeldDuplicate {
			continue
		}
		held := fmt.Sprintf("#%d", other.Number)
		if in.Conflicting || in.CIRed() || in.DCOMissing {
			return recommendOnly(RuleOnePRPerIssue,
				fmt.Sprintf("the merge queue kept %s over %s%s, but %s is not mergeable now (%s); the queue keeps it until it closes or is blocked for good", ref, held, issue, ref, mergeBlockers(in)),
				"fix "+ref+" ("+mergeBlockers(in)+"), or decide on "+held+" to let it supersede this one"), true
		}
		return releasePR(RuleOnePRPerIssue,
			fmt.Sprintf("approve %s: the merge queue carries one PR per issue%s and kept this one; %s is held as its duplicate and closes as superseded once this merges", ref, issue, held),
			"one PR per issue in the merge queue; the kept PR merges, the held duplicate closes as superseded"), true
	}
	return Decision{}, false
}

// decideCompeting applies "prefer an adequate contributor PR over a hive
// duplicate" when the item has a competing PR. Mergeability alone cannot
// establish adequacy, so closing a hive PR requires a human comparison.
func decideCompeting(in Input, ref string) (Decision, bool) {
	for _, other := range in.Competing {
		switch {
		case in.HiveAuthored && !other.HiveAuthored && other.Mergeable && other.Current:
			return recommendOnly("prefer-contributor",
				"mergeability and an issue reference do not establish that a competing PR adequately replaces the hive's work",
				fmt.Sprintf("compare #%d with %s for issue coverage, passing checks and review approval; keep %s open until that comparison confirms the contributor's PR is an adequate replacement", other.Number, ref, ref)), true
		case !in.HiveAuthored && other.HiveAuthored && in.CIGreen && !in.Conflicting:
			return releasePR("prefer-contributor", "approve "+ref+": the contributor's PR is mergeable and current, so it lands ahead of the hive's duplicate", "an adequate contributor PR beats a hive duplicate"), true
		case !in.HiveAuthored && other.HiveAuthored:
			return Decision{
				Verdict: VerdictCloseSuperseded, Rule: "prefer-contributor",
				Text:      fmt.Sprintf("superseded by #%d with credit: this contributor PR is not mergeable/current, the hive's carries the work", other.Number),
				Rationale: "the contributor's PR is neither mergeable nor current, so the hive's supersedes it with credit",
				Actions:   []Action{{Kind: ActionCloseDuplicate, Target: other.Number, Text: fmt.Sprintf("superseded by #%d (with credit to the original author)", other.Number)}},
			}, true
		}
	}
	return Decision{}, false
}

// PersonAuthored: a human or one of this hive's owners pushed the PR
// themselves. Such a PR is never a "contributor" with an expected connected
// hive, so the contributor-offline rule and adoption do not apply to it.
func (in Input) PersonAuthored() bool { return in.HumanAuthor || in.OwnerAuthor }

// RuleReturnToAuthor hands a person's PR back to that person with the exact
// fix list and the reviewer's question, instead of adopting it.
const RuleReturnToAuthor = "return-to-author"

// decideReturnToAuthor is the person-authored branch of decidePR: a head that
// is not mergeable, or a reviewer question still open, goes back to the
// author by name. A green, mergeable head with no open question falls
// through to the ordinary approve rules.
// RuleOwnerQuestion: the review ended on a question for the owner. The hive
// decides nothing and relays nothing: the owner answers it.
const RuleOwnerQuestion = "owner-question"

// ownerQuestionDecision keeps the park and states the reviewer's question as
// the thing the owner answers, with every login written without its at sign.
func ownerQuestionDecision(ref, question string) Decision {
	return recommendOnly(RuleOwnerQuestion,
		"the hive's review asked the owner a question on "+ref+" that its author cannot answer, so the hive does not send it back",
		"answer the reviewer's question on "+ref+": "+askpolicy.PlainLogins(question))
}

// RuleTrustedAuthorChangeRequest: a change request on a trusted author's
// own pull request. The asker and the person a note would go to are never
// the same person (hivecommons/hive#27736), so the change request is
// posted by the hive itself and carried by the author's relay or the
// takeover clock, never handed to the author as their note.
const RuleTrustedAuthorChangeRequest = "trusted-author-change-request"

// trustedAuthorChangeRequestDecision is decideReturnToAuthor's rule-3 branch
// (hivecommons/hive#27736): the change request and the rest of the fix list
// are said in the hive's own voice, addressed to nobody, and the direction
// is recorded for the author's relay to claim.
func trustedAuthorChangeRequestDecision(in Input, ref string, fix []string) Decision {
	text := strings.Join(fix, ", ") + "; the hive posts the change request itself on " + ref +
		" and the author's relay or the takeover clock carries the work; " + in.thenMerges()
	return Decision{
		Verdict: VerdictDirection, Rule: RuleTrustedAuthorChangeRequest, Text: text,
		Rationale: "a change request on a trusted author's own pull request is never addressed to its author, who is the owner the dialog asks; the hive posts the change request itself and the work is carried by the author's relay or the takeover clock (hivecommons/hive#27736)",
		Actions:   []Action{decisionComment(text)},
	}
}

// ReturnToAuthor is decideReturnToAuthor for callers outside the policy
// (the 090 human-merge decider): the person's PR goes back to them with
// the fix list and the reviewer's question; ok=false when nothing is owed.
func ReturnToAuthor(in Input) (Decision, bool) {
	d, ok := decideReturnToAuthor(in, "#"+strconv.Itoa(in.Number))
	return PlainDecision(d), ok
}

func decideReturnToAuthor(in Input, ref string) (Decision, bool) {
	fix := fixList(in)
	question := strings.TrimSpace(in.Question)
	if len(fix) == 0 && question == "" {
		return Decision{}, false
	}
	if in.ReviewerRequiresHuman && question != "" && !in.SecurityFinding {
		// The reviewer put this question to a maintainer: a policy call the
		// author cannot answer. It is the owner's choice and is never relayed
		// to the author (hivecommons/hive#27691). What the head itself needs
		// still goes back to its author, without the question.
		if len(fix) == 0 {
			return ownerQuestionDecision(ref, question), true
		}
		question = ""
	}
	if (in.TrustedAuthor || in.OwnerAuthor) && question == "" && in.changeRequestOwed() != "" {
		// Rule 3 (hivecommons/hive#27736): the asker and the person a note
		// would go to are never the same person. A change request on a
		// trusted author's own pull request is never addressed to its
		// author — the owner the dialog asks: the hive posts the change
		// request itself, and the work is carried by the author's relay or
		// the takeover clock.
		return trustedAuthorChangeRequestDecision(in, ref, fix), true
	}
	who := "the author"
	if a := strings.TrimSpace(in.Author); a != "" {
		who = strings.TrimPrefix(a, "@")
	}
	var parts []string
	if len(fix) > 0 {
		parts = append(parts, who+": "+strings.Join(fix, ", ")+" on "+ref+"; "+in.thenMerges())
	}
	if question != "" {
		parts = append(parts, who+", the reviewer asked: "+question)
	}
	text := strings.Join(parts, " — ")
	if len(fix) == 0 && len(in.ForkGuarded()) > 0 {
		// Only the reviewer's question is the author's; the fork guard
		// is a maintainer's step after it (hivecommons/hive#14273).
		tail := in.thenMerges()
		if strings.HasSuffix(text, "?") || strings.HasSuffix(text, ".") {
			text += " " + strings.ToUpper(tail[:1]) + tail[1:]
		} else {
			text += "; " + tail
		}
	}
	return Decision{
		Verdict: VerdictDirection, Rule: RuleReturnToAuthor, Text: text,
		Rationale: "a person pushed this PR themselves, so the hive asks that person instead of adopting the work (hivecommons/hive#15202)",
		Actions:   []Action{decisionComment(text)},
	}, true
}

// fixThenMerge is the direction for a head that is not mergeable yet: it
// names the fix and nothing else.
func fixThenMerge(in Input, fix []string) Decision {
	text := strings.Join(fix, ", ") + "; keep the smallest reversible change, " + in.thenMerges()
	return Decision{
		Verdict: VerdictDirection, Rule: ruleFixThenMerge, Text: text,
		Rationale: "the head is not mergeable yet; the direction names the fix and nothing else",
		Actions:   []Action{decisionComment(text)},
	}
}

func releasePR(rule, text, rationale string) Decision {
	return Decision{
		Verdict: VerdictApprove, Rule: rule, Text: text, Rationale: rationale,
		Actions: []Action{decisionComment(text), {Kind: ActionApproveReview}},
	}
}

func sortedInts(in []int) []int {
	out := append([]int(nil), in...)
	sort.Ints(out)
	return out
}

// Rails is the safety-rail context ApplyRails reads.
type Rails struct {
	// Held: the item carries a hold label. The delegate never acts on it.
	Held bool
	// AllowedActions overrides the allowed set (nil = AllowedActions).
	AllowedActions []ActionKind
	// PersonAuthored: a human or owner pushed the PR; adopt-supersede is
	// refused whatever the rule chose (hivecommons/hive#15202).
	PersonAuthored bool
}

// RefusalAdoptPersonAuthored is the refusal ApplyRails records when a rule
// asked to adopt a person's PR.
const RefusalAdoptPersonAuthored = "adopt-supersede: a person pushed this PR themselves; the hive asks the author instead of adopting it"

// ApplyRails enforces the safety rails on a decision: a held item is refused
// outright; actions outside the allowed set are dropped with a refusal; a
// hold label is never removed; a decision whose every action was dropped
// becomes recommend-only.
func ApplyRails(d Decision, r Rails) Decision {
	if r.Held {
		return Decision{
			Verdict: VerdictRefused, Rule: RuleHold,
			Rationale: "the item carries `hold`; the delegate does not act on held items",
			KeepsPark: true, Refusals: []string{"held: all actions refused"},
		}
	}
	allowed := r.AllowedActions
	if allowed == nil {
		allowed = AllowedActions
	}
	ok := map[ActionKind]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	out := d
	out.Actions = nil
	for _, a := range d.Actions {
		if !ok[a.Kind] {
			out.Refusals = append(out.Refusals, fmt.Sprintf("%s: not in the allowed action set", a.Kind))
			continue
		}
		if a.Kind == ActionLabelsRemove && (hasLabel(a.Labels, LabelHold) || hasLabel(a.Labels, LabelDecisionNeeded)) {
			out.Refusals = append(out.Refusals, "labels-remove hold: the delegate never lifts a hold")
			continue
		}
		if a.Kind == ActionAdoptSupersede && r.PersonAuthored {
			out.Refusals = append(out.Refusals, RefusalAdoptPersonAuthored)
			continue
		}
		out.Actions = append(out.Actions, a)
	}
	if len(out.Actions) == 0 && d.Verdict != VerdictRefused {
		// A decision that already refuses with no actions (an advisory the
		// hive is still working) stays a no-write refusal, not a
		// recommendation comment.
		out.Verdict = VerdictRecommendOnly
		out.KeepsPark = true
		out.Actions = []Action{{Kind: ActionRecommendOnly, Text: recommendLead + d.Text + "; owner to confirm"}}
	}
	return out
}

// Run is Decide followed by ApplyRails with the hold rail read from the labels.
func Run(in Input) Decision {
	return PlainDecision(ApplyRails(Decide(in), Rails{Held: HeldByLabels(in.Labels), PersonAuthored: in.PersonAuthored()}))
}

// PlainDecision writes every login in a decision's text without its at sign:
// what the hive shows in the "Let hive decide" dialog, and what it posts as
// its own decision, must not notify anybody by a mention
// (hivecommons/hive#27736). A person is named; nobody is pinged.
func PlainDecision(d Decision) Decision {
	d.Text, d.Rationale = askpolicy.PlainLogins(d.Text), askpolicy.PlainLogins(d.Rationale)
	if len(d.Actions) > 0 {
		actions := make([]Action, len(d.Actions))
		for i, a := range d.Actions {
			a.Text = askpolicy.PlainLogins(a.Text)
			actions[i] = a
		}
		d.Actions = actions
	}
	return d
}

// HeldByLabels is the hold rail: a person's `hold`, or the decision-needed
// gate label the hive applied when it handed the item to a person.
func HeldByLabels(labels []string) bool {
	return hasLabel(labels, LabelHold) || hasLabel(labels, LabelDecisionNeeded)
}

// CommentBody renders the comment the delegate posts for a decision: the
// `/hive decision <text>` line a maintainer would type (or the
// recommendation when the park is kept), the rationale, the plain-words
// block (PlainWords), the attribution and the audit marker. Callers that
// know the item kind and the effect timeout use CommentBodyWith.
func CommentBody(d Decision, hiveID, requester string) string {
	return CommentBodyWith(d, hiveID, requester, CommentOptions{})
}
