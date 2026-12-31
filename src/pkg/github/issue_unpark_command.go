package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/writeback"
)

// issueParkingLabels are the labels that park an issue on a person and so
// make it the un-park sweep's business: `needs-human`, the park signal
// `stage/045-needs-decision` (hivecommons/hive#12683), the retired
// spellings — the pre-045 `stage/085-needs-decision`, `needs-decision`,
// `needs-direction` — until the stage reconciler has migrated them, and
// `blocked` (issueBlockedLabel). Only unparkRemovableLabels (plus the
// operator's configured needs_decision / needs_direction names) are ever
// cleared by a /hive command. `hold` is deliberately untouched because it has
// several independent sources (the ACMM level gate, the SHA hold, holdguard
// and a person), and clearing one of them from a comment would silently clear
// all of them.
var issueParkingLabels = []string{issueNeedsHumanLabel, NeedsDecisionStageLabel, legacyIssueNeedsDecisionStageLabel, issueNeedsDecisionLabel, issueNeedsDirectionLabel, issueBlockedLabel}

// unparkRemovableLabels are the park labels `/hive approve` / `/hive
// decision` (and label approval) always remove. `needs-human` is NOT among
// them: it goes through stageengine.DecisionLiftsNeedsHuman, which reads
// who applied it so the reply can attribute the cleared label. The rule
// lifts it for every applier: a maintainer's explicit command is a later,
// stronger signal than a label they added in prose earlier
// (hivecommons/docs#419), and the hive's own `needs-human` left in place
// re-derives stage/045 on the next reconcile so the un-park silently
// reverts (hivecommons/hive#13075, as on #12984). A maintainer who wants
// agents to stay off the issue after deciding says so with `hold`.
var unparkRemovableLabels = []string{NeedsDecisionStageLabel, legacyIssueNeedsDecisionStageLabel, issueNeedsDecisionLabel, issueNeedsDirectionLabel, issueBlockedLabel}

// unparkDoneVerdictLabels returns the hive's own done verdicts the contributor
// queue skips. An accepted `/hive approve` / `/hive decision` sends the issue
// back to work, so they come off with the park labels; left on, the issue
// looks ready but is never offered (hivecommons/hive#21752).
// The configured decision-needed gate label comes off too: its only meaning
// is "waiting for a human decision", which the command just supplied, and
// left on it holds the issue after the un-park (hivecommons/hive#21771).
// `hold` stays: it has several independent sources.
// The already-done label is configurable, so the configured name comes off as
// well as the default one, which the contributor queue also still skips.
func (c *Client) unparkDoneVerdictLabels() []string {
	labels := []string{AlreadyDoneLabel, LikelyDoneLabel, DecisionNeededLabelName()}
	if configured := c.configuredAlreadyDoneLabel(); !labelPresent(labels, configured) {
		labels = append(labels, configured)
	}
	return labels
}

// recordVerifiedOpen adds VerifiedOpenLabel after an un-park took
// LikelyDoneLabel off. The claim pass would otherwise add likely-done again
// from the same merged PR on its next run.
func (c *Client) recordVerifiedOpen(ctx context.Context, owner, repo string, number int, labels []string) error {
	if labelPresent(labels, VerifiedOpenLabel) {
		return nil
	}
	if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{VerifiedOpenLabel}); err != nil { // writeback:solicited follows a maintainer's accepted un-park command
		return fmt.Errorf("adding %s to %s/%s#%d: %w", VerifiedOpenLabel, owner, repo, number, err)
	}
	c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
		WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", VerifiedOpenLabel)
	return nil
}

const maintainerCommandsDocURL = "https://github.com/hivecommons/hive/blob/v5/src/docs/maintainer-commands.md"

// unparkCommandPrefix is the first token of every command this sweep answers.
const unparkCommandPrefix = "/hive"

// unparkNoticeMarker tags the "What to reply" comment the hive keeps on every
// parked issue. There is one per issue, kept as the newest comment
// (ensureUnparkNoticeComment).
const unparkNoticeMarker = "<!-- hive:unpark-notice:9879 -->"

// unparkReplyMarkerPrefix tags the hive's answer to one specific comment. The
// comment ID is appended, which is what makes the sweep idempotent: a command
// whose answer is already on the timeline is never acted on twice.
const unparkReplyMarkerPrefix = "<!-- hive:unpark-reply:9879 id="

// The opening words of the replies that accept an approval or decision: the
// sweep's un-park, the label-driven approval, and a decision recorded on an
// issue whose park the hive lifted (hivecommons/hive#23115). Verified close
// reads them back (isUnparkAcceptedReply).
const (
	unparkAcceptedReplyLead            = "Un-parked by @"
	unparkLabelDrivenAcceptedReplyLead = "Approved by @"
	unparkLiftedDecisionReplyLead      = "Direction recorded from @"
	unparkRFCApprovalReplyLead         = "Approval recorded from @"
)

// unparkCommandScanWindow bounds how far back a command is honoured. A reply
// the hive could not see for a week is stale enough that the maintainer will
// have moved on, and the window also stops a first rollout from replaying
// years of old comments on every parked issue in the fleet.
const unparkCommandScanWindow = 7 * 24 * time.Hour

// DefaultIssueUnparkSweepMaxActions caps the issues one sweep writes to, in the
// same spirit as DefaultTaskListSweepMaxCloses: a misparse cannot rewrite a
// whole backlog's labels in a single tick.
const DefaultIssueUnparkSweepMaxActions = 10

// unparkPermissionLevels are the repository permissions that may unpark an
// issue. It is the same set the dashboard's repo-hold endpoint accepts: some
// contributor lanes run as ordinary user accounts that pass isHumanAuthor, and
// their pull-only tokens are what this check stops.
var unparkPermissionLevels = map[string]bool{"admin": true, "maintain": true, "write": true}

// unparkCommandKind is which command a comment carries.
type unparkCommandKind string

const (
	unparkCommandNone     unparkCommandKind = ""
	unparkCommandApprove  unparkCommandKind = "approve"
	unparkCommandDecision unparkCommandKind = "decision"
	unparkCommandHelp     unparkCommandKind = "help"
	// unparkCommandDone reports that the owner did a step only they could
	// do; the issue goes back to the queue to be verified and closed.
	unparkCommandDone unparkCommandKind = "done"

	// unparkCommandRefusedAIAuthor is a `/hive` command from the account named
	// in project.ai_author. Hive treats that account as itself, so it refuses
	// out loud instead of acting or staying silent.
	unparkCommandRefusedAIAuthor unparkCommandKind = "refused-ai-author"

	// unparkCommandFixed is `/fixed` (alias `/close`) on a parked issue: the
	// maintainer reports the thing the issue waited on was done, typically
	// out of band ("needs admin action outside the repo"), and the issue
	// closes as completed (hivecommons/dibs#459).
	unparkCommandFixed unparkCommandKind = "fixed"

	// unparkCommandNote is `/hive note <text>`: send the item back with a
	// note, the row action of that name (hivecommons/hive#27697). It is
	// parsed as `/hive decision <text>` (parseUnparkCommand), the way
	// `/hive wait-for-run` is, so it keeps the full decision behaviour on
	// issues and pull requests; the kind exists to name the verb.
	unparkCommandNote unparkCommandKind = "note"

	// unparkCommandClose is `/hive close [note]`: close the item, the row
	// action Close (hivecommons/hive#27697). On an issue it closes it as
	// completed exactly as `/fixed` does, clearing Hive's park labels; on a
	// pull request it closes the pull request.
	unparkCommandClose unparkCommandKind = "close"

	// unparkCommandHold is `/hive hold [note]`: put the item on hold, the
	// row action Hold (hivecommons/hive#27697) — Hive's own hold label goes
	// on and agents stay off the item until a person removes it. Nothing
	// else changes; the command the hive advertises as the owner's override
	// (issue_request_watcher.go) has this parser behind it.
	unparkCommandHold unparkCommandKind = "hold"
)

// fixedCommandTokens are the first-line spellings of unparkCommandFixed,
// matching src/scripts/issue-confirm-fixed.sh.
var fixedCommandTokens = []string{"/fixed", "/close"}

// unparkCommand is a parsed `/hive …` or `/fixed` comment.
type unparkCommand struct {
	Kind     unparkCommandKind
	Decision string
	// Verb is the model reply as the model declares it, for
	// unparkCommandModelReply only (hivecommons/hive#17620).
	Verb string
	// Text is the whole decision as the person wrote it: the rest of the
	// command line plus every line after it, trimmed. Decision stays the
	// first line so the reply's `Decision:` round-trip is unchanged; the PR
	// path hands Text to the author agent verbatim (hivecommons/hive#14679).
	Text string
	// treatedAsDecision is true when `/hive approve <instructions>` answered a
	// park that named no recommendation and was handled as `/hive decision`
	// (hivecommons/hive#23246).
	treatedAsDecision bool
}

// decisionApprovalWordPunct is the trailing punctuation an approving word
// may carry ("approve:", "lgtm!") and still read as that word.
const decisionApprovalWordPunct = ".:,;!"

// Approval reports whether the decision explicitly approves the head: the
// first word is `approve`, `approved` or `lgtm` (trailing punctuation
// ignored) and the rest is retained as the approval rationale. A bare `yes`
// approves too, but `yes, but …` is a conditional answer and stays an
// instruction for the fix lane (hivecommons/hive#14816).
func (c unparkCommand) Approval() bool {
	text := strings.TrimSpace(c.DecisionText())
	words := strings.Fields(text)
	if len(words) == 0 {
		return false
	}
	switch strings.ToLower(strings.TrimRight(words[0], decisionApprovalWordPunct)) {
	case "approve", "approved", "lgtm":
		return true
	case "yes":
		return len(words) == 1
	}
	return false
}

// noAgentWorkDecision matches a decision that says the issue needs no agent
// work: "no agent work", "not agent work" (hivecommons/hive#21746).
var noAgentWorkDecision = regexp.MustCompile(`(?i)\bnot?[\s-]+agent[\s-]+work\b`)

// NoAgentWork reports whether a `/hive decision` says there is no agent work:
// the dedicated form `/hive decision no-work <why>`, or a decision whose text
// says "no agent work". Such a decision is recorded but keeps the issue out of
// the contributor queue (hivecommons/hive#21746).
func (c unparkCommand) NoAgentWork() bool {
	if c.Kind != unparkCommandDecision {
		return false
	}
	text := strings.TrimSpace(c.DecisionText())
	if words := strings.Fields(text); len(words) > 0 {
		switch strings.ToLower(strings.TrimRight(words[0], ".:,;!")) {
		case "no-work", "nowork":
			return true
		}
	}
	return noAgentWorkDecision.MatchString(text)
}

// DecisionText is what the author agent should follow: the full comment
// body after the command when it has one, else the first-line decision.
func (c unparkCommand) DecisionText() string {
	if t := strings.TrimSpace(c.Text); t != "" {
		return t
	}
	return strings.TrimSpace(c.Decision)
}

// IssueUnparkEvent records one issue this sweep un-parked, for the audit log.
type IssueUnparkEvent struct {
	Repo       string
	Number     int
	Actor      string
	Decision   string
	CommentURL string
	ReleaseTag string
	ReleaseURL string
	// Command is the accepted command's kind ("approve", "decision", "done",
	// "fixed", "close", "note", "hold"), set by the sweep that read it off
	// the forge. A decision the dashboard made carries no command: it is
	// recorded as an operator action of its own. The adjudicator's track
	// record reads it to tell what the person's reply amounts to
	// (hivecommons/hive#28820).
	Command string
}

// IssueUnparkSweepOptions configures SweepIssueUnparkCommands.
type IssueUnparkSweepOptions struct {
	// PRApproveReply explains a `/hive approve` reply on a pull request using
	// the merge engine's policy: what the lane will do with it and why it
	// cannot use it (hivecommons/hive#13087). It must not merge or change
	// labels. nil leaves PRs to the 085 decision path alone.
	PRApproveReply func(context.Context, string, int, *gh.IssueComment) (string, error)
	// PRReplyOptions keeps the "Your move" section of the hive status
	// comment on PRs at 085 or 070 that wait on a person: the `/hive` replies
	// that answer them (pr_reply_options.go). false writes no section.
	PRReplyOptions bool
	// MaxActions caps the issues written to in one pass. Zero means
	// DefaultIssueUnparkSweepMaxActions.
	MaxActions int
	// Audit, when set, is called once per un-parked issue.
	Audit func(IssueUnparkEvent)
	// LabelDriven reports whether a watched repo opted in to label-driven
	// triage via project.repo_policies[].label_driven (hivecommons/hive#10537).
	// On such a repo the sweep posts no "What to reply" notice and never
	// removes a parking label; `/hive approve` and `/hive decision` get a
	// one-line reply pointing at the labels instead. nil means no repo opts in.
	LabelDriven func(repo string) bool
	// ReleaseOnApprove reports whether a repo opted in to the hub-owned
	// kind=release executor. nil keeps release owner steps manual.
	ReleaseOnApprove func(repo string) bool
	// ReleaseVersionSource returns an optional repository-relative text file
	// whose value must match the proposed release tag.
	ReleaseVersionSource func(repo string) string
	// LabelApproval resolves label-driven approval (hivecommons/hive#11313)
	// for a repo. It is consulted only for repos LabelDriven reports true,
	// so a repo that did not opt in never reaches it. nil falls back to the
	// resolver installed with SetLabelApprovalPolicy; with neither, the
	// label-driven sweep behaves exactly as before #11313.
	LabelApproval func(repo string) (LabelApprovalPolicy, bool)
	// LabelApprovalAudit, when set, is called once per acceptance acted on.
	LabelApprovalAudit func(IssueLabelApprovalEvent)
	// HumanChangeRequests receives `/hive decision <text>` left by a trusted
	// maintainer on a hive-authored PR parked at stage/085-needs-decision
	// or stage/070-fixing; the review planner turns instructions into a fix kick.
	// nil means the sweep answers the PR but cannot route the decision.
	HumanChangeRequests review.HumanChangeRequestStore
	// PRDecisionAsked returns the head of the newest review verdict on
	// repo#number (owner/repo) and when it was first recorded, when that
	// verdict asks a person to decide (decision_requested, or a
	// requires_human hold), read from the verdicts the stage engine and the
	// Decide card read. It admits a PR to `/hive decision` without the 085
	// or 070 label: the stage label can lag or name another wait (072 on a
	// conflict) while the hive still asks the question. Only a comment
	// posted since askedAt answers it. It must not call GitHub. nil admits
	// PRs by stage label only.
	PRDecisionAsked func(repo string, number int) (head string, askedAt time.Time, ok bool)
	// TrustedMerger is the automerge lane's merger trust test. A PR-side
	// `/hive decision` needs it on top of repo write access, the same bar
	// the self-authored lane sets for a human approval or changes_requested
	// review. nil (not configured) means no PR decision is acted on.
	TrustedMerger func(login string) bool
	// PRReroute answers a trusted maintainer's `/hive decision reroute
	// [@login]` on a PR parked for a decision (hivecommons/hive#23077): it
	// hands the PR's follow-up work to another online clanker, as the
	// dashboard row's Reroute does, and returns the reply to post. to is
	// "" for any online clanker. nil leaves the command to the ordinary
	// `/hive decision` path.
	PRReroute func(ctx context.Context, repo string, number int, actor, to string) string
	// PRAudit, when set, is called once per PR decision routed to the fix lane.
	PRAudit func(PullRequestDecisionEvent)
	// ClosedAudit, when set, is called once per parked issue a maintainer's
	// `/fixed` closed (hivecommons/dibs#459).
	ClosedAudit func(IssueUnparkEvent)
	// Now overrides the clock in tests.
	Now func() time.Time
	// WorkflowFor resolves the workflow model bound to a repository
	// (hivecommons/hive#17620, RFC phase 4). On a bound repository a parked
	// issue also answers `/hive <verb>` for each reply the model declares
	// for the issue's current state. nil, or nil for a repository, keeps
	// the built-in commands only.
	WorkflowFor func(owner, repo string) *workflowmodel.Profile
}

// PullRequestDecisionEvent records one `/hive decision` on a hive-authored
// PR the sweep routed to the fix lane (hivecommons/hive#13041).
type PullRequestDecisionEvent struct {
	Repo     string
	Number   int
	HeadSHA  string
	Actor    string
	Decision string
	// Mode is "changes_requested" (the decision carries an instruction)
	// or "approve" (an approval word followed by optional rationale).
	Mode       string
	CommentURL string
	// ToContributor is the owning contributor's login when the direction
	// was carried to their hive rather than the hive's own author agent (a
	// clanker-authored PR, hivecommons/hive#15159); "" for the hive's PRs.
	ToContributor string
	// AdoptedInPlace says the PR is a contributor's the hive adopted in
	// place and still owns (hiveOwnsAdoptedBranch): the hive's own fixer
	// takes the direction, not the contributor's hive.
	AdoptedInPlace bool
	// ParkLabelsLifted counts the park labels (needs-human, the 085 stage
	// label) the decision took off in the same write.
	ParkLabelsLifted int
}

// IssueLabelApprovalEvent records one acceptance the sweep acted on, for the
// audit log (hivecommons/hive#11313).
type IssueLabelApprovalEvent struct {
	Repo   string
	Number int
	// Label is the acceptance label and Actor who added it.
	Label string
	Actor string
	// TrustReason says why Actor counted (role, org membership, bot allowlist).
	TrustReason string
	// Removed lists the hive park labels the acceptance cleared.
	Removed []string
	// Released is true when no park label remains.
	Released bool
	// Pending is true when a person's park label withheld the approval.
	Pending bool
}

// IssueUnparkSweepResult reports what one pass did.
type IssueUnparkSweepResult struct {
	// Seen counts parked issues examined.
	Seen int
	// Skipped counts parked issues that carried no actionable command, plus
	// issues and PRs whose comment read or reply failed in this pass.
	Skipped int
	// Unparked lists the issues whose parking labels were cleared.
	Unparked []IssueUnparkEvent
	// Replies counts answers posted that did not un-park: `/hive help`, the
	// hint left when a maintainer approves in prose, and PR approval replies.
	Replies int
	// LabelApproved lists the acceptances acted on via a configured approval
	// label on label-driven repos (hivecommons/hive#11313).
	LabelApproved []IssueLabelApprovalEvent
	// PRDecisions lists the `/hive decision` comments on hive-authored PRs
	// routed to the fix lane (hivecommons/hive#13041).
	PRDecisions []PullRequestDecisionEvent
	// Closed lists the parked issues a maintainer's `/fixed` closed as
	// completed (hivecommons/dibs#459); Decision carries the note after the
	// command, if any.
	Closed []IssueUnparkEvent
	// Held lists the items a `/hive hold` comment put on hold; Decision is the
	// reason given with it.
	Held []IssueUnparkEvent
	// ModelReplies lists the bound workflow model's reply verbs answered on
	// items off the parked-issue path — PRs and issues that are not parked
	// (hivecommons/hive#18357). Parked issues report theirs in Unparked.
	ModelReplies []IssueUnparkEvent
}

func (r *IssueUnparkSweepResult) actions() int {
	return len(r.Unparked) + r.Replies + len(r.LabelApproved) + len(r.PRDecisions) + len(r.Closed) + len(r.ModelReplies)
}

// SweepIssueUnparkCommands lets a maintainer re-queue a parked issue with a
// one-line reply instead of editing labels (hivecommons/hive#9879).
//
// On every parked issue (`needs-human`, `stage/045-needs-decision`, the
// retired pre-045 `stage/085-needs-decision`, `needs-decision` /
// `needs-direction`, or `blocked`) the sweep keeps
// a "What to reply" comment listing the commands, because the
// maintainer should never have to remember what to type. When an eligible
// person replies:
//
//   - `/hive approve` — go with the issue's own recommendation;
//   - `/hive decision <text>` — go ahead, following <text>;
//   - `/hive note <text>` — send the issue back with a note: parsed as
//     `/hive decision <text>`, the row action "send back with a note"
//     (hivecommons/hive#27697);
//   - `/hive close [note]` — close the issue as completed and clear the
//     hive's park labels, as `/fixed` does (hivecommons/hive#27697);
//   - `/hive hold [note]` — put the issue on hold: the hive's own hold
//     label goes on and agents stay off it until a person removes that
//     label; parking labels are left exactly as they were
//     (hivecommons/hive#27697). On an issue that is not parked it is the
//     override the hive names when it takes an engineering decision itself.
//     A note that starts with a condition (`/hive hold until #N`) is a wait
//     the hive lifts itself: `blocked` with a marker goes on instead of the
//     hold label, and on a parked issue the park labels come off too
//     (issue_hold_until.go);
//   - `/hive done` — the owner did a step only they could do; the issue
//     goes back to the queue to be verified and closed;
//   - `/hive wait-for-run [why]` — on a self-closing workflow issue, parked
//     or not, leave it for its workflow's next run (hivecommons/hive#22381,
//     issue_unpark_wait_for_run.go);
//   - `/hive help` — repeat the commands, change nothing;
//   - `/fixed` (alias `/close`) — the thing the issue waited on is done:
//     close it as completed and clear the hive's park labels
//     (hivecommons/dibs#459). Many parked issues wait on an admin action
//     outside the repository, where there is no PR to merge.
//
// The parking labels are the built-in names plus any the operator configured
// in project.issue_filter.hard_suppress_labels, the same set the dashboard's
// "your turn" decision reads; needs_spec is never answered here.
//
// Eligibility is deliberately narrow and every failing case is ignored in
// silence, so nobody can probe it: the commenter must be a person other than
// this hive (isHumanAuthor), must hold write, maintain or admin on the repo
// (checked live), the command must be on the comment's first line outside any
// quote or fence, and the comment must be recent and unedited — an edit to an
// old comment is not a new instruction.
func (c *Client) SweepIssueUnparkCommands(ctx context.Context, opts IssueUnparkSweepOptions) (*IssueUnparkSweepResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	maxActions := opts.MaxActions
	if maxActions <= 0 {
		maxActions = DefaultIssueUnparkSweepMaxActions
	}
	result := &IssueUnparkSweepResult{}
	opts.Audit = auditWithUnparkedHook(opts.Audit)
	// The close paths report to ClosedAudit, not Audit, so it needs the same
	// chained hook: a `/fixed` or `/hive close` the sweep answered is that
	// person's decision, and the un-parked hook is what records it in the
	// adjudicator's track record (hivecommons/hive#28820) and ends the
	// parked task's completion cooldown, exactly as an un-park does.
	opts.ClosedAudit = auditWithUnparkedHook(opts.ClosedAudit)
	if opts.HumanChangeRequests != nil {
		c.ReconcileSelfDecisionChangeRequests(opts.HumanChangeRequests)
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	// Exact cutoff for every eligibility check; the comment lists built from
	// it round their since down to the hour so repeat passes stay cacheable
	// (cacheableSince).
	cutoff := now.Add(-unparkCommandScanWindow)
	// Comment and timeline reads of an item whose updated_at has not moved
	// since the last pass are reused (issue_unpark_read_cache.go).
	ctx = withUnparkReadScope(ctx, &c.unparkReads, now)

	// listErrs collects the repositories whose open-issue list failed; the
	// pass goes on without them and reports them all at the end.
	var listErrs []error
	for _, repo := range c.getRepos() {
		if result.actions() >= maxActions {
			break
		}
		owner, repoName := c.splitRepo(repo)
		if c.stageArchived.has(strings.ToLower(owner + "/" + repoName)) {
			continue
		}
		labelDriven := opts.LabelDriven != nil && opts.LabelDriven(repo)
		releasePolicy := unparkReleasePolicy{
			enabled: opts.ReleaseOnApprove != nil && opts.ReleaseOnApprove(repo),
		}
		if releasePolicy.enabled && opts.ReleaseVersionSource != nil {
			releasePolicy.versionSource = opts.ReleaseVersionSource(repo)
		}
		var profile *workflowmodel.Profile
		if opts.WorkflowFor != nil {
			profile = opts.WorkflowFor(owner, repoName)
		}
		var policy LabelApprovalPolicy
		labelApproval := false
		if labelDriven {
			policy, labelApproval = c.resolveLabelApproval(opts, repo)
		}
		issues, err := c.listOpenIssuesForTaskListSweep(ctx, owner, repoName)
		if err != nil && githubStatusError(err, http.StatusNotFound) {
			// A 404 on the repository's issue list means it was deleted,
			// renamed or is no longer readable by this hive: a configuration
			// matter, not a sweep defect, and it repeats every pass. Skip it
			// without failing the pass (hivecommons/hive#22706).
			if c.logger != nil {
				c.logger.Debug("unpark sweep: repository not found, skipping", "repo", repo, "error", err)
			}
			continue
		}
		if err != nil {
			// One repository whose list fails must not hold up label
			// approvals and replies in the repositories after it. A pacing
			// shed, a rate limit or a cancelled pass would fail the same
			// way for every later repository, so those end the pass.
			listErrs = append(listErrs, err)
			if unparkListingErrorEndsPass(ctx, err) {
				return result, errors.Join(listErrs...)
			}
			if c.logger != nil {
				c.logger.Warn("unpark sweep: listing open issues failed, continuing with the next repository", "repo", repo, "error", err)
			}
			continue
		}
		listed := make(map[int]bool, len(issues))
		for _, issue := range issues {
			if issue != nil {
				listed[issue.GetNumber()] = true
			}
		}
		c.unparkReads.prune(owner, repoName, listed)
		unparkedBefore := len(result.Unparked)
		// waitingPRs are the PRs this pass saw at 085 or 070; the rest of
		// the repo's PRs lose their "Your move" section after a full pass.
		waitingPRs, fullPass := map[int]bool{}, true
		for _, issue := range issues {
			if result.actions() >= maxActions {
				fullPass = false
				break
			}
			if issue == nil {
				continue
			}
			// `/hive ack` / `/hive snooze` only touch the attention ledger
			// (hivecommons/hive#16359); the item then continues through
			// the un-park paths below unchanged.
			// Items without an open episode cost no API call.
			n, err := c.replyAttentionCommands(ctx, owner+"/"+repoName, owner, repoName, issue, cutoff)
			result.Replies += n
			if n > 0 || err != nil {
				c.forgetUnparkRead(ctx, owner, repoName, issue.GetNumber())
			}
			if err != nil && c.logger != nil {
				c.logger.Warn("unpark sweep skipped attention commands", "repo", repo, "item", issue.GetNumber(), "error", err)
			}
			labels := issueLabelNames(issue.Labels)
			// The blocked sweep only visits blocked issues, so a
			// hive/waiting-on-pr left behind when something else took
			// `blocked` off comes off here (hivecommons/hive#23076).
			if !issue.IsPullRequest() && issueHasLabel(labels, WaitingOnPRLabel) && !hasBlockedLabel(labels) {
				c.dropWaitingOnPRLabel(ctx, repo, issue.GetNumber(), c.logger)
			}
			// A bound model's reply verbs follow the item's current model
			// state (hivecommons/hive#18357): on a PR or an issue that is not
			// parked, a `/hive <verb>` the state offers is answered here.
			// Parked issues keep the path below, which also clears their
			// park labels.
			if issue.IsPullRequest() || !hasIssueParkingLabel(labels) {
				acted, err := c.tryItemModelReply(ctx, repo, owner, repoName, issue, cutoff, profile, result)
				if err != nil {
					if c.logger != nil {
						c.logger.Warn("unpark sweep skipped workflow model reply", "repo", repo, "item", issue.GetNumber(), "error", err)
					}
					result.Skipped++
					continue
				}
				if acted {
					continue
				}
			}
			if issue.IsPullRequest() {
				// `/hive approve` on any PR gets an acknowledgement or an
				// explanation of why the lane cannot use it
				// (hivecommons/hive#13087). This reply never removes labels. A
				// command that lifts needs-human is left for
				// tryUnparkPullRequest below (hivecommons/hive#26954).
				if opts.PRApproveReply != nil && issue.GetComments() > 0 && !issue.GetUpdatedAt().Time.Before(cutoff) {
					acted, err := c.replyPRApproveCommand(ctx, repo, owner, repoName, issue, cutoff, opts)
					if acted || err != nil {
						c.forgetUnparkRead(ctx, owner, repoName, issue.GetNumber())
					}
					if err != nil {
						// One PR's failure must not stop un-parking for the rest of the pass.
						c.logUnparkSweepSkip("unpark sweep skipped PR approve reply", repo, "pr", issue.GetNumber(), err)
						result.Skipped++
						continue
					}
					if acted {
						result.Replies++
						continue
					}
				}
				// Otherwise PRs take one command only, `/hive decision`,
				// while at 085 or 070, or while the hive's review verdict
				// asks a person to decide whatever the stage label says
				// (prOpenDecisionQuestion), and never a notice. A decision
				// that carries a direction is read on any open PR whatever
				// the stage labels say (hivecommons/hive#29138): a
				// maintainer's `/hive note` is work to hand out, not a
				// comment to drop.
				atDecisionStage := labelPresent(labels, PRNeedsDecisionStageLabel) || labelPresent(labels, stagelabels.Fixing.Label())
				var asked prDecisionQuestion
				prCutoff := cutoff
				if !atDecisionStage {
					// The simple workflow's loop guard asks with needs-human
					// and a comment and writes no stage label. Its question
					// is answered as at 085: for the live head, by a comment
					// posted since the question.
					parkAskedAt, err := c.simpleParkAskedAt(ctx, owner, repoName, issue, labels, cutoff)
					if err != nil {
						c.logUnparkSweepSkip("unpark sweep skipped PR park question", repo, "pr", issue.GetNumber(), err)
						result.Skipped++
						continue
					}
					if !parkAskedAt.IsZero() {
						if parkAskedAt.After(prCutoff) {
							prCutoff = parkAskedAt
						}
					} else if asked = prOpenDecisionQuestion(opts, owner, repoName, issue.GetNumber()); asked.head == "" {
						// A maintainer's `/hive note <text>` on a PR the hive
						// is not asking about is work to hand out, not a
						// dropped comment (hivecommons/hive#29138): a decision
						// carrying a direction falls through to the decision
						// path below, which records it against the live head
						// and routes it by the normal rework and takeover
						// rules. Anything else — an approval with no question
						// to answer, or no command at all — keeps the one
						// reply saying the hive is not asking. Read only for a
						// PR commented on lately, as the approve reply above
						// is.
						routeDirection := false
						if issue.GetComments() > 0 && !issue.GetUpdatedAt().Time.Before(cutoff) {
							cm, cmd, found, findErr := c.newestUnansweredPRDecision(ctx, owner, repoName, issue, cutoff, opts)
							if findErr != nil {
								if c.logger != nil {
									c.logger.Warn("unpark sweep skipped PR decision reply", "repo", repo, "pr", issue.GetNumber(), "error", findErr)
								}
								result.Skipped++
								continue
							}
							if found && prDecisionModeFor(cmd) == prDecisionChangesRequested {
								routeDirection = true
							} else if found {
								replied, err := c.postPRDecisionNotAskedReply(ctx, owner, repoName, issue, cm, opts)
								if replied || err != nil {
									c.forgetUnparkRead(ctx, owner, repoName, issue.GetNumber())
								}
								if err != nil {
									if c.logger != nil {
										c.logger.Warn("unpark sweep skipped PR decision reply", "repo", repo, "pr", issue.GetNumber(), "error", err)
									}
									result.Skipped++
								} else if replied {
									result.Replies++
								}
								continue
							}
						}
						if !routeDirection {
							continue
						}
					}
				}
				result.Seen++
				if atDecisionStage {
					waitingPRs[issue.GetNumber()] = true
				}
				acted, err := c.tryUnparkPullRequest(ctx, repo, owner, repoName, issue, prCutoff, asked, opts, result)
				if acted || err != nil {
					c.forgetUnparkRead(ctx, owner, repoName, issue.GetNumber())
				}
				// After the command, so an approval it just read clears the
				// section in the same pass. Never counted as an action.
				if opts.PRReplyOptions && atDecisionStage {
					if err := c.syncPRReplyOptions(ctx, repo, owner, repoName, issue, labels); err != nil && c.logger != nil {
						c.logger.Warn("unpark sweep: PR reply options not updated", "repo", repo, "pr", issue.GetNumber(), "error", err)
					}
				}
				if err != nil {
					if c.logger != nil {
						c.logger.Warn("unpark sweep skipped pull request", "repo", repo, "pr", issue.GetNumber(), "error", err)
					}
					result.Skipped++
					continue
				}
				if !acted {
					result.Skipped++
				}
				continue
			}
			parked := c.hasParkingLabel(labels)
			// An issue that is not parked still answers `/hive
			// wait-for-run` on a self-closing workflow issue
			// (hivecommons/hive#22381) and `/hive decision` where the hive
			// lifted the park but left its notice (hivecommons/hive#23115);
			// a parked one takes both through tryUnparkIssue below.
			if !parked {
				acted, err := c.tryNotParkedIssueCommand(ctx, repo, owner, repoName, issue, cutoff, labelDriven, result, opts.Audit)
				if acted || err != nil {
					c.forgetUnparkRead(ctx, owner, repoName, issue.GetNumber())
				}
				if err != nil {
					c.logUnparkSweepSkip("unpark sweep skipped command on an issue that is not parked", repo, "issue", issue.GetNumber(), err)
					result.Skipped++
					continue
				}
				if acted {
					continue
				}
			}
			if !parked && !(labelApproval && hasLabelApprovalCandidate(labels, policy)) {
				continue
			}
			result.Seen++
			acted, err := c.tryUnparkIssue(ctx, repo, owner, repoName, issue, cutoff, labelDriven, unparkLabelApproval{policy: policy, enabled: labelApproval, audit: opts.LabelApprovalAudit}, releasePolicy, profile, result, opts.Audit, opts.ClosedAudit)
			if acted || err != nil {
				c.forgetUnparkRead(ctx, owner, repoName, issue.GetNumber())
			}
			if err != nil {
				if c.noteArchivedWrite(strings.ToLower(owner+"/"+repoName), err) {
					if c.logger != nil {
						c.logger.Info("unpark sweep: repository is archived and read-only, skipping it until restart", "repo", repo)
					}
					result.Skipped++
					break
				}
				if c.logger != nil {
					c.logger.Warn("unpark sweep skipped issue", "repo", repo, "issue", issue.GetNumber(), "error", err)
				}
				result.Skipped++
				continue
			}
			if !acted {
				result.Skipped++
			}
		}
		// Decision parks that deferred to one answered in this pass take
		// the same answer instead of asking the owner again
		// (hivecommons/hive#16699). Label-driven repos keep their labels.
		if !labelDriven && len(result.Unparked) > unparkedBefore {
			decided := map[int]IssueUnparkEvent{}
			for _, event := range result.Unparked[unparkedBefore:] {
				decided[event.Number] = event
			}
			c.inheritDeferredDecisions(ctx, repo, owner, repoName, issues, decided, maxActions, result, opts.Audit)
		}
		// Reminders, closure clean-up and the per-repo attention queue
		// (attention pilot, hivecommons/hive#16361, #16362) run after this
		// pass recorded its `/hive ack` and `/hive snooze` commands.
		if c.stageArchived.has(strings.ToLower(owner + "/" + repoName)) {
			continue
		}
		if fullPass && opts.PRReplyOptions {
			c.clearLeftPRReplyOptions(ctx, repo, waitingPRs)
		}
		if _, err := c.SweepAttentionQueue(ctx, owner+"/"+repoName); err != nil && c.logger != nil {
			c.logger.Warn("unpark sweep: attention queue pass incomplete", "repo", repo, "error", err)
		}
	}
	return result, errors.Join(listErrs...)
}

// unparkListingErrorEndsPass reports whether a failed open-issue list means
// every later repository's list would fail too: the pass was cancelled or
// ran out of time, the pacer shed the request, or GitHub refused it on a
// rate limit. Any other failure is the repository's own. go-github types a
// rate limit only for a 403, so a 429, and a 403 the pacer recognised as a
// rate limit (it marks the response with pacingLimitHeader), count too, as
// classifyAttributedPRBackfillErr does.
func unparkListingErrorEndsPass(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, ErrPacingShed) || strings.Contains(err.Error(), pacingErrPrefix) || isRateLimitErr(err) {
		return true
	}
	var ghErr *gh.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil &&
		(ghErr.Response.StatusCode == http.StatusTooManyRequests || ghErr.Response.Header.Get(pacingLimitHeader) != "") {
		return true
	}
	return false
}

// unparkSweepSkipTransient reports whether a sweep step's read failed for a
// transient transport reason — a timeout, cancellation, rate-limit refusal or
// 5xx — that the next sweep pass retries with nothing lost. The reply marker is
// written only after the read succeeds, so a skipped pass drops no reply and
// the step is not a hive defect (hivecommons/hive#21143). A permission (401,
// 403), not-found (404) or malformed-response error is not transient and stays
// reportable.
func unparkSweepSkipTransient(err error) bool {
	if err == nil {
		return false
	}
	// A shutdown cancellation is not a defect; the sweep simply stops.
	if errors.Is(err, context.Canceled) {
		return true
	}
	return isRetryableGitHubError(err)
}

// logUnparkSweepSkip logs one sweep step skipped by a failed GitHub read. A
// transient read is logged at Debug: the step is retried on the next pass, and
// a slow GitHub API otherwise filed one unclassified_error_repeated report per
// call site (hivecommons/hive#21143). Any other error stays a WARN that the
// repeated-error feed still sees.
func (c *Client) logUnparkSweepSkip(msg, repo, key string, number int, err error) {
	if c == nil || c.logger == nil {
		return
	}
	if unparkSweepSkipTransient(err) {
		c.logger.Debug(msg+" (transient; retrying next sweep)", "repo", repo, key, number, "error", err)
		return
	}
	c.logger.Warn(msg, "repo", repo, key, number, "error", err)
}

// resolveLabelApproval picks the label-approval resolver: the sweep option
// first, then the client-wide one. Only called for label-driven repos.
func (c *Client) resolveLabelApproval(opts IssueUnparkSweepOptions, repo string) (LabelApprovalPolicy, bool) {
	if opts.LabelApproval != nil {
		p, ok := opts.LabelApproval(repo)
		if !ok || !p.Enabled() {
			return LabelApprovalPolicy{}, false
		}
		return p, true
	}
	return c.labelApprovalPolicyFor(repo)
}

// hasLabelApprovalCandidate reports whether an unparked issue still has
// something for the label path to do: an acceptance label without the
// approval label (R3: approval is given whether or not the issue is parked).
func hasLabelApprovalCandidate(labels []string, policy LabelApprovalPolicy) bool {
	if labelPresent(labels, HumanAckLabel) {
		return false
	}
	for _, l := range labels {
		if policy.hasLabel(l) {
			return true
		}
	}
	return false
}

// unparkLabelApproval carries the per-repo label-approval settings into
// tryUnparkIssue. enabled is false for every repo that did not opt in.
type unparkLabelApproval struct {
	policy  LabelApprovalPolicy
	enabled bool
	audit   func(IssueLabelApprovalEvent)
}

// issueOwnerStepProposed reports whether the hive ever parked the issue on an
// owner step: a hive-authored body marker or a hive comment marker. Any such
// issue keeps its cache entry current, so a typed release proposed in a
// comment and later superseded by a manual step (releaseStep == nil, no body
// marker) clears the stale "Release <tag>" the dashboard would otherwise
// keep offering until restart.
func (c *Client) issueOwnerStepProposed(issue *gh.Issue, comments []*gh.IssueComment) bool {
	if c.isHiveAccount(issue.GetUser()) && hasOwnerStepMarker(issue.GetBody()) {
		return true
	}
	for _, cm := range comments {
		if cm != nil && c.isHiveAccount(cm.GetUser()) && hasOwnerStepMarker(cm.GetBody()) {
			return true
		}
	}
	return false
}

// unparkTextsProposeOwnerStep reports whether the issue body or any comment
// carries an owner-step marker, whoever authored it: `/hive approve` there
// accepts the proposed step and keeps its legacy meaning (the menu credits
// the marker only on hive-authored text; this check only decides whether
// approve still needs a recommendation).
func unparkTextsProposeOwnerStep(issue *gh.Issue, comments []*gh.IssueComment) bool {
	if hasOwnerStepMarker(issue.GetBody()) {
		return true
	}
	for _, cm := range comments {
		if cm != nil && hasOwnerStepMarker(cm.GetBody()) {
			return true
		}
	}
	return false
}

// tryUnparkIssue handles one parked issue: keep its "What to reply" comment
// current, then answer the newest eligible command on it. On a label-driven
// repo there is no notice; without label approval configured there is no
// label change either: commands get a pointer to the labels and prose assent
// gets no hint. With label approval (hivecommons/hive#11313) a trusted
// acceptance label is acted on first, and `/hive approve` / `/hive decision`
// remove only the park labels the hive added itself.
func (c *Client) tryUnparkIssue(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, labelDriven bool, la unparkLabelApproval, releasePolicy unparkReleasePolicy, profile *workflowmodel.Profile, result *IssueUnparkSweepResult, audit, closedAudit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	comments, err := c.unparkComments(ctx, owner, repo, issue, time.Time{})
	if err != nil {
		return false, err
	}
	menu := c.unparkMenuFor(issue.GetBody(), issue.GetUser(), comments)
	// The recommended option may name a PR that has since closed
	// (hivecommons/hive#26502): the notice and `/hive help` say so, so an
	// approve does not follow a direction that is already gone.
	menu.closedPRNote = c.unparkClosedPRNote(ctx, owner, repo, menu)
	if menu.releaseStep != nil || c.issueOwnerStepProposed(issue, comments) {
		c.rememberIssueOwnerStep(displayRepo, number, menu.releaseStep)
	}
	// A held issue (hivecommons/hive#16591) has nothing open to decide: no
	// "What to reply" notice and no prose hint, but every command it does
	// get is still answered.
	held := isHeldAfterDecision(issueLabelNames(issue.Labels))
	if !labelDriven && !held {
		// A wait on an open PR clears itself (hivecommons/hive#23073): no
		// maintainer menu, and an earlier one says no action is needed.
		if prRepo, pr, ok := c.selfClearingPRWait(ctx, issue, comments, menu); ok {
			if err := c.settleSelfClearingWaitNotice(ctx, owner, repo, issue, comments, selfClearingWaitNotice(owner+"/"+repo, prRepo, pr)); err != nil {
				return false, err
			}
		} else if err := c.ensureUnparkNoticeComment(ctx, owner, repo, issue, menu, comments, releasePolicy.enabled); err != nil {
			return false, err
		}
	}

	answered := c.answeredUnparkCommentIDs(comments)
	// `/hive hold` is the row action Hold (hivecommons/hive#27697). It goes
	// on before anything below can release the issue to agents; the other
	// commands are answered on the next pass.
	if acted, err := c.answerPendingHold(ctx, displayRepo, owner, repo, issue, comments, answered, cutoff, labelDriven && la.enabled, !labelDriven, result); acted || err != nil {
		return acted, err
	}

	if la.enabled {
		acted, err := c.tryLabelApproval(ctx, displayRepo, owner, repo, issue, comments, la, result)
		if err != nil || acted {
			return acted, err
		}
	}
	if !c.hasParkingLabel(issueLabelNames(issue.Labels)) {
		return false, nil
	}

	verbs := issueModelReplyVerbs(profile, issue)
	// A person's comment after the hive's not-agent-work verdict puts the
	// issue back in the queue (hivecommons/hive#18675).
	if !labelDriven {
		if acted, err := c.tryRequeueNotAgentWork(ctx, displayRepo, owner, repo, issue, comments, answered, verbs, result, audit); err != nil || acted {
			return acted, err
		}
	}
	candidate, command, err := c.eligibleUnparkCommand(ctx, owner, repo, comments, answered, cutoff, labelDriven && la.enabled, verbs, true)
	if err != nil {
		return false, err
	}
	if candidate == nil {
		return false, nil
	}
	actor := safeGetLogin(candidate.GetUser())

	if command.Kind == unparkCommandRefusedAIAuthor {
		return c.refuseUnparkAIAuthor(ctx, displayRepo, owner, repo, number, candidate, result)
	}

	if command.Kind == unparkCommandFixed {
		return c.closeParkedIssueByCommand(ctx, displayRepo, owner, repo, issue, candidate, command, labelDriven, result, closedAudit)
	}

	// `/hive close` is the row action Close (hivecommons/hive#27697): on an
	// issue it is the `/fixed` close with its own wording, so it is handled
	// here, before the label-driven branch — closing is not a triage-label
	// action.
	if command.Kind == unparkCommandClose {
		return c.closeParkedIssueByCommand(ctx, displayRepo, owner, repo, issue, candidate, command, labelDriven, result, closedAudit)
	}

	// `/hive approve` records what the menu says it accepts; when the park
	// names no recommendation and no options, trailing instructions on
	// `/hive approve <instructions>` are handled as `/hive decision`
	// (hivecommons/hive#23246), while bare `/hive approve` is refused. A
	// typed release proposal and the label-driven pointer reply (no label
	// approval) answer it themselves. Approve needs no recommendation on a
	// `blocked` park, where it means "the blocker is cleared"
	// (hivecommons/hive#12376), or on an owner step, where it accepts the
	// step the hive proposed. An owner step an accepted `/hive approve`
	// already answered, parked again, is not answered by a second approve:
	// it would un-park the issue only for the agent to park it once more.
	if command.Kind == unparkCommandApprove && !(releasePolicy.enabled && menu.releaseStep != nil) && (!labelDriven || la.enabled) &&
		menu.ownerStep && menu.approveAnswered {
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), unparkApproveAnsweredReply); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	}
	if command.Kind == unparkCommandApprove && !(releasePolicy.enabled && menu.releaseStep != nil) && (!labelDriven || la.enabled) &&
		!menu.ownerStep && menu.releaseStep == nil && !unparkTextsProposeOwnerStep(issue, comments) && !labelPresent(issueLabelNames(issue.Labels), issueBlockedLabel) {
		decision, ok := menu.approveDecision()
		if !ok {
			if command.hasApproveInstructions() {
				command.Kind = unparkCommandDecision
				command.treatedAsDecision = true
			} else {
				if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), unparkApproveNothingReply); err != nil {
					return false, err
				}
				result.Replies++
				return true, nil
			}
		} else {
			command.Decision = decision
		}
	}

	// A close request is refused before anything below can read it as
	// direction, on a label-driven repo too. This runs after the approve
	// handling so `/hive approve <instructions>` that asks for a close is
	// refused as one (hivecommons/hive#23246).
	if command.RequestsIssueClose() {
		return c.refuseUnparkCloseDecision(ctx, owner, repo, number, candidate, result)
	}

	if labelDriven {
		parking := c.parkingLabelsPresent(issueLabelNames(issue.Labels))
		body := renderUnparkLabelDrivenReply(parking)
		switch command.Kind {
		case unparkCommandNone:
			return false, nil
		case unparkCommandHelp:
			body = renderUnparkLabelDrivenReply(parking) + "\n\n" + maintainerCommandReference()
		case unparkCommandApprove, unparkCommandDecision, unparkCommandDone:
			if la.enabled {
				if isWorkflowApplyApproval(command) {
					if err := c.dispatchApprovedWorkflowDiff(ctx, owner, repo, issue, comments, candidate, actor); err != nil {
						return false, err
					}
				}
				return c.unparkLabelDrivenCommand(ctx, displayRepo, owner, repo, issue, candidate, command, menu, result, audit)
			}
		}
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), body); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	}

	switch command.Kind {
	case unparkCommandHelp:
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkHelpForPolicy(menu, releasePolicy.enabled)); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	case unparkCommandNone:
		// Prose assent, no command. Say what to type; do not act on it.
		if held {
			return false, nil
		}
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), unparkProseHintReply); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	}

	if releasePolicy.enabled && command.Kind == unparkCommandApprove && menu.releaseStep != nil {
		return c.approveIssueRelease(ctx, displayRepo, owner, repo, issue, candidate, actor, menu.releaseStep, releasePolicy, result, audit)
	}

	labels := issueLabelNames(issue.Labels)
	if command.Kind == unparkCommandModelReply {
		eff, ok := profile.ReplyForNumber(stagelabels.Current(labels).Number(), command.Verb)
		if !ok {
			return false, nil
		}
		event, err := c.applyIssueModelReply(ctx, owner, repo, number, labels, actor, eff, command.DecisionText(), candidate.GetID(), "")
		if err != nil {
			return false, err
		}
		event.Repo, event.CommentURL = displayRepo, candidate.GetHTMLURL()
		result.Unparked = append(result.Unparked, event)
		if audit != nil {
			audit(event)
		}
		return true, nil
	}
	if handled, acted, err := c.answerDecisionVerb(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit); handled {
		return acted, err
	}
	// An approved workflow diff goes to the applier before the park labels
	// come off, so a failed read retries the whole approval next pass
	// (hivecommons/hive#22018).
	if isWorkflowApplyApproval(command) {
		if err := c.dispatchApprovedWorkflowDiff(ctx, owner, repo, issue, comments, candidate, actor); err != nil {
			return false, err
		}
	}
	needsHuman := unparkNeedsHumanOutcome{}
	hasNeedsHuman := c.hasNeedsHumanLabel(labels)
	if hasNeedsHuman {
		needsHuman = c.needsHumanOutcome(ctx, owner, repo, number, nil)
	}
	removed, err := c.clearIssueParkingLabels(ctx, owner, repo, number, labels, actor, needsHuman.lift)
	if err != nil {
		return false, err
	}
	decision := unparkCommandDecisionTextFor(command, menu)
	reply := renderUnparkAcceptedReplyFiltered(actor, decision, removed, hasNeedsHuman, needsHuman, c.unparkIssueFilterNote(labels, removed))
	if command.treatedAsDecision {
		reply += "\n\n" + unparkApproveAsDecisionNote
	}
	if err := c.postIssueDecisionReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
		return false, err
	}
	if menu.releaseStep != nil {
		c.rememberIssueOwnerStep(displayRepo, number, nil)
	}
	event := IssueUnparkEvent{
		Repo:       displayRepo,
		Number:     number,
		Actor:      actor,
		Decision:   decision,
		CommentURL: candidate.GetHTMLURL(),
		Command:    string(command.Kind),
	}
	result.Unparked = append(result.Unparked, event)
	if audit != nil {
		audit(event)
	}
	if c.logger != nil {
		c.logger.Info("issue un-parked by maintainer reply",
			"repo", displayRepo, "issue", number, "actor", actor, "decision", decision)
	}
	return true, nil
}

// tryLabelApproval acts on a trusted acceptance label (hivecommons/hive#11313):
// it adds the approval label, removes the park labels the hive itself added
// before the acceptance, and on a parked issue posts one comment saying what
// changed and what still blocks. Each acceptance is acted on once: the hive's
// own `approved-direction` addition after the acceptance, or its own marker
// comment, is the record. It returns true when it wrote anything.
func (c *Client) tryLabelApproval(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, comments []*gh.IssueComment, la unparkLabelApproval, result *IssueUnparkSweepResult) (bool, error) {
	number := issue.GetNumber()
	labels := issueLabelNames(issue.Labels)
	f, err := c.evaluateLabelApprovalFrom(ctx, owner, repo, issue, la.policy, func() ([]issueLabelEvent, error) {
		return c.unparkLabelEvents(ctx, owner, repo, issue)
	})
	if err != nil {
		return false, err
	}
	if !f.Accepted {
		return false, nil
	}
	parked := c.hasParkingLabel(labels)
	if f.Acted || c.labelApprovalAlreadyCommented(comments, f.AcceptanceID) {
		return false, nil
	}
	event := IssueLabelApprovalEvent{Repo: displayRepo, Number: number, Label: f.Label, Actor: f.Actor, TrustReason: f.TrustReason}
	if f.Blocked() {
		// A person's park label keeps the issue out of the queue: no approval,
		// one comment, and nothing more until that label is gone (R13). The
		// pending comment has its own marker, so the acceptance completes on
		// the first pass after the label goes.
		if c.labelApprovalPendingCommented(comments, f.AcceptanceID) {
			return false, nil
		}
		if err := c.postLabelApprovalReply(ctx, owner, repo, number, labelApprovalPendingMarker(f.AcceptanceID), renderLabelApprovalPendingReply(f)); err != nil {
			return false, err
		}
		event.Pending = true
		c.recordLabelApproval(event, la, result)
		return true, nil
	}
	if !parked && labelPresent(labels, HumanAckLabel) {
		return false, nil
	}
	for _, label := range f.removableParkLabels() {
		if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
			return false, err
		}
		event.Removed = append(event.Removed, label)
	}
	if !labelPresent(labels, HumanAckLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil {
			return false, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	}
	event.Released = f.Released()
	if parked {
		// R8: approval alone, on an issue that was not parked, gets no comment.
		if err := c.postLabelApprovalReply(ctx, owner, repo, number, labelApprovalMarker(f.AcceptanceID), renderLabelApprovalReply(f, event.Removed)); err != nil {
			return false, err
		}
	}
	c.recordLabelApproval(event, la, result)
	if c.logger != nil {
		c.logger.Info("issue approved by label", "repo", displayRepo, "issue", number, "label", f.Label, "actor", f.Actor, "trust", f.TrustReason, "removed", strings.Join(event.Removed, ","), "released", event.Released)
	}
	return true, nil
}

func (c *Client) recordLabelApproval(event IssueLabelApprovalEvent, la unparkLabelApproval, result *IssueUnparkSweepResult) {
	result.LabelApproved = append(result.LabelApproved, event)
	if la.audit != nil {
		la.audit(event)
	}
}

func (c *Client) postLabelApprovalReply(ctx context.Context, owner, repo string, number int, marker, body string) error {
	marked := marker + "\n" + body
	created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(marked)})
	if err != nil {
		return fmt.Errorf("replying to label approval on %s/%s#%d: %w", owner, repo, number, err)
	}
	c.learnSelfLogin(created)
	return nil
}

// unparkLabelDrivenCommand answers `/hive approve` / `/hive decision` on a
// label-driven repo with label approval configured (R5): it removes only the
// park labels the hive itself added, adds the approval label unless an
// external needs-human remains, and says which labels it left alone and who
// added them.
func (c *Client) unparkLabelDrivenCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, menu unparkMenu, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	labels := issueLabelNames(issue.Labels)
	events, err := c.listIssueLabelEvents(ctx, owner, repo, number)
	if err != nil {
		return false, err
	}
	var removed []string
	var kept []string
	var stageLabels []string
	acknowledge := true
	for _, label := range labels {
		if !c.isParkingLabel(label) {
			continue
		}
		ev, ok := lastLabeledEvent(events, label)
		if c.hasNeedsHumanLabel([]string{label}) {
			// A label-driven repo's lifecycle bot owns `needs-human`
			// (hivecommons/hive#10537 R5): only the hive's own lifts here.
			outcome := c.needsHumanOutcome(ctx, owner, repo, number, events)
			if outcome.lift && outcome.applier == stageengine.NeedsHumanApplierHive {
				if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
					return false, err
				}
				removed = append(removed, label)
				continue
			}
			// A retained lifecycle park still needs a person. Adding an ack
			// would contradict it and the stage engine would clear the ack.
			acknowledge = false
			note := fmt.Sprintf("`%s`", label)
			if ok {
				note = labelAttribution{Label: label, Actor: safeGetLogin(ev.Actor)}.String()
			}
			kept = append(kept, note)
			continue
		}
		if !ok || !c.isHiveAccount(ev.Actor) {
			kept = append(kept, labelAttribution{Label: label, Actor: safeGetLogin(ev.Actor)}.String())
			continue
		}
		if stagelabels.IsStageLabel(label) {
			// The stage park label is the stage engine's to lift (below).
			stageLabels = append(stageLabels, label)
			continue
		}
		if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
			return false, err
		}
		removed = append(removed, label)
	}
	for _, label := range c.unparkDoneVerdictLabels() {
		if !labelPresent(labels, label) {
			continue
		}
		if ev, ok := lastLabeledEvent(events, label); !ok || !c.isHiveAccount(ev.Actor) {
			kept = append(kept, labelAttribution{Label: label, Actor: safeGetLogin(ev.Actor)}.String())
			continue
		}
		if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
			return false, err
		}
		removed = append(removed, label)
	}
	if labelPresent(removed, LikelyDoneLabel) {
		if err := c.recordVerifiedOpen(ctx, owner, repo, number, labels); err != nil {
			return false, err
		}
	}
	// The engine re-derives the stage from the labels left behind, so a kept
	// park label (a person's or a lifecycle bot's `needs-human`) re-parks the
	// issue at the same stage (hivecommons/hive#12715).
	stayingStage := unparkStageThatStays(displayRepo, number, labels, removed, stageLabels, acknowledge, c.issueAuthorTrusted(issue))
	if acknowledge && !labelPresent(labels, HumanAckLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil {
			return false, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	}
	actor := safeGetLogin(candidate.GetUser())
	// Only a stage label the issue no longer carries once the engine has
	// run is reported as removed (projectbluefin/website#926).
	var lifting []string
	for _, label := range stageLabels {
		if !strings.EqualFold(label, stayingStage) {
			lifting = append(lifting, label)
		}
	}
	gone, lingering, err := c.submitUnparkAndVerify(ctx, c.IssueStageRef(owner+"/"+repo, number), actor, lifting)
	if err != nil {
		return false, err
	}
	removed = append(removed, gone...)
	decision := unparkCommandDecisionTextFor(command, menu)
	reply := renderUnparkLabelDrivenAcceptedReply(actor, decision, removed, kept, stayingStage, lingering, acknowledge)
	if note := c.unparkIssueFilterNote(labels, removed); note != "" {
		reply += "\n\n" + note
	}
	if command.treatedAsDecision {
		reply += "\n\n" + unparkApproveAsDecisionNote
	}
	if err := c.postIssueDecisionReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
		return false, err
	}
	event := IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: decision, CommentURL: candidate.GetHTMLURL(), Command: string(command.Kind)}
	result.Unparked = append(result.Unparked, event)
	if audit != nil {
		audit(event)
	}
	return true, nil
}

// unparkStageThatStays returns the stage label among stageLabels that the
// issue still derives once the un-park has removed removed and, when
// acknowledge is set, applied approved-direction, or "" when the park
// lifts. The ack is only counted when it is really applied: a kept
// `needs-human` withholds it, and the engine reads a plain `needs-human`
// as a 045 park but a `needs-human` beside the ack as held human work
// (hivecommons/hive#16579), so seeding the ack unconditionally would
// misreport a kept park as lifted. authorTrusted is issueAuthorTrusted for
// the issue, so the prediction derives 010/015 as the sweep will
// (hivecommons/hive#13298).
func unparkStageThatStays(displayRepo string, number int, labels, removed, stageLabels []string, acknowledge, authorTrusted bool) string {
	if len(stageLabels) == 0 {
		return ""
	}
	var after []string
	if acknowledge {
		after = append(after, HumanAckLabel)
	}
	for _, label := range labels {
		if !labelPresent(removed, label) && !labelPresent(stageLabels, label) {
			after = append(after, label)
		}
	}
	stage, _, _ := IssueStageFor(IssueStageInput{Repo: displayRepo, Number: number, Labels: after, AuthorTrusted: authorTrusted}, nil)
	if stage == stagelabels.None {
		return ""
	}
	for _, label := range stageLabels {
		if strings.EqualFold(label, stage.Label()) {
			return label
		}
	}
	return ""
}

func renderUnparkLabelDrivenAcceptedReply(actor, decision string, removed, kept []string, stayingStage string, lingering []string, acknowledge bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n"+unparkLabelDrivenAcceptedReplyLead+"%s. Decision: %s\n\n", unparkAcceptedMarker, actor, decision)
	if acknowledge {
		fmt.Fprintf(&b, "`%s` is applied", HumanAckLabel)
	} else {
		fmt.Fprintf(&b, "`%s` is not applied while `needs-human` remains", HumanAckLabel)
	}
	if len(removed) > 0 {
		fmt.Fprintf(&b, " and Hive's own %s removed", quoteLabels(removed))
	}
	b.WriteString(".")
	if len(kept) > 0 {
		fmt.Fprintf(&b, " Left in place: %s.", strings.Join(kept, ", "))
	}
	if stayingStage != "" {
		if strings.EqualFold(stayingStage, stagelabels.Excluded.Label()) {
			// 005 is derived bookkeeping, not the park: the issue is out of
			// the pipeline because of what its stage reason names (a hold, a
			// blocker, the issue filter, a standing-meta rule), and deleting
			// the stage would not admit it — the next sweep re-derives it.
			fmt.Fprintf(&b, " `%s` stays: the issue is outside the pipeline for now, and its stage reason names why (a hold, a blocker, the issue filter or a standing meta issue). Removing this stage would not admit it - Hive derives it again on the next sweep - so lift what the reason names instead.", stayingStage)
		} else {
			fmt.Fprintf(&b, " `%s` stays: a label left on the issue still parks it for a person, so agents will not pick it up until that label is removed.", stayingStage)
		}
	}
	if len(lingering) > 0 {
		fmt.Fprintf(&b, " %s is still on the issue: Hive's stage writer did not take it off, so the issue still reads as parked until it is removed.", quoteLabelsProse(lingering))
	}
	b.WriteString(" Any `hold` label is left exactly as it was.")
	return b.String()
}

// unparkStageSubmitAttempts bounds how many times an un-park submits its
// Unparked fact while a stage park label is still on the issue. The fact is
// idempotent and every attempt re-reads the item, so a retry plans against the
// labels GitHub has now. One attempt is not enough: a failed DeleteLabel does
// not stop the stage add (stagelabels.applyPlan), so a single transient
// failure leaves stage/045 beside the stage the engine just derived, every
// later label-derived sweep reads 045 as the park and removes the other
// stage, and the decision surface reports a park it cannot lift
// (hivecommons/hive#22827, seen on hivecommons/crux#180).
const unparkStageSubmitAttempts = 3

// submitUnparkAndVerify submits the Unparked fact and reports which of
// stageLabels came off the issue. A submission that failed while one of them
// lingers is retried (bounded by unparkStageSubmitAttempts): that is the torn
// write the retry exists for. A submission that succeeded and still left the
// label is the derived stage the issue legitimately keeps (a held park), so
// resubmitting it would only repeat the same no-op write. The last attempt's
// error is returned, so a retry that converged clears an earlier failure.
func (c *Client) submitUnparkAndVerify(ctx context.Context, ref stageengine.Ref, actor string, stageLabels []string) (gone, still []string, err error) {
	pending := stageLabels
	for attempt := 0; attempt < unparkStageSubmitAttempts; attempt++ {
		err = c.StageFacts().Unparked(ctx, ref, actor)
		var goneNow []string
		goneNow, still = c.unparkStageLabelsLifted(ctx, ref.Owner, ref.Repo, ref.Number, pending)
		gone = append(gone, goneNow...)
		if len(still) == 0 || err == nil {
			return gone, still, err
		}
		pending = still
	}
	return gone, still, err
}

// unparkStageLabelsLifted re-reads the issue once the stage engine has run
// on an un-park and splits stageLabels, the stage park labels the issue
// wore, into the ones that came off (gone) and the ones still on it
// (still). A failed read reports neither, so no reply claims anything
// about them.
func (c *Client) unparkStageLabelsLifted(ctx context.Context, owner, repo string, number int, stageLabels []string) (gone, still []string) {
	if len(stageLabels) == 0 {
		return nil, nil
	}
	issue, _, err := c.client.Issues.Get(ctx, owner, repo, number)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("un-park: could not re-read the issue's stage labels", "repo", owner+"/"+repo, "issue", number, "error", err)
		}
		return nil, nil
	}
	now := extractLabels(issue.Labels)
	for _, label := range stageLabels {
		if labelPresent(now, label) {
			still = append(still, label)
		} else {
			gone = append(gone, label)
		}
	}
	return gone, still
}

// removeIssueLabel removes one label; a label that has already gone is not an
// error.
func (c *Client) removeIssueLabel(ctx context.Context, owner, repo string, number int, label string) error {
	if _, err := c.client.Issues.RemoveLabelForIssue(ctx, owner, repo, number, url.PathEscape(label)); err != nil {
		if githubStatusError(err, http.StatusNotFound) {
			return nil
		}
		return fmt.Errorf("removing %s from %s/%s#%d: %w", label, owner, repo, number, err)
	}
	// A person's answer lifts the park; the stuck record goes with it.
	c.liftStuckWith(ctx, owner+"/"+repo, number, label)
	return nil
}

func isIssueParkingLabel(label string) bool {
	for _, parking := range issueParkingLabels {
		if strings.EqualFold(strings.TrimSpace(label), parking) {
			return true
		}
	}
	return false
}

// isUnparkKeptLabel reports whether a park label is decided by
// stageengine.DecisionLiftsNeedsHuman rather than always removed:
// `needs-human` is, every other park label is removable outright.
func isUnparkKeptLabel(label string) bool {
	return isIssueParkingLabel(label) && !isUnparkRemovableLabel(label)
}

// unparkNeedsHumanOutcome is what an un-park decided about `needs-human`:
// whether to lift it, who applied it, and the login the reply attributes it
// to when it stays.
type unparkNeedsHumanOutcome struct {
	lift    bool
	applier stageengine.NeedsHumanApplier
	actor   string
}

// needsHumanOutcome classifies who put `needs-human` on the issue — the
// reply attributes the cleared label — and applies
// stageengine.DecisionLiftsNeedsHuman. events, when nil, is read from the
// issue's timeline; a timeline that cannot be read is logged and classified
// unknown.
func (c *Client) needsHumanOutcome(ctx context.Context, owner, repo string, number int, events []issueLabelEvent) unparkNeedsHumanOutcome {
	if events == nil {
		var err error
		if events, err = c.listIssueLabelEvents(ctx, owner, repo, number); err != nil {
			if c.logger != nil {
				c.logger.Warn("unpark: needs-human attribution unavailable", "repo", owner+"/"+repo, "issue", number, "error", err)
			}
			events = nil
		}
	}
	out := unparkNeedsHumanOutcome{applier: stageengine.NeedsHumanApplierUnknown}
	ev, ok := lastLabeledEvent(events, issueNeedsHumanLabel)
	if !ok {
		// The operator may have renamed the needs_human bucket
		// (issue_park_labels.go); the newest add of any such label counts.
		for i := len(events) - 1; i >= 0 && !ok; i-- {
			if events[i].Event == "labeled" && c.hasNeedsHumanLabel([]string{events[i].Label}) {
				ev, ok = events[i], true
			}
		}
	}
	if ok {
		out.actor = safeGetLogin(ev.Actor)
		if c.isHiveAccount(ev.Actor) {
			out.applier = stageengine.NeedsHumanApplierHive
		} else if out.actor != "" {
			out.applier = stageengine.NeedsHumanApplierPerson
		}
	}
	out.lift = stageengine.DecisionLiftsNeedsHuman(out.applier)
	return out
}

func isUnparkRemovableLabel(label string) bool {
	for _, removable := range unparkRemovableLabels {
		if strings.EqualFold(strings.TrimSpace(label), removable) {
			return true
		}
	}
	return false
}

// hasIssueParkingLabel reports whether the issue is parked on a person.
func hasIssueParkingLabel(labels []string) bool {
	if hasIssueNeedsHumanLabel(labels) {
		return true
	}
	for _, label := range labels {
		if isIssueParkingLabel(label) {
			return true
		}
	}
	return false
}

// IsAcceptedDecisionReply reports whether body is the hive's reply recording
// a person's decision on an item it un-parked.
func IsAcceptedDecisionReply(body string) bool {
	return strings.Contains(body, unparkAcceptedMarker)
}

// IsOwnAcceptedDecisionReply is IsAcceptedDecisionReply for a comment one of
// the hive's own accounts wrote: a marker pasted by anybody else is not one.
func (c *Client) IsOwnAcceptedDecisionReply(cm *gh.IssueComment) bool {
	return IsAcceptedDecisionReply(cm.GetBody()) && c.markerAuthorTrusted(cm.GetUser())
}

// IssueHasParkingLabel is hasIssueParkingLabel for the dashboard's decision
// paths.
func IssueHasParkingLabel(labels []string) bool { return hasIssueParkingLabel(labels) }

// clearIssueParkingLabels removes the removable (non-stage) parking labels
// the issue actually carries, under the built-in or the configured
// hard_suppress_labels names — and `needs-human` (built-in or the configured
// needs_human bucket) when liftNeedsHuman says the maintainer's command
// answers it (stageengine.DecisionLiftsNeedsHuman, hivecommons/hive#13075,
// hivecommons/docs#419) — adds the approval label, so the resulting PR is
// not held for #5117 and the issue ranks as an agreed direction, and tells
// the stage engine the park lifted (an Unparked fact by actor): the engine
// re-reads the issue, takes the stage/045 park label off and re-derives the
// stage. A kept `needs-human` would leave the issue hard-suppressed and at
// stage/045 after the decision is recorded. A label that has already gone
// is not an error. It returns the labels that came off, spelled as the
// issue carried them — its own removals, then the stage park labels a
// re-read after the engine ran no longer finds — so the reply can name
// exactly what changed.
func (c *Client) clearIssueParkingLabels(ctx context.Context, owner, repo string, number int, labels []string, actor string, liftNeedsHuman bool) ([]string, error) {
	return c.clearParkingLabels(ctx, owner, repo, number, labels, actor, liftNeedsHuman, true)
}

// clearParkingLabels is clearIssueParkingLabels with the approval label left to
// the caller: a hold ends the hive's question but gives no direction
// (holdIssueUntil).
func (c *Client) clearParkingLabels(ctx context.Context, owner, repo string, number int, labels []string, actor string, liftNeedsHuman, approve bool) ([]string, error) {
	var removed, stageLabels []string
	toClear := append(c.parkingLabelsPresent(labels), c.unparkDoneVerdictLabels()...)
	// A lifted park no longer waits on anything (hivecommons/hive#23076).
	toClear = append(toClear, WaitingOnPRLabel)
	for _, label := range toClear {
		if !labelPresent(labels, label) {
			continue
		}
		if stagelabels.IsStageLabel(label) {
			stageLabels = append(stageLabels, label)
			continue
		}
		if c.hasNeedsHumanLabel([]string{label}) && !liftNeedsHuman {
			continue
		}
		if _, err := c.client.Issues.RemoveLabelForIssue(ctx, owner, repo, number, url.PathEscape(label)); err != nil {
			if githubStatusError(err, http.StatusNotFound) {
				continue
			}
			return removed, fmt.Errorf("removing %s from %s/%s#%d: %w", label, owner, repo, number, err)
		}
		removed = append(removed, label)
	}
	if labelPresent(labels, LikelyDoneLabel) {
		if err := c.recordVerifiedOpen(ctx, owner, repo, number, labels); err != nil {
			return removed, err
		}
	}
	if approve {
		if !labelPresent(labels, HumanAckLabel) {
			if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil {
				return removed, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
			}
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	}
	gone, _, err := c.submitUnparkAndVerify(ctx, c.IssueStageRef(owner+"/"+repo, number), actor, stageLabels)
	if err != nil {
		return removed, err
	}
	notifyItemRefresh(owner+"/"+repo, number, false)
	return append(removed, gone...), nil
}

func labelPresent(labels []string, want string) bool {
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

// commenterMayUnpark checks the commenter's live repository permission. A
// lookup failure is reported to the caller rather than being read as "allowed":
// the asymmetry is the same one the self-authorization gate uses — not knowing
// is never permission.
//
// Both the legacy `permission` field and `role_name` are read: `role_name`
// is where GitHub reports `maintain` and `triage` (the legacy field collapses
// them to "write" and "read"), while the legacy field still covers custom
// org roles. allowTriage additionally admits the triage role; it is true only
// on label-driven repos with label approval (hivecommons/hive#11313), where
// the people who accept with labels are the people who answer Hive.
func (c *Client) commenterMayUnpark(ctx context.Context, owner, repo, login string, allowTriage bool) (bool, error) {
	if strings.TrimSpace(login) == "" {
		return false, nil
	}
	level, _, err := c.client.Repositories.GetPermissionLevel(ctx, owner, repo, login)
	if err != nil {
		return false, fmt.Errorf("permission lookup for %s on %s/%s: %w", login, owner, repo, err)
	}
	role := strings.ToLower(strings.TrimSpace(level.GetRoleName()))
	if unparkPermissionLevels[strings.ToLower(strings.TrimSpace(level.GetPermission()))] || unparkPermissionLevels[role] {
		return true, nil
	}
	return allowTriage && role == "triage", nil
}

// answeredUnparkCommentIDs collects the comment IDs the hive has already
// answered, read back from its own replies' markers. Only markers in comments
// the hive itself wrote count (hivecommons/hive#11313): a pasted marker must
// not suppress an answer. A hive that cannot name its own accounts keeps the
// previous any-author rule.
func (c *Client) answeredUnparkCommentIDs(comments []*gh.IssueComment) map[int64]bool {
	answered := map[int64]bool{}
	for _, cm := range comments {
		if cm == nil || !c.markerAuthorTrusted(cm.GetUser()) {
			continue
		}
		if id := unparkReplyAnsweredID(cm.GetBody()); id > 0 {
			answered[id] = true
		}
	}
	return answered
}

// unparkReplyAnsweredID reads the comment ID a hive reply's marker names,
// or 0 when body carries no well-formed reply marker.
func unparkReplyAnsweredID(body string) int64 {
	idx := strings.Index(body, unparkReplyMarkerPrefix)
	if idx < 0 {
		return 0
	}
	rest := body[idx+len(unparkReplyMarkerPrefix):]
	end := strings.Index(rest, " ")
	if end < 0 {
		return 0
	}
	var id int64
	if _, err := fmt.Sscanf(rest[:end], "%d", &id); err != nil || id <= 0 {
		return 0
	}
	return id
}

// unparkReplyAnswersApprove reports whether the hive reply body answers a
// `/hive approve` command: the comment its marker names, read from byID,
// carries one. A reply whose command comment is not in byID (deleted, or
// a dashboard release with no marker) does not count.
func (c *Client) unparkReplyAnswersApprove(body string, byID map[int64]*gh.IssueComment) bool {
	cm := byID[unparkReplyAnsweredID(body)]
	if cm == nil || c.isHiveAccount(cm.GetUser()) {
		return false
	}
	cmd, ok := parseUnparkCommand(cm.GetBody())
	return ok && cmd.Kind == unparkCommandApprove
}

// unparkCandidateLimit bounds the permission lookups one issue can cost in a
// single pass. A maintainer's instruction is always among the last few
// comments; anything older has had cycles to be answered already.
const unparkCandidateLimit = 5

// eligibleUnparkCommand returns the newest unanswered comment that both wants
// an answer — a `/hive` command, or prose assent that deserves the hint — and
// comes from someone allowed to give one. Comments from people without write
// access do not shadow an older command from someone who has it; they are
// skipped in silence so the gate cannot be probed.
//
// An answered `/hive approve` / `/hive decision` / `/fixed` is a watermark:
// every command posted before it is superseded and never replayed, even
// after the issue is parked again (hivecommons/hive#14344). Otherwise a
// retracted older decision would be acted on once the newer one is answered.
//
// `/hive hold` is never returned: pendingHoldCommand finds it on its own, so
// neither command hides the other.
//
// verbs are the bound workflow model's replies for the item's current state
// (hivecommons/hive#17620); nil admits the built-in commands only.
//
// proseDecision admits a first line of `Decision: <text>` (or `Decision
// (owner): <text>`) as `/hive decision <text>` (hivecommons/hive#19155). Only
// the issue sweep sets it; PRs keep the strict `/hive` command shape.
func (c *Client) eligibleUnparkCommand(ctx context.Context, owner, repo string, comments []*gh.IssueComment, answered map[int64]bool, cutoff time.Time, allowTriage bool, verbs []string, proseDecision bool) (*gh.IssueComment, unparkCommand, error) {
	checked := 0
	for i := len(comments) - 1; i >= 0 && checked < unparkCandidateLimit; i-- {
		cm := comments[i]
		if cm == nil {
			continue
		}
		if answered[cm.GetID()] {
			if isUnparkWatermarkCommandFor(cm.GetBody(), verbs) || (proseDecision && isUnparkProseDecision(cm.GetBody())) {
				break
			}
			continue
		}
		created := cm.GetCreatedAt().Time
		if created.Before(cutoff) {
			continue
		}
		// An edit to an existing comment is not a new instruction.
		if updated := cm.GetUpdatedAt().Time; updated.After(created) {
			continue
		}
		cmd, isCommand := parseUnparkCommandFor(cm.GetBody(), verbs)
		if !isCommand && proseDecision {
			cmd, isCommand = parseUnparkProseDecision(cm.GetBody())
		}
		if isCommand && cmd.Kind == unparkCommandHold {
			continue
		}
		// The decision hint (a bare `B`, `option 1`, `decide ...`) and prose
		// assent (`approved`, `lgtm`, ...) are only for the issue sweep, the
		// one place they earn a hint. The PR sweep's own hint
		// (replyPRPlainDecisionComment) runs only after this scan found no
		// command at all, so here such a comment could only hide an older
		// valid `/hive decision` as the newest candidate: a one-letter reply
		// is common on a PR, and so is a note that says the maintainer
		// "approved" in the decision above.
		if !isCommand && !(proseDecision && (isUnparkProseAssent(cm.GetBody()) || isUnparkProseDecisionHint(cm.GetBody()))) {
			continue
		}
		if !c.isHumanAuthor(cm.GetUser()) {
			if isCommand && c.isAIAuthorUser(cm.GetUser()) {
				return cm, unparkCommand{Kind: unparkCommandRefusedAIAuthor}, nil
			}
			continue
		}
		if isHiveSelfDecisionComment(cm.GetBody()) {
			continue
		}
		checked++
		allowed, err := c.commenterMayUnpark(ctx, owner, repo, safeGetLogin(cm.GetUser()), allowTriage)
		if err != nil {
			return nil, unparkCommand{}, err
		}
		if !allowed {
			continue
		}
		return cm, cmd, nil
	}
	return nil, unparkCommand{}, nil
}

// isAIAuthorUser reports whether isHumanAuthor rejected the user only because
// the login is the configured project.ai_author: a user account, not a bot and
// not the App's own bot login.
func (c *Client) isAIAuthorUser(user *gh.User) bool {
	if c == nil {
		return false
	}
	login := strings.TrimSpace(user.GetLogin())
	if login == "" {
		return false
	}
	if strings.EqualFold(user.GetType(), "Bot") || strings.HasSuffix(login, "[bot]") {
		return false
	}
	if c.appBotLogin != "" && strings.EqualFold(login, c.appBotLogin) {
		return false
	}
	return c.getHiveIdentity().Matches(login)
}

// renderUnparkAIAuthorRefusal explains why a `/hive` command from the
// project.ai_author account was not acted on.
func renderUnparkAIAuthorRefusal(login string) string {
	return "@" + login + " is configured as this hive's `project.ai_author`, so Hive treats comments from it as its own and will not act on `/hive` commands from it. " +
		"To un-park this issue, remove the parking label by hand, or set `project.ai_author` to an account that is not a maintainer (clear it to author as the GitHub App bot)."
}

// refuseUnparkAIAuthor answers a `/hive` command from the project.ai_author
// account with renderUnparkAIAuthorRefusal: Hive treats that account as
// itself, so it refuses out loud instead of acting or staying silent.
func (c *Client) refuseUnparkAIAuthor(ctx context.Context, displayRepo, owner, repo string, number int, candidate *gh.IssueComment, result *IssueUnparkSweepResult) (bool, error) {
	actor := safeGetLogin(candidate.GetUser())
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkAIAuthorRefusal(actor)); err != nil {
		return false, err
	}
	result.Replies++
	if c.logger != nil {
		c.logger.Warn("unpark sweep: /hive command ignored, commenter is project.ai_author",
			"repo", displayRepo, "issue", number, "login", actor)
	}
	return true, nil
}

// hasPendingUnparkCommand reports whether an unanswered comment inside the
// command window carries a command match accepts. The sweep's paths for an
// issue that is not parked run it before eligibleUnparkCommand, so the
// commenter's permission is looked up only when such a command is there.
func hasPendingUnparkCommand(comments []*gh.IssueComment, answered map[int64]bool, cutoff time.Time, match func(unparkCommand) bool) bool {
	for _, cm := range comments {
		if cm == nil || answered[cm.GetID()] || cm.GetCreatedAt().Time.Before(cutoff) {
			continue
		}
		if cmd, ok := parseUnparkCommand(cm.GetBody()); ok && match(cmd) {
			return true
		}
	}
	return false
}

// isUnparkWatermarkCommand reports whether an answered comment carried a
// command that acted on the park state, so nothing older may be replayed.
// `/hive hold` is not one: it decides nothing, so a command posted before it
// is still owed its answer.
func isUnparkWatermarkCommand(body string) bool {
	return isUnparkWatermarkCommandFor(body, nil)
}

// isUnparkWatermarkCommandFor is isUnparkWatermarkCommand with a bound
// model's reply verbs: an answered model reply is a watermark too.
func isUnparkWatermarkCommandFor(body string, verbs []string) bool {
	cmd, ok := parseUnparkCommandFor(body, verbs)
	if !ok {
		return false
	}
	switch cmd.Kind {
	case unparkCommandApprove, unparkCommandDecision, unparkCommandFixed, unparkCommandClose, unparkCommandModelReply:
		return true
	}
	return false
}

// parseUnparkCommand reads a `/hive …` command — or `/fixed` / `/close`
// (unparkCommandFixed) — off the first line of a comment. The first line
// only, and never inside a quote or a fence, so quoting someone else's
// command cannot execute it.
func parseUnparkCommand(body string) (unparkCommand, bool) {
	line := firstNonEmptyLine(body)
	if line == "" || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
		return unparkCommand{}, false
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return unparkCommand{}, false
	}
	for _, token := range fixedCommandTokens {
		if strings.EqualFold(fields[0], token) {
			return unparkCommand{Kind: unparkCommandFixed, Decision: strings.TrimSpace(strings.Join(fields[1:], " "))}, true
		}
	}
	if len(fields) < 2 || !strings.EqualFold(fields[0], unparkCommandPrefix) {
		return unparkCommand{}, false
	}
	switch strings.ToLower(fields[1]) {
	case string(unparkCommandApprove):
		decision := strings.TrimSpace(strings.Join(fields[2:], " "))
		return unparkCommand{Kind: unparkCommandApprove, Decision: decision, Text: decisionText(body, decision)}, true
	case string(unparkCommandHelp):
		return unparkCommand{Kind: unparkCommandHelp}, true
	case string(unparkCommandDone):
		return unparkCommand{Kind: unparkCommandDone}, true
	case string(unparkCommandDecision):
		decision := strings.TrimSpace(strings.Join(fields[2:], " "))
		if decision == "" {
			return unparkCommand{}, false
		}
		return unparkCommand{Kind: unparkCommandDecision, Decision: decision, Text: decisionText(body, decision)}, true
	case unparkWaitForRunVerb:
		// `/hive wait-for-run [why]` is `/hive decision wait-for-run [why]`
		// (unparkCommand.WaitsForRun, hivecommons/hive#22381).
		decision := strings.TrimSpace(strings.Join(fields[1:], " "))
		return unparkCommand{Kind: unparkCommandDecision, Decision: decision, Text: decisionText(body, decision)}, true
	case string(unparkCommandNote):
		// `/hive note <text>` is `/hive decision <text>`: the row action
		// "send back with a note" (hivecommons/hive#27697). Parsed as a
		// decision, the way `/hive wait-for-run` is, so it keeps the full
		// decision behaviour on issues and pull requests.
		decision := strings.TrimSpace(strings.Join(fields[2:], " "))
		if decision == "" {
			return unparkCommand{}, false
		}
		return unparkCommand{Kind: unparkCommandDecision, Decision: decision, Text: decisionText(body, decision)}, true
	case string(unparkCommandClose):
		// `/hive close [note]` closes the item (hivecommons/hive#27697);
		// the note, when present, is carried to the close reply.
		return unparkCommand{Kind: unparkCommandClose, Decision: strings.TrimSpace(strings.Join(fields[2:], " "))}, true
	case string(unparkCommandHold):
		// `/hive hold [note]` puts the item on hold
		// (hivecommons/hive#27697); the note, when present, is carried to
		// the hold reply.
		return unparkCommand{Kind: unparkCommandHold, Decision: strings.TrimSpace(strings.Join(fields[2:], " "))}, true
	}
	return unparkCommand{}, false
}

// unparkProseDecisionPrefix matches a first line that records a decision the
// way maintainers habitually write it: `Decision: option 1 ...` or
// `Decision (owner): option 1 ...`.
var unparkProseDecisionPrefix = regexp.MustCompile(`(?i)^decision(?:\s*\([^)\n]*\))?\s*:\s*`)

// parseUnparkProseDecision reads a first line of `Decision: <text>` as
// `/hive decision <text>`. It is held to the same rules as the command: first
// line only, never inside a quote or fence, and the text must be non-empty. The
// caller still applies the permission, freshness and unedited checks.
func parseUnparkProseDecision(body string) (unparkCommand, bool) {
	line := firstNonEmptyLine(body)
	if strings.HasPrefix(line, ">") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
		return unparkCommand{}, false
	}
	loc := unparkProseDecisionPrefix.FindStringIndex(line)
	if loc == nil {
		return unparkCommand{}, false
	}
	decision := strings.TrimSpace(line[loc[1]:])
	if decision == "" {
		return unparkCommand{}, false
	}
	return unparkCommand{Kind: unparkCommandDecision, Decision: decision, Text: decisionText(body, decision)}, true
}

func isUnparkProseDecision(body string) bool {
	_, ok := parseUnparkProseDecision(body)
	return ok
}

// decisionText joins the first-line decision with every line that follows
// the command line, so numbered instructions under `/hive decision approve`
// reach the author agent instead of being dropped (hivecommons/hive#14679).
func decisionText(body, firstLine string) string {
	lines := strings.Split(body, "\n")
	rest := make([]string, 0, len(lines))
	seen := false
	for _, line := range lines {
		line = strings.TrimRight(strings.TrimSuffix(line, "\r"), " \t")
		if !seen {
			if strings.TrimSpace(line) == "" {
				continue
			}
			seen = true
			continue
		}
		rest = append(rest, line)
	}
	tail := strings.TrimSpace(strings.Join(rest, "\n"))
	if tail == "" {
		return firstLine
	}
	return strings.TrimSpace(firstLine + "\n\n" + tail)
}

// firstNonEmptyLine returns the comment's first line that has content,
// trimmed of surrounding whitespace.
func firstNonEmptyLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line != "" {
			return line
		}
	}
	return ""
}

// unparkProsePhrases are the ways a maintainer says yes without a command.
var unparkProsePhrases = []string{
	"approved", "approve this", "go ahead", "go with", "lgtm",
	"sounds good", "yes do it", "please proceed", "ship it",
}

// isUnparkProseAssent reports whether a comment reads as assent but carries no
// command. It decides only whether to print a hint; it never un-parks anything.
func isUnparkProseAssent(body string) bool {
	line := strings.ToLower(firstNonEmptyLine(body))
	// Any slash command is a command, parsed or not, never prose.
	if line == "" || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "/") {
		return false
	}
	for _, phrase := range unparkProsePhrases {
		if strings.Contains(line, phrase) {
			return true
		}
	}
	return false
}

// isUnparkProseDecisionHint reports whether a comment names a decision
// without the command (unparkProseDecisionHint). Like isUnparkProseAssent it
// only decides whether to print a hint, and only the issue sweep asks.
func isUnparkProseDecisionHint(body string) bool {
	line := firstNonEmptyLine(body)
	if line == "" || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "/") {
		return false
	}
	return unparkProseDecisionHint.MatchString(line)
}

// unparkProseDecisionHint matches a first line that names a decision without
// the command: `Decision ...` / `Decide ...` (a `Decision:` with text is acted
// on, so only the empty and malformed forms land here), `option 1` / `Option B`
// and a bare option letter. The reply tells the commenter to use
// `/hive decision <text>` (hivecommons/hive#19155).
var unparkProseDecisionHint = regexp.MustCompile(`^(?i:decision\b|decide\b|options?\s+[a-z0-9]\b)|^[A-Z][.!]?$`)

const unparkProseHintReply = "To start work, reply `/hive approve` (or `/hive decision A`, or `/hive note <your instructions>` to send it back with a note). A plain reply acknowledges the issue but leaves it parked."

// renderUnparkLabelDrivenReply answers `/hive approve`, `/hive note`,
// `/hive decision`, `/hive done` and `/hive help` on a repo with
// project.repo_policies[].label_driven set. It names the parking labels the
// issue carries, built-in or renamed, so the operator reads the labels their
// own repository uses. `/hive close` and `/hive hold` are answered before
// this reply: they are Hive's own actions, not triage labels.
func renderUnparkLabelDrivenReply(parking []string) string {
	if len(parking) == 0 {
		parking = []string{issueNeedsHumanLabel, NeedsDecisionStageLabel}
	}
	return fmt.Sprintf("This repository is label-driven: Hive leaves %s to maintainers, so accept or un-park this issue with the repository's triage labels instead of `/hive approve` / `/hive note` / `/hive decision` / `/hive done`. `/hive close` and `/hive hold` still work. No labels were changed.", quoteLabelsProse(parking))
}

// quoteLabelsProse renders labels as "`a`, `b` and `c`" so the reply reads as
// a sentence rather than a list.
func quoteLabelsProse(labels []string) string {
	if len(labels) <= 1 {
		return quoteLabels(labels)
	}
	return quoteLabels(labels[:len(labels)-1]) + " and `" + labels[len(labels)-1] + "`"
}

// renderUnparkAcceptedReply records an accepted command. It names the labels
// actually removed (built-in or the operator's renamed ones) rather than the
// built-in names, and carries unparkAcceptedMarker so the menu knows an owner
// step was answered.
func renderUnparkAcceptedReply(actor, decision string, removed []string) string {
	return renderUnparkAcceptedReplyKeeping(actor, decision, removed, false, unparkNeedsHumanOutcome{})
}

// renderUnparkAcceptedReplyKeeping is renderUnparkAcceptedReply plus, when
// needsHuman is set, what happened to `needs-human`: it lifts when Hive
// itself asked for a person (hivecommons/hive#13075) and stays, with the
// applier named, when a person added it or the timeline could not say
// (hivecommons/hive#12680).
func renderUnparkAcceptedReplyKeeping(actor, decision string, removed []string, needsHuman bool, outcome unparkNeedsHumanOutcome) string {
	return renderUnparkAcceptedReplyFiltered(actor, decision, removed, needsHuman, outcome, "")
}

// renderUnparkAcceptedReplyFiltered is renderUnparkAcceptedReplyKeeping plus
// filterNote (unparkIssueFilterNote): when project.issue_filter still refuses
// the issue, a lifted `needs-human` does not send it to the agent queue, and
// the reply says what will.
func renderUnparkAcceptedReplyFiltered(actor, decision string, removed []string, needsHuman bool, outcome unparkNeedsHumanOutcome, filterNote string) string {
	queued := "so the issue returns to the agent queue"
	if filterNote != "" {
		queued = "so it no longer holds the issue"
	}
	cleared := "No parking label was left to remove"
	if len(removed) > 0 {
		cleared = quoteLabels(removed) + " removed"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n"+unparkAcceptedReplyLead+"%s. Decision: %s\n\n%s and `%s` is applied; any `hold` label is left exactly as it was.",
		unparkAcceptedMarker, actor, decision, cleared, HumanAckLabel)
	switch {
	case !needsHuman:
	case !outcome.lift && outcome.applier == stageengine.NeedsHumanApplierPerson:
		fmt.Fprintf(&b, " `%s` stays (added by @%s): this issue is held for a person and remains out of the agent queue until a person removes that label.", issueNeedsHumanLabel, outcome.actor)
	case !outcome.lift:
		fmt.Fprintf(&b, " `%s` stays (Hive could not read who added it): this issue is held for a person and remains out of the agent queue until a person removes that label.", issueNeedsHumanLabel)
	case outcome.applier == stageengine.NeedsHumanApplierPerson:
		fmt.Fprintf(&b, " `%s` cleared (added by @%s): your command is the human input it waited for, %s; add `hold` to keep agents off it.", issueNeedsHumanLabel, outcome.actor, queued)
	default:
		fmt.Fprintf(&b, " `%s` cleared: your command is the human input it waited for, %s; add `hold` to keep agents off it.", issueNeedsHumanLabel, queued)
	}
	if filterNote != "" {
		b.WriteString("\n\n" + filterNote)
	}
	return b.String()
}

// unparkIssueFilterNote is the reply paragraph for an un-park that leaves
// the issue refused by project.issue_filter (require_labels). Approval
// lifts the park, but only a required label admits the issue to agent
// work, and the hive does not add one on a comment's say-so; without this
// the reply read as "accepted" while the issue stayed out of the queue.
// labels are the issue's labels before the un-park and removed the ones it
// took off; `approved-direction` is counted as applied. "" when the filter
// admits the result.
func (c *Client) unparkIssueFilterNote(labels, removed []string) string {
	after := []string{HumanAckLabel}
	for _, l := range labels {
		if !labelPresent(removed, l) {
			after = append(after, l)
		}
	}
	filter := c.getIssueFilter()
	if filter.Admits(after) {
		return ""
	}
	var required []string
	if notice, ok := filter.(IssueFilterNoticeConfig); ok {
		required = notice.RequireLabelsForNotice()
	}
	const lead = "This issue is still outside the agent queue: `project.issue_filter` admits "
	switch len(required) {
	case 0:
		return lead + "only issues carrying one of its required labels. A maintainer adding one admits it."
	case 1:
		return lead + "only issues labelled " + quoteLabels(required) + ". A maintainer adding it admits this one."
	default:
		return lead + "only issues carrying one of " + quoteLabels(required) + ". A maintainer adding one admits this one."
	}
}

func renderUnparkHelpReply(issueBody string) string {
	return renderUnparkHelpFor(unparkMenuFromBody(issueBody))
}

func renderUnparkHelpFor(menu unparkMenu) string {
	return renderUnparkHelpForPolicy(menu, false)
}

func renderUnparkHelpForPolicy(menu unparkMenu, releaseOnApprove bool) string {
	return menu.unparkReplyBox("**Maintainer commands**", releaseOnApprove) + "\n" + maintainerCommandReference()
}

// unparkNoticeBody is the "What to reply" comment kept on every parked issue.
func unparkNoticeBody(issueBody string) string {
	return renderUnparkNotice(unparkMenuFromBody(issueBody))
}

// renderUnparkNotice renders the default-off "What to reply" comment.
func renderUnparkNotice(menu unparkMenu) string {
	return renderUnparkNoticeForPolicy(menu, false)
}

func renderUnparkNoticeForPolicy(menu unparkMenu, releaseOnApprove bool) string {
	return unparkNoticeMarker + "\n" + menu.unparkReplyBox("**What to reply**", releaseOnApprove) +
		"\nOlder commands still work and are deprecated: `/fixed` (alias `/close`) closes like `/hive close`, and `/hive decision <text>` records a note like `/hive note`. `/hive help` lists the rest.\n\n" +
		fmt.Sprintf("_Only a maintainer with write access can un-park; everything else is ignored. Full command reference: %s._", maintainerCommandsDocURL)
}

func maintainerCommandReference() string {
	return strings.Join([]string{
		"Other commands:",
		"- `/fixed` (deprecated: use `/hive close`): close an open issue after the reporter or a maintainer confirms the fix; on a parked issue a maintainer's `/fixed` also clears Hive's park labels.",
		"- `/hive decision <text>` (deprecated: use `/hive note <text>`): send the issue back with a note. `/hive decision <option>` still picks a listed option.",
		"- `/hive done` (deprecated): report that a step only the owner can do is done.",
		"- `/hive wait-for-run [why]` (deprecated): leave a self-closing workflow issue to its workflow.",
		"- `/reopen`: reopen a closed issue; limited to the reporter or write/maintain/admin.",
		"- `/help-wanted`: add the `help wanted` label.",
		"- `/good-first-issue`: add the `good first issue` label.",
		"- `/hacktober-fest`: add the `hacktober-fest` label.",
		"- `/kind <kind>`: validate or request a kind label.",
		"- `/area <area>`: validate or request an area label.",
		"- `/assign`: assign yourself where the repository's assignment automation supports it.",
		"- `/unassign`: remove your assignment where the repository's assignment automation supports it.",
		fmt.Sprintf("\nFull reference: %s", maintainerCommandsDocURL),
	}, "\n")
}

// unparkOptionLabels finds the lettered options an issue offers, e.g. a line
// starting "Option B:", "- **C.**", "- A:" or "(a)" (hivecommons/hive#27810).
// Only A-F, in the order they appear, and each one once.
func unparkOptionLabels(issueBody string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(issueBody, "\n") {
		letter := unparkOptionLetter(line)
		if letter == "" || seen[letter] {
			continue
		}
		seen[letter] = true
		out = append(out, letter)
	}
	return out
}

// unparkOptionTexts maps each option letter to the one-line summary on the
// line that first defines it. Letters with no summary are left out.
func unparkOptionTexts(text string) map[string]string {
	out := map[string]string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		letter := unparkOptionLetter(line)
		if letter == "" || seen[letter] {
			continue
		}
		seen[letter] = true
		if summary := unparkOptionSummary(line); summary != "" {
			out[letter] = summary
		}
	}
	return out
}

const unparkOptionSummaryMax = 160

// unparkHTMLCommentPattern matches an HTML comment, including an unclosed
// one running to the end of the line, so a body cannot smuggle a hive marker
// into the notice.
var unparkHTMLCommentPattern = regexp.MustCompile(`<!--.*?(-->|$)`)

// unparkOptionSummary returns the text after the option marker on line,
// whitespace-collapsed and cut to unparkOptionSummaryMax runes. The issue body
// is untrusted: HTML comments are removed so no hive marker can be laundered
// into the hive-authored notice, and @mentions are defanged so quoting the
// option notifies nobody.
//
// Invariant: the byte offsets below mirror unparkOptionLetter,
// unparkBoldOptionLetter, unparkPlainOptionAt and unparkParenOptionAt, which
// have already validated the line's shape by the time the guard on the first
// line passes. "Option X" lines yield a rest starting at the single-byte
// letter; bold lines are "**X" after trimming list markers, so b[2:] is the
// letter; plain list items and parenthesized ones yield a rest starting at
// the letter; and rest[1:] skips it, with the ")" of "(a)" trimmed by
// unparkCleanOptionSummary's leading separators. Change those parsers and
// this slicing together.
func unparkOptionSummary(line string) string {
	if unparkOptionLetter(line) == "" {
		return ""
	}
	t := strings.TrimLeft(strings.TrimSpace(line), "-*# \t")
	t = strings.TrimPrefix(t, "**")
	var rest string
	switch {
	case strings.HasPrefix(strings.ToLower(t), "option "):
		rest = strings.TrimSpace(t[len("option "):])
	case unparkBoldOptionLetter(line) != "":
		b := strings.TrimLeft(strings.TrimSpace(line), "-+ \t")
		rest = b[2:]
	case unparkParenOptionAt(line) != "":
		rest = unparkParenOptionAt(line)
	default:
		rest = unparkPlainOptionAt(line)
	}
	return unparkCleanOptionSummary(rest[1:])
}

// unparkCleanOptionSummary turns the text after an option's marker into its
// one-line summary: separators and a closing bold marker trimmed, HTML
// comments removed and @mentions defanged (the text is untrusted and is
// quoted in hive-authored comments), whitespace collapsed, cut to
// unparkOptionSummaryMax runes.
func unparkCleanOptionSummary(rest string) string {
	rest = strings.TrimLeftFunc(rest, func(r rune) bool { return strings.ContainsRune(" \t*.:)—–-", r) })
	rest = strings.TrimSpace(rest)
	rest = strings.TrimSpace(strings.TrimSuffix(rest, "**"))
	rest = unparkHTMLCommentPattern.ReplaceAllString(rest, " ")
	rest = defangMentions(rest)
	rest = strings.Join(strings.Fields(rest), " ")
	if r := []rune(rest); len(r) > unparkOptionSummaryMax {
		rest = strings.TrimSpace(string(r[:unparkOptionSummaryMax-2])) + " …"
	}
	return rest
}

func unparkOptionLetter(line string) string {
	trimmed := strings.TrimLeft(strings.TrimSpace(line), "-*# \t")
	trimmed = strings.TrimPrefix(trimmed, "**")
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "option ") {
		if letter := unparkBoldOptionLetter(line); letter != "" {
			return letter
		}
		if rest := unparkPlainOptionAt(line); rest != "" {
			return rest[:1]
		}
		if rest := unparkParenOptionAt(line); rest != "" {
			return strings.ToUpper(rest[:1])
		}
		return ""
	}
	rest := strings.TrimSpace(trimmed[len("option "):])
	if rest == "" {
		return ""
	}
	letter := strings.ToUpper(rest[:1])
	if letter < "A" || letter > "F" {
		return ""
	}
	if len(rest) > 1 && !strings.ContainsAny(rest[1:2], ".:) *—-") {
		return ""
	}
	return letter
}

// ensureUnparkNoticeComment keeps the "What to reply" block as the newest
// comment on a parked issue, so a maintainer reading the bottom of the issue
// always sees the current commands. Options and owner-only steps the hive
// posted in comments count as well as the body. The menu is the one the
// caller built for the same issue and comments, with its closed-PR note
// already filled in.
//
// While nothing newer buries it, the notice is edited in place when the
// options change. Once a later comment buries it (an agent's new owner step,
// a question, a re-check note), a fresh notice is posted at the bottom and
// the old one is deleted, so the thread keeps exactly one notice. A
// maintainer's command and the hive's reply to it do not bury the notice:
// the command is answered in the same pass, and an accepted one un-parks the
// issue. Earlier notices left by an interrupted move are deleted too. Moving
// and deleting consult the write-back gate (KindNeedsDecisionComment, as the
// park re-check note does); a refusal keeps the in-place edit.
func (c *Client) ensureUnparkNoticeComment(ctx context.Context, owner, repo string, issue *gh.Issue, menu unparkMenu, comments []*gh.IssueComment, releaseOnApprove bool) error {
	number := issue.GetNumber()
	// A write here changes the comments the sweep cached for the item.
	wrote := false
	defer func() {
		if wrote {
			c.forgetUnparkRead(ctx, owner, repo, number)
		}
	}()
	desired := renderUnparkNoticeForPolicy(menu, releaseOnApprove)
	var notices []*gh.IssueComment
	last := -1
	for i, cm := range comments {
		if cm != nil && strings.Contains(cm.GetBody(), unparkNoticeMarker) {
			notices = append(notices, cm)
			last = i
		}
	}
	if last < 0 {
		wrote = true
		created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(desired)})
		if err != nil {
			return fmt.Errorf("creating unpark notice on %s/%s#%d: %w", owner, repo, number, err)
		}
		c.learnSelfLogin(created)
		return nil
	}
	// The move and the clean-up of leftover notices consult the gate; a
	// refusal deletes nothing and keeps the in-place edit.
	stale, moved := notices[:len(notices)-1], false
	if buried := unparkNoticeBuried(comments[last+1:]); buried || len(stale) > 0 {
		item := c.WritebackItemForIssue(Issue{Number: number, Author: safeGetLogin(issue.GetUser()), Labels: issueLabelNames(issue.Labels), CreatedAt: issue.GetCreatedAt().Time})
		if d := c.WritebackAllowed(owner+"/"+repo, item, writeback.KindNeedsDecisionComment, desired); !d.Allowed {
			stale = nil
		} else if buried {
			wrote = true
			created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(desired)}) // writeback:gated
			if err != nil {
				return fmt.Errorf("moving unpark notice to the bottom of %s/%s#%d: %w", owner, repo, number, err)
			}
			c.learnSelfLogin(created)
			stale, moved = notices, true
		}
	}
	if keep := notices[len(notices)-1]; !moved && keep.GetBody() != desired {
		wrote = true
		if _, _, err := c.client.Issues.EditComment(ctx, owner, repo, keep.GetID(), &gh.IssueComment{Body: gh.Ptr(desired)}); err != nil {
			return fmt.Errorf("editing unpark notice on %s/%s#%d: %w", owner, repo, number, err)
		}
	}
	for _, cm := range stale {
		wrote = true
		if _, err := c.client.Issues.DeleteComment(ctx, owner, repo, cm.GetID()); err != nil { // writeback:gated
			return fmt.Errorf("deleting buried unpark notice on %s/%s#%d: %w", owner, repo, number, err)
		}
	}
	return nil
}

// unparkNoticeBuried reports whether any comment posted after the notice
// pushes it off the bottom of the issue. A maintainer's command and the
// hive's reply to one do not: the command is answered in the same pass.
func unparkNoticeBuried(after []*gh.IssueComment) bool {
	for _, cm := range after {
		if cm == nil {
			continue
		}
		body := cm.GetBody()
		if strings.Contains(body, unparkNoticeMarker) || strings.Contains(body, unparkReplyMarkerPrefix) {
			continue
		}
		if _, ok := parseUnparkCommand(body); ok {
			continue
		}
		return true
	}
	return false
}

// postUnparkReply answers one command comment exactly once; the marker carries
// the answered comment's ID so a later cycle recognises its own work.
func (c *Client) postUnparkReply(ctx context.Context, owner, repo string, number int, commentID int64, body string) error {
	marked := fmt.Sprintf("%s%d -->\n%s", unparkReplyMarkerPrefix, commentID, body)
	created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(marked)})
	if err != nil {
		return fmt.Errorf("replying to unpark command on %s/%s#%d: %w", owner, repo, number, err)
	}
	c.learnSelfLogin(created)
	return nil
}

// postIssueDecisionReply posts the accepted reply that records a person's
// decision on an issue and books it on the issue's stage record at once. The
// stage sweep reads the same reply back, but only on the next enumeration,
// and until then the board kept asking a question that was just answered.
// Only a reply that carries a "Decision:" line is booked: any other reply
// answers the commenter and decides nothing.
func (c *Client) postIssueDecisionReply(ctx context.Context, owner, repo string, number int, commentID int64, body string) error {
	if err := c.postUnparkReply(ctx, owner, repo, number, commentID, body); err != nil {
		return err
	}
	if extractUnparkAcceptedDecision(body) != "" {
		stagelabels.Shared().NoteDirection(stagelabels.Key(owner+"/"+repo, number), time.Now(), false)
	}
	return nil
}

// closeParkedIssueByCommand answers `/fixed` (alias `/close`) and
// `/hive close [note]` from a maintainer with write access on a parked
// issue (hivecommons/dibs#459, hivecommons/hive#27697): the hive's own
// non-stage park labels come off (`needs-human` and the retired decision
// spellings; on a label-driven repo only the stage label, which is the
// hive's whichever way the repo triages), the issue closes as completed,
// the Closed fact has the stage engine take every stage/* label off, and
// one marked reply says what happened. `hold` is never touched. The
// reporter-confirmation gate is overridden explicitly: a maintainer
// confirming the fix (or closing with `/hive close`) is the confirmation it
// asks for.
func (c *Client) closeParkedIssueByCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, labelDriven bool, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	actor := safeGetLogin(candidate.GetUser())
	labels := issueLabelNames(issue.Labels)
	var removed []string
	// needs-human lifts whoever applied it (stageengine.DecisionLiftsNeedsHuman),
	// except on a label-driven repo, whose lifecycle bot owns it along with
	// the retired park spellings: there only the hive's own comes off.
	for _, label := range c.parkingLabelsPresent(labels) {
		if stagelabels.IsStageLabel(label) {
			continue
		}
		if labelDriven {
			if !c.hasNeedsHumanLabel([]string{label}) || c.needsHumanOutcome(ctx, owner, repo, number, nil).applier != stageengine.NeedsHumanApplierHive {
				continue
			}
		}
		if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
			return false, err
		}
		removed = append(removed, label)
	}
	for _, label := range labels {
		if stagelabels.IsStageLabel(strings.ToLower(strings.TrimSpace(label))) {
			removed = append(removed, label)
		}
	}
	note := strings.TrimSpace(command.Decision)
	viaHiveClose := command.Kind == unparkCommandClose
	override := fmt.Sprintf("maintainer @%s confirmed the fix with /fixed", actor)
	if viaHiveClose {
		override = fmt.Sprintf("maintainer @%s closed it with /hive close", actor)
	}
	if err := c.CloseIssue(ctx, owner+"/"+repo, number, IssueCloseOptions{OverrideReason: override, SuppressOverrideComment: true, StateReason: IssueStateReasonCompleted}); err != nil {
		return false, err
	}
	if err := c.StageFacts().Closed(ctx, c.IssueStageRef(owner+"/"+repo, number)); err != nil {
		if c.logger != nil {
			c.logger.Warn("unpark: stage labels not cleared after close command", "repo", displayRepo, "issue", number, "error", err)
		}
	}
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkFixedReply(actor, note, removed, viaHiveClose)); err != nil {
		return false, err
	}
	event := IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: note, CommentURL: candidate.GetHTMLURL(), Command: string(command.Kind)}
	result.Closed = append(result.Closed, event)
	if audit != nil {
		audit(event)
	}
	if c.logger != nil {
		c.logger.Info("parked issue closed by maintainer command", "repo", displayRepo, "issue", number, "actor", actor, "command", command.Kind, "note", note)
	}
	return true, nil
}

// renderUnparkFixedReply records a close by command. viaHiveClose says the
// command was `/hive close` rather than `/fixed`; both close the issue as
// completed and clear Hive's park labels, so only the wording differs.
func renderUnparkFixedReply(actor, note string, removed []string, viaHiveClose bool) string {
	var b strings.Builder
	if viaHiveClose {
		fmt.Fprintf(&b, "Closed as completed: @%s closed it with `/hive close`", actor)
	} else {
		fmt.Fprintf(&b, "Closed as completed: @%s confirmed with `/fixed`", actor)
	}
	if note != "" {
		fmt.Fprintf(&b, " — %s", note)
	}
	b.WriteString(".")
	if len(removed) > 0 {
		fmt.Fprintf(&b, " Hive's park labels %s are cleared", quoteLabels(removed))
	} else {
		b.WriteString(" Hive's park labels are cleared")
	}
	b.WriteString("; any `hold` label is left exactly as it was.\n\nIf this was closed by mistake, the reporter or a maintainer can comment `/reopen`.")
	return b.String()
}

// isHeldAfterDecision reports an issue held after a human decision:
// `needs-human` beside the approval label and without a stage/045 park label.
// Nothing is open to decide on it, so the sweep stops offering `/hive approve`
// / `/hive decision` (hivecommons/hive#16591) while still answering any
// command a maintainer posts.
func isHeldAfterDecision(labels []string) bool {
	return hasIssueNeedsHumanLabel(labels) && labelPresent(labels, HumanAckLabel) &&
		!labelPresent(labels, NeedsDecisionStageLabel) && !labelPresent(labels, legacyIssueNeedsDecisionStageLabel) &&
		!labelPresent(labels, issueNeedsDecisionLabel) && !labelPresent(labels, issueNeedsDirectionLabel)
}

// answerDecisionVerb answers the `/hive decision` forms that carry no
// direction to record: a close request is refused (hivecommons/hive#22418),
// and `wait-for-run` and `no-work` record their own decisions. handled is
// false for any other command; the caller records that as direction. The
// parked path (tryUnparkIssue) and a decision on an issue whose park the hive
// lifted (tryLiftedParkDecision) both route through it, so the two agree.
func (c *Client) answerDecisionVerb(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (handled, acted bool, err error) {
	switch {
	case command.RequestsIssueClose():
		acted, err = c.refuseUnparkCloseDecision(ctx, owner, repo, issue.GetNumber(), candidate, result)
	case command.WaitsForRun():
		acted, err = c.recordWaitForRunDecision(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit)
	case command.NoAgentWork():
		acted, err = c.recordNoAgentWorkDecision(ctx, displayRepo, owner, repo, issue.GetNumber(), issueLabelNames(issue.Labels), candidate, command, result)
	default:
		return false, false, nil
	}
	return true, acted, err
}

// recordNoAgentWorkDecision answers a `/hive decision` that says there is no
// agent work (hivecommons/hive#21746). Un-parking it applied
// `approved-direction` and moved the issue to stage/010-actionable, so
// contributors kept picking it up only to report no_work_needed. Instead the
// decision ask labels come off, `needs-human` holds the issue open for a
// person (the stage engine parks it at 045, out of the actionable set), no
// approval label is added, and one marked reply says so. A later
// `/hive approve` still un-parks it the usual way.
func (c *Client) recordNoAgentWorkDecision(ctx context.Context, displayRepo, owner, repo string, number int, labels []string, candidate *gh.IssueComment, command unparkCommand, result *IssueUnparkSweepResult) (bool, error) {
	for _, label := range unparkRemovableLabels {
		if !labelPresent(labels, label) || stagelabels.IsStageLabel(label) {
			continue
		}
		if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
			return false, err
		}
	}
	if !hasIssueNeedsHumanLabel(labels) {
		// A maintainer's own command: their hold, not the hive's question
		// (PersonParkContext, hivecommons/hive#27691).
		ctx = PersonParkContext(ctx)
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{issueNeedsHumanLabel}); err != nil { // writeback:solicited follows a maintainer's `/hive decision` command
			return false, fmt.Errorf("adding %s to %s/%s#%d: %w", issueNeedsHumanLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", issueNeedsHumanLabel)
	}
	if err := c.StageFacts().Parked(ctx, c.IssueStageRef(owner+"/"+repo, number), issueNeedsHumanLabel); err != nil {
		return false, err
	}
	notifyItemRefresh(owner+"/"+repo, number, false)
	actor := safeGetLogin(candidate.GetUser())
	decision := strings.TrimSpace(command.Decision)
	body := fmt.Sprintf("Recorded: @%s decided there is no agent work here. Decision: %s\n\nThe issue stays open and out of the contributor queue: `%s` holds it for a person and `%s` is not applied. Reply `/hive approve` to queue it for agents later.",
		actor, decision, issueNeedsHumanLabel, HumanAckLabel)
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), body); err != nil {
		return false, err
	}
	result.Replies++
	if c.logger != nil {
		c.logger.Info("no-agent-work decision recorded; issue stays parked",
			"repo", displayRepo, "issue", number, "actor", actor, "decision", decision)
	}
	return true, nil
}
