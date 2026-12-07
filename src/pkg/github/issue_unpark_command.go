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
)

// issueParkingLabels are the labels that park an issue on a person and so
// make it the un-park sweep's business: `needs-human`, the park signal
// `stage/045-needs-decision` (hivecommons/hive#12683), and the retired
// spellings — the pre-045 `stage/085-needs-decision`, `needs-decision`,
// `needs-direction` — until the stage reconciler has migrated them. Only unparkRemovableLabels are ever cleared by a /hive
// command. `hold` is deliberately untouched because it has several
// independent sources (the ACMM level gate, the SHA hold, holdguard and a
// person), and clearing one of them from a comment would silently clear all
// of them.
var issueParkingLabels = []string{issueNeedsHumanLabel, NeedsDecisionStageLabel, legacyIssueNeedsDecisionStageLabel, issueNeedsDecisionLabel, issueNeedsDirectionLabel}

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
var unparkRemovableLabels = []string{NeedsDecisionStageLabel, legacyIssueNeedsDecisionStageLabel, issueNeedsDecisionLabel, issueNeedsDirectionLabel}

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
// parked issue, so it is edited in place rather than duplicated per cycle.
const unparkNoticeMarker = "<!-- hive:unpark-notice:9879 -->"

// unparkReplyMarkerPrefix tags the hive's answer to one specific comment. The
// comment ID is appended, which is what makes the sweep idempotent: a command
// whose answer is already on the timeline is never acted on twice.
const unparkReplyMarkerPrefix = "<!-- hive:unpark-reply:9879 id="

// The opening words of the two replies that accept an approval or decision.
// Verified close reads them back (isUnparkAcceptedReply).
const (
	unparkAcceptedReplyLead            = "Un-parked by @"
	unparkLabelDrivenAcceptedReplyLead = "Approved by @"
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
	// unparkCommandFixed is `/fixed` (alias `/close`) on a parked issue: the
	// maintainer reports the thing the issue waited on was done, typically
	// out of band ("needs admin action outside the repo"), and the issue
	// closes as completed (hivecommons/dibs#459).
	unparkCommandFixed unparkCommandKind = "fixed"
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
}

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
	switch strings.ToLower(strings.TrimRight(words[0], ".:,;!")) {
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
}

// IssueUnparkSweepOptions configures SweepIssueUnparkCommands.
type IssueUnparkSweepOptions struct {
	// PRApproveReply explains a `/hive approve` reply on a pull request using
	// the merge engine's policy: what the lane will do with it and why it
	// cannot use it (hivecommons/hive#13087). It must not merge or change
	// labels. nil leaves PRs to the 085 decision path alone.
	PRApproveReply func(context.Context, string, int, *gh.IssueComment) (string, error)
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
	// TrustedMerger is the automerge lane's merger trust test. A PR-side
	// `/hive decision` needs it on top of repo write access, the same bar
	// the self-authored lane sets for a human approval or changes_requested
	// review. nil (not configured) means no PR decision is acted on.
	TrustedMerger func(login string) bool
	// PRAudit, when set, is called once per PR decision routed to the fix lane.
	PRAudit func(PullRequestDecisionEvent)
	// ClosedAudit, when set, is called once per parked issue a maintainer's
	// `/fixed` closed (hivecommons/dibs#459).
	ClosedAudit func(IssueUnparkEvent)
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
// On every parked issue (`needs-human` or `stage/045-needs-decision`) the
// sweep keeps a "What to reply" comment listing the commands, because the
// maintainer should never have to remember what to type. When an eligible
// person replies:
//
//   - `/hive approve` — go with the issue's own recommendation;
//   - `/hive decision <text>` — go ahead, following <text>;
//   - `/hive help` — repeat the commands, change nothing;
//   - `/fixed` (alias `/close`) — the thing the issue waited on is done:
//     close it as completed and clear the hive's park labels
//     (hivecommons/dibs#459). Many parked issues wait on an admin action
//     outside the repository, where there is no PR to merge.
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
	if opts.HumanChangeRequests != nil {
		c.ReconcileSelfDecisionChangeRequests(opts.HumanChangeRequests)
	}
	cutoff := time.Now().Add(-unparkCommandScanWindow)

	for _, repo := range c.getRepos() {
		if result.actions() >= maxActions {
			break
		}
		owner, repoName := c.splitRepo(repo)
		if c.stageArchived.has(strings.ToLower(owner + "/" + repoName)) {
			continue
		}
		labelDriven := opts.LabelDriven != nil && opts.LabelDriven(repo)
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
		if err != nil {
			return result, err
		}
		for _, issue := range issues {
			if result.actions() >= maxActions {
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
			if err != nil && c.logger != nil {
				c.logger.Warn("unpark sweep skipped attention commands", "repo", repo, "item", issue.GetNumber(), "error", err)
			}
			labels := issueLabelNames(issue.Labels)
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
				// (hivecommons/hive#13087). It never removes labels, so no
				// parking label is required and the reply is not an action
				// against the issue path.
				if opts.PRApproveReply != nil && issue.GetComments() > 0 && !issue.GetUpdatedAt().Time.Before(cutoff) {
					acted, err := c.replyPRApproveCommand(ctx, repo, owner, repoName, issue, cutoff, opts.PRApproveReply)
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
				// Otherwise PRs take one command only — `/hive decision`
				// while at 085 or 070 — and never a
				// notice.
				if !labelPresent(labels, PRNeedsDecisionStageLabel) && !labelPresent(labels, stagelabels.Fixing.Label()) {
					continue
				}
				result.Seen++
				acted, err := c.tryUnparkPullRequest(ctx, repo, owner, repoName, issue, cutoff, opts, result)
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
			parked := hasIssueParkingLabel(labels)
			if !parked && !(labelApproval && hasLabelApprovalCandidate(labels, policy)) {
				continue
			}
			result.Seen++
			acted, err := c.tryUnparkIssue(ctx, repo, owner, repoName, issue, cutoff, labelDriven, unparkLabelApproval{policy: policy, enabled: labelApproval, audit: opts.LabelApprovalAudit}, profile, result, opts.Audit, opts.ClosedAudit)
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
		// Reminders, closure clean-up and the per-repo attention queue
		// (attention pilot, hivecommons/hive#16361, #16362) run after this
		// pass recorded its `/hive ack` and `/hive snooze` commands.
		if c.stageArchived.has(strings.ToLower(owner + "/" + repoName)) {
			continue
		}
		if _, err := c.SweepAttentionQueue(ctx, owner+"/"+repoName); err != nil && c.logger != nil {
			c.logger.Warn("unpark sweep: attention queue pass incomplete", "repo", repo, "error", err)
		}
	}
	return result, nil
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

// tryUnparkIssue handles one parked issue: keep its "What to reply" comment
// current, then answer the newest eligible command on it. On a label-driven
// repo there is no notice; without label approval configured there is no
// label change either: commands get a pointer to the labels and prose assent
// gets no hint. With label approval (hivecommons/hive#11313) a trusted
// acceptance label is acted on first, and `/hive approve` / `/hive decision`
// remove only the park labels the hive added itself.
func (c *Client) tryUnparkIssue(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, labelDriven bool, la unparkLabelApproval, profile *workflowmodel.Profile, result *IssueUnparkSweepResult, audit, closedAudit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		return false, err
	}
	// A held issue (hivecommons/hive#16591) has nothing open to decide: no
	// "What to reply" notice and no prose hint, but every command it does
	// get is still answered.
	held := isHeldAfterDecision(issueLabelNames(issue.Labels))
	if !labelDriven && !held {
		if err := c.ensureUnparkNoticeComment(ctx, owner, repo, number, issue.GetBody(), comments); err != nil {
			return false, err
		}
	}

	if la.enabled {
		acted, err := c.tryLabelApproval(ctx, displayRepo, owner, repo, issue, comments, la, result)
		if err != nil || acted {
			return acted, err
		}
	}
	if !hasIssueParkingLabel(issueLabelNames(issue.Labels)) {
		return false, nil
	}

	answered := c.answeredUnparkCommentIDs(comments)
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

	if command.Kind == unparkCommandFixed {
		return c.closeParkedIssueAsFixed(ctx, displayRepo, owner, repo, issue, candidate, command, labelDriven, result, closedAudit)
	}

	if labelDriven {
		body := unparkLabelDrivenReply
		switch command.Kind {
		case unparkCommandNone:
			return false, nil
		case unparkCommandHelp:
			body = unparkLabelDrivenReply + "\n\n" + maintainerCommandReference()
		case unparkCommandApprove, unparkCommandDecision:
			if la.enabled {
				if isWorkflowApplyApproval(command) {
					if err := c.dispatchApprovedWorkflowDiff(ctx, owner, repo, issue, comments, candidate, actor); err != nil {
						return false, err
					}
				}
				return c.unparkLabelDrivenCommand(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit)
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
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkHelpReply(issue.GetBody())); err != nil {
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
	if command.NoAgentWork() {
		return c.recordNoAgentWorkDecision(ctx, displayRepo, owner, repo, number, labels, candidate, command, result)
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
	if hasIssueNeedsHumanLabel(labels) {
		needsHuman = c.needsHumanOutcome(ctx, owner, repo, number, nil)
	}
	if err := c.clearIssueParkingLabels(ctx, owner, repo, number, labels, actor, needsHuman.lift); err != nil {
		return false, err
	}
	decision := strings.TrimSpace(command.Decision)
	if decision == "" {
		decision = "go with the recommendation"
	}
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkAcceptedReply(actor, decision, hasIssueNeedsHumanLabel(labels), needsHuman)); err != nil {
		return false, err
	}
	event := IssueUnparkEvent{
		Repo:       displayRepo,
		Number:     number,
		Actor:      actor,
		Decision:   decision,
		CommentURL: candidate.GetHTMLURL(),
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
	f, err := c.evaluateLabelApproval(ctx, owner, repo, issue, la.policy)
	if err != nil {
		return false, err
	}
	if !f.Accepted {
		return false, nil
	}
	parked := hasIssueParkingLabel(labels)
	if f.Acted || c.labelApprovalAlreadyCommented(comments, f.AcceptanceID) {
		return false, nil
	}
	event := IssueLabelApprovalEvent{Repo: displayRepo, Number: number, Label: f.Label, Actor: f.Actor, TrustReason: f.TrustReason}
	if f.Blocked() {
		// A person's park label keeps the issue out of the queue: no approval,
		// one comment, and nothing more until that label is gone (R13).
		if err := c.postLabelApprovalReply(ctx, owner, repo, number, f.AcceptanceID, renderLabelApprovalPendingReply(f)); err != nil {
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
		if err := c.postLabelApprovalReply(ctx, owner, repo, number, f.AcceptanceID, renderLabelApprovalReply(f, event.Removed)); err != nil {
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

func (c *Client) postLabelApprovalReply(ctx context.Context, owner, repo string, number int, eventID int64, body string) error {
	marked := labelApprovalMarker(eventID) + "\n" + body
	created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(marked)})
	if err != nil {
		return fmt.Errorf("replying to label approval on %s/%s#%d: %w", owner, repo, number, err)
	}
	c.learnSelfLogin(created)
	return nil
}

// unparkLabelDrivenCommand answers `/hive approve` / `/hive decision` on a
// label-driven repo with label approval configured (R5): it removes only the
// park and done-verdict labels the hive itself added, adds the approval label, and says which
// labels it left alone and who added them.
func (c *Client) unparkLabelDrivenCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	labels := issueLabelNames(issue.Labels)
	events, err := c.listIssueLabelEvents(ctx, owner, repo, number)
	if err != nil {
		return false, err
	}
	var removed []string
	var kept []string
	for _, label := range labels {
		if !isIssueParkingLabel(label) {
			continue
		}
		ev, ok := lastLabeledEvent(events, label)
		if isUnparkKeptLabel(label) {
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
			removed = append(removed, label)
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
	if !labelPresent(labels, HumanAckLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil {
			return false, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	}
	actor := safeGetLogin(candidate.GetUser())
	if err := c.StageFacts().Unparked(ctx, c.IssueStageRef(owner+"/"+repo, number), actor); err != nil {
		return false, err
	}
	decision := strings.TrimSpace(command.Decision)
	if decision == "" {
		decision = "go with the recommendation"
	}
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkLabelDrivenAcceptedReply(actor, decision, removed, kept)); err != nil {
		return false, err
	}
	event := IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: decision, CommentURL: candidate.GetHTMLURL()}
	result.Unparked = append(result.Unparked, event)
	if audit != nil {
		audit(event)
	}
	return true, nil
}

func renderUnparkLabelDrivenAcceptedReply(actor, decision string, removed, kept []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, unparkLabelDrivenAcceptedReplyLead+"%s. Decision: %s\n\n`%s` is applied", actor, decision, HumanAckLabel)
	if len(removed) > 0 {
		fmt.Fprintf(&b, " and Hive's own %s removed", quoteLabels(removed))
	}
	b.WriteString(".")
	if len(kept) > 0 {
		fmt.Fprintf(&b, " Left in place: %s.", strings.Join(kept, ", "))
	}
	b.WriteString(" Any `hold` label is left exactly as it was.")
	return b.String()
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
	if ev, ok := lastLabeledEvent(events, issueNeedsHumanLabel); ok {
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

// clearIssueParkingLabels removes the removable (retired, non-stage) parking
// labels the issue actually carries — and `needs-human` when liftNeedsHuman
// says the maintainer's command answers it
// (stageengine.DecisionLiftsNeedsHuman, hivecommons/hive#13075,
// hivecommons/docs#419) and the hive's done-verdict labels — adds the approval label — so the resulting PR is
// not held for #5117 and the issue ranks as an agreed direction — and tells
// the stage engine the park lifted (an Unparked fact by actor): the engine
// re-reads the issue, takes the stage/045 park label off and re-derives the
// stage. A kept `needs-human` would leave the issue hard-suppressed and at
// stage/045 after the decision is recorded. A label that has already gone
// is not an error.
func (c *Client) clearIssueParkingLabels(ctx context.Context, owner, repo string, number int, labels []string, actor string, liftNeedsHuman bool) error {
	removable := append([]string{}, unparkRemovableLabels...)
	if liftNeedsHuman {
		removable = append([]string{issueNeedsHumanLabel}, removable...)
	}
	removable = append(removable, c.unparkDoneVerdictLabels()...)
	for _, label := range removable {
		if !labelPresent(labels, label) || stagelabels.IsStageLabel(label) {
			continue
		}
		if _, err := c.client.Issues.RemoveLabelForIssue(ctx, owner, repo, number, url.PathEscape(label)); err != nil {
			if githubStatusError(err, http.StatusNotFound) {
				continue
			}
			return fmt.Errorf("removing %s from %s/%s#%d: %w", label, owner, repo, number, err)
		}
	}
	if labelPresent(labels, LikelyDoneLabel) {
		if err := c.recordVerifiedOpen(ctx, owner, repo, number, labels); err != nil {
			return err
		}
	}
	if !labelPresent(labels, HumanAckLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil {
			return fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
		}
	}
	c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
		WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	if err := c.StageFacts().Unparked(ctx, c.IssueStageRef(owner+"/"+repo, number), actor); err != nil {
		return err
	}
	// The stage store is now newer than the enumeration's parking labels.
	// Re-read our write so the tracker does not combine 010 with an old ask.
	notifyItemRefresh(owner+"/"+repo, number, false)
	return nil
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
		body := cm.GetBody()
		idx := strings.Index(body, unparkReplyMarkerPrefix)
		if idx < 0 {
			continue
		}
		rest := body[idx+len(unparkReplyMarkerPrefix):]
		end := strings.Index(rest, " ")
		if end < 0 {
			continue
		}
		var id int64
		if _, err := fmt.Sscanf(rest[:end], "%d", &id); err == nil && id > 0 {
			answered[id] = true
		}
	}
	return answered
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
		// The decision hint (a bare `B`, `option 1`, `decide ...`) is only for
		// the issue sweep. On a PR a one-letter reply is common, and as the
		// newest candidate it would hide an older valid `/hive decision`.
		if !isCommand && !isUnparkProseAssent(cm.GetBody()) && !(proseDecision && isUnparkProseDecisionHint(cm.GetBody())) {
			continue
		}
		if !c.isHumanAuthor(cm.GetUser()) || isHiveSelfDecisionComment(cm.GetBody()) {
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

// isUnparkWatermarkCommand reports whether an answered comment carried a
// command that acted on the park state, so nothing older may be replayed.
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
	case unparkCommandApprove, unparkCommandDecision, unparkCommandFixed, unparkCommandModelReply:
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
		return unparkCommand{Kind: unparkCommandApprove}, true
	case string(unparkCommandHelp):
		return unparkCommand{Kind: unparkCommandHelp}, true
	case string(unparkCommandDecision):
		decision := strings.TrimSpace(strings.Join(fields[2:], " "))
		if decision == "" {
			return unparkCommand{}, false
		}
		return unparkCommand{Kind: unparkCommandDecision, Decision: decision, Text: decisionText(body, decision)}, true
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

const unparkProseHintReply = "To start work, reply `/hive approve` (or `/hive decision A`, or `/hive decision <your instructions>` to record a decision). A plain reply acknowledges the issue but leaves it parked."

// unparkLabelDrivenReply answers `/hive approve`, `/hive decision` and
// `/hive help` on a repo with project.repo_policies[].label_driven set.
const unparkLabelDrivenReply = "This repository is label-driven: Hive leaves `needs-human` and `stage/045-needs-decision` to maintainers, so accept or un-park this issue with the repository's triage labels instead of `/hive approve` / `/hive decision`. No labels were changed."

func renderUnparkAcceptedReply(actor, decision string, needsHuman bool, outcome unparkNeedsHumanOutcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, unparkAcceptedReplyLead+"%s. Decision: %s\n\n`%s` is cleared when present and `%s` is applied; any `hold` label is left exactly as it was.",
		actor, decision, NeedsDecisionStageLabel, HumanAckLabel)
	switch {
	case !needsHuman:
	case !outcome.lift && outcome.applier == stageengine.NeedsHumanApplierPerson:
		fmt.Fprintf(&b, " `%s` stays (added by @%s): this issue is held for a person and remains out of the agent queue until a person removes that label.", issueNeedsHumanLabel, outcome.actor)
	case !outcome.lift:
		fmt.Fprintf(&b, " `%s` stays (Hive could not read who added it): this issue is held for a person and remains out of the agent queue until a person removes that label.", issueNeedsHumanLabel)
	case outcome.applier == stageengine.NeedsHumanApplierPerson:
		fmt.Fprintf(&b, " `%s` cleared (added by @%s): your command is the human input it waited for, so the issue returns to the agent queue; add `hold` to keep agents off it.", issueNeedsHumanLabel, outcome.actor)
	default:
		fmt.Fprintf(&b, " `%s` cleared: your command is the human input it waited for, so the issue returns to the agent queue; add `hold` to keep agents off it.", issueNeedsHumanLabel)
	}
	return b.String()
}

func renderUnparkHelpReply(issueBody string) string {
	return "**Maintainer commands**\n" + unparkCommandBullets(issueBody) + "\n" + maintainerCommandReference()
}

// unparkNoticeBody is the "What to reply" comment kept on every parked issue.
func unparkNoticeBody(issueBody string) string {
	return unparkNoticeMarker + "\n**What to reply**\n" + unparkCommandBullets(issueBody) +
		"\nIf what this issue waited on has been done (a merged fix, or an action taken outside this repository), a maintainer can reply `/fixed` to close it as completed; Hive clears its park labels.\n\n" +
		fmt.Sprintf("_Only a maintainer with write access can un-park; everything else is ignored. Full command reference: %s._", maintainerCommandsDocURL)
}

// unparkCommandBullets lists the commands, filled in with the options this
// issue offers when its body presents lettered ones.
func unparkCommandBullets(issueBody string) string {
	var b strings.Builder
	options := unparkOptionLabels(issueBody)
	if len(options) > 0 {
		fmt.Fprintf(&b, "- `/hive approve`: go with the recommendation (option %s)\n", options[0])
		for _, opt := range options[1:] {
			fmt.Fprintf(&b, "- `/hive decision %s`: go with option %s\n", opt, opt)
		}
	} else {
		fmt.Fprintln(&b, "- `/hive approve`: go with the recommendation")
		fmt.Fprintln(&b, "- `/hive decision <your instructions>`: go ahead, following your instructions")
	}
	fmt.Fprintln(&b, "- `/hive help`: show these again")
	return b.String()
}

func maintainerCommandReference() string {
	return strings.Join([]string{
		"Other commands:",
		"- `/fixed`: close an open issue after the reporter or a maintainer confirms the fix; on a parked issue a maintainer's `/fixed` also clears Hive's park labels.",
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
// starting "Option B:" or "- **C.**". Only A-F, in the order they appear, and
// each one once.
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

func unparkOptionLetter(line string) string {
	trimmed := strings.TrimLeft(strings.TrimSpace(line), "-*# \t")
	trimmed = strings.TrimPrefix(trimmed, "**")
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "option ") {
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

// ensureUnparkNoticeComment posts the "What to reply" block once per parked
// issue and edits it in place when the issue's options change, so a maintainer
// reading the bottom of the issue always sees the current commands.
func (c *Client) ensureUnparkNoticeComment(ctx context.Context, owner, repo string, number int, issueBody string, comments []*gh.IssueComment) error {
	desired := unparkNoticeBody(issueBody)
	for _, cm := range comments {
		if cm == nil || !strings.Contains(cm.GetBody(), unparkNoticeMarker) {
			continue
		}
		if cm.GetBody() == desired {
			return nil
		}
		if _, _, err := c.client.Issues.EditComment(ctx, owner, repo, cm.GetID(), &gh.IssueComment{Body: gh.Ptr(desired)}); err != nil {
			return fmt.Errorf("editing unpark notice on %s/%s#%d: %w", owner, repo, number, err)
		}
		return nil
	}
	created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(desired)})
	if err != nil {
		return fmt.Errorf("creating unpark notice on %s/%s#%d: %w", owner, repo, number, err)
	}
	c.learnSelfLogin(created)
	return nil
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

// closeParkedIssueAsFixed answers `/fixed` (alias `/close`) from a
// maintainer with write access on a parked issue (hivecommons/dibs#459):
// the hive's own non-stage park labels come off (`needs-human` and the
// retired decision spellings; on a label-driven repo only the stage label,
// which is the hive's whichever way the repo triages), the issue closes as
// completed, the Closed fact has the stage engine take every stage/* label
// off, and one marked reply says what happened. `hold` is never touched.
// The reporter-confirmation gate is overridden explicitly: a maintainer
// confirming the fix is the confirmation it asks for.
func (c *Client) closeParkedIssueAsFixed(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, labelDriven bool, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	actor := safeGetLogin(candidate.GetUser())
	labels := issueLabelNames(issue.Labels)
	var removed []string
	// needs-human lifts whoever applied it (stageengine.DecisionLiftsNeedsHuman),
	// except on a label-driven repo, whose lifecycle bot owns it along with
	// the retired park spellings: there only the hive's own comes off.
	for _, label := range append([]string{issueNeedsHumanLabel}, unparkRemovableLabels...) {
		if !labelPresent(labels, label) || stagelabels.IsStageLabel(label) {
			continue
		}
		if labelDriven {
			if label != issueNeedsHumanLabel || c.needsHumanOutcome(ctx, owner, repo, number, nil).applier != stageengine.NeedsHumanApplierHive {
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
	override := fmt.Sprintf("maintainer @%s confirmed the fix with /fixed", actor)
	if err := c.CloseIssue(ctx, owner+"/"+repo, number, IssueCloseOptions{OverrideReason: override, SuppressOverrideComment: true, StateReason: IssueStateReasonCompleted}); err != nil {
		return false, err
	}
	if err := c.StageFacts().Closed(ctx, c.IssueStageRef(owner+"/"+repo, number)); err != nil {
		if c.logger != nil {
			c.logger.Warn("unpark: stage labels not cleared after /fixed close", "repo", displayRepo, "issue", number, "error", err)
		}
	}
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkFixedReply(actor, note, removed)); err != nil {
		return false, err
	}
	event := IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: note, CommentURL: candidate.GetHTMLURL()}
	result.Closed = append(result.Closed, event)
	if audit != nil {
		audit(event)
	}
	if c.logger != nil {
		c.logger.Info("parked issue closed by maintainer /fixed", "repo", displayRepo, "issue", number, "actor", actor, "note", note)
	}
	return true, nil
}

func renderUnparkFixedReply(actor, note string, removed []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Closed as completed: @%s confirmed with `/fixed`", actor)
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
