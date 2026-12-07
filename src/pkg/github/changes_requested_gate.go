package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/reviewgate"
)

// Open change-request gate (hivecommons/hive#20067). Every hive path that
// approves a pull request, writes `lgtm` / `approved`, queues one or merges
// one asks GateChangesRequested first; the rules live in pkg/reviewgate.

// What a gated attempt was about to do, recorded as action= on the audit.
const (
	ChangesRequestedGateActionMerge   = "merge"
	ChangesRequestedGateActionApprove = "approve"
	ChangesRequestedGateActionLabel   = "label"
	ChangesRequestedGateActionEnqueue = "enqueue"
)

// ChangesRequestedGatePathIntegration is the audit path= of an integration
// execution promotion, which lands its members by a ref update.
const ChangesRequestedGatePathIntegration = "integration"

// AuditActionChangesRequestedGate records every gated attempt: outcome=
// blocked (an open change request stopped it), overridden (an operator's
// audited dashboard override let it through) or unreadable (the reviews
// could not be read, so the gate failed closed). Detail carries action=,
// path=, reviewers= and review_ids=, plus actor= and reason= on an override.
const AuditActionChangesRequestedGate = "changes-requested-gate"

// prowApprovedLabel is Prow's approve-plugin label.
const prowApprovedLabel = "approved"

// OpenChangeRequests returns repo#number's open change requests from
// reviewers with write access or above.
func (c *Client) OpenChangeRequests(ctx context.Context, repo string, number int) ([]reviewgate.Block, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	return openChangeRequestsCheck(WithRESTCaller(ctx, "hive:changes_requested_gate"), c.client, owner, name, number)
}

// openChangeRequestsCheck reads the open change requests. It is a variable
// only so this package's older tests, whose GitHub fakes predate the gate,
// can run without serving the review listing; the gate's own tests restore
// reviewgate.CheckGitHub.
var openChangeRequestsCheck = reviewgate.CheckGitHub

// GateChangesRequested returns nil when repo#number has no open change
// request from a writer, or when an operator's recorded override covers every
// one. Otherwise it returns a *reviewgate.BlockedError (errors.Is
// reviewgate.ErrChangesRequested). A failed review read also refuses: the
// gate fails closed. Every refusal and every override is logged and audited
// with the reviewer and the review ID.
func (c *Client) GateChangesRequested(ctx context.Context, repo string, number int, action, path string) error {
	return c.gateChangesRequested(ctx, repo, number, action, path, changesRequestedGateOptions{allowOverride: true})
}

// changesRequestedGateOptions shapes one gated attempt.
type changesRequestedGateOptions struct {
	// allowOverride honours an operator's recorded override. Paths that act
	// on an agent's own request (the label relay, the review swarm) never do.
	allowOverride bool
	// supersedesOwn drops the hive's own change requests: the approval about
	// to be posted from that identity is what supersedes them on GitHub.
	supersedesOwn bool
	// supersedesReviewer also drops the reviewer App's change requests. Only
	// the review relay posting as the reviewer sets it: that verdict is what
	// clears them (it dismisses them afterwards). An author-App approval,
	// such as a queue approval, never supersedes the reviewer's request.
	supersedesReviewer bool
}

func (c *Client) gateChangesRequested(ctx context.Context, repo string, number int, action, path string, opts changesRequestedGateOptions) error {
	if c == nil || c.client == nil || number <= 0 {
		return nil
	}
	owner, name := c.splitRepo(repo)
	full := owner + "/" + name
	blocks, err := c.OpenChangeRequests(ctx, full, number)
	if err != nil {
		c.RecordChangesRequestedGate(full, number, action, path, reviewgate.Decision{}, err)
		return &reviewgate.BlockedError{Repo: full, Number: number, Cause: err}
	}
	if opts.supersedesOwn {
		kept := blocks[:0]
		for _, b := range blocks {
			if c.IsHiveAuthorLogin(b.Reviewer) || c.isHiveAccount(&gh.User{Login: gh.Ptr(b.Reviewer)}) {
				continue
			}
			if opts.supersedesReviewer && c.isReviewerLogin(b.Reviewer) {
				continue
			}
			kept = append(kept, b)
		}
		blocks = kept
	}
	d := reviewgate.Decision{Blocks: blocks}
	if opts.allowOverride {
		d = reviewgate.Decide(full, number, blocks)
	}
	if len(d.Blocks) == 0 {
		return nil
	}
	c.RecordChangesRequestedGate(full, number, action, path, d, nil)
	if d.Allowed() {
		return nil
	}
	return &reviewgate.BlockedError{Repo: full, Number: number, Blocks: d.Blocks}
}

// RecordChangesRequestedGate logs and audits one gated attempt. The
// automerge engine, which reads reviews through its own client, records
// through it too so every path lands on the same audit action.
func (c *Client) RecordChangesRequestedGate(repo string, number int, action, path string, d reviewgate.Decision, cause error) {
	if c == nil {
		return
	}
	outcome := reviewgate.OutcomeBlocked
	switch {
	case cause != nil:
		outcome = reviewgate.OutcomeUnreadable
	case d.Overridden:
		outcome = reviewgate.OutcomeOverridden
	}
	extra := []string{
		"outcome", outcome,
		"action", action,
		"path", path,
		"reviewers", reviewgate.Reviewers(d.Blocks),
		"review_ids", reviewgate.ReviewIDs(d.Blocks),
	}
	if d.Overridden {
		extra = append(extra, "actor", d.Override.Actor, "reason", d.Override.Reason)
	}
	if cause != nil {
		extra = append(extra, "error", cause.Error())
	}
	c.recordWriteAudit(AuditActionChangesRequestedGate, InvocationMeta{Agent: AttributionAgentGovernor},
		WriteTarget{Repo: repo, Number: number}, extra...)
	if c.logger == nil {
		return
	}
	args := []any{"repo", repo, "pr", number, "action", action, "path", path, "outcome", outcome,
		"reviewers", reviewgate.Reviewers(d.Blocks), "review_ids", reviewgate.ReviewIDs(d.Blocks)}
	switch outcome {
	case reviewgate.OutcomeOverridden:
		c.logger.Warn("open change request overridden by operator decision", append(args, "actor", d.Override.Actor, "reason", d.Override.Reason)...)
	case reviewgate.OutcomeUnreadable:
		c.logger.Warn("could not read reviews; refusing to approve, label or merge", append(args, "error", cause)...)
	default:
		c.logger.Warn("open change request blocks hive approval, label or merge", args...)
	}
}

// approvalLabels reports whether labels include one that approves a PR for
// merging: the configured auto-merge label, Prow's `lgtm` or `approved`.
func (c *Client) approvalLabels(labels []string) bool {
	queue := c.AutoMergeLabel()
	for _, l := range labels {
		l = strings.TrimSpace(l)
		if strings.EqualFold(l, queue) || strings.EqualFold(l, prowLgtmLabel) || strings.EqualFold(l, prowApprovedLabel) {
			return true
		}
	}
	return false
}

// ErrSentinelAlertBlocksApproval matches (errors.Is) the refusal returned
// when the configured sentinel alert label blocks a Hive approval or an
// approval-label write. It is a deliberate, expected refusal rather than a
// runtime failure: callers that retry every pass treat it as a skip.
var ErrSentinelAlertBlocksApproval = errors.New("sentinel alert label blocks Hive approval and auto-merge")

// sentinelBlockedApprovalError keeps the "<label> label blocks Hive approval
// and auto-merge" message while matching ErrSentinelAlertBlocksApproval.
type sentinelBlockedApprovalError struct{ label string }

func (e sentinelBlockedApprovalError) Error() string {
	return e.label + " label blocks Hive approval and auto-merge"
}

func (e sentinelBlockedApprovalError) Is(target error) bool {
	return target == ErrSentinelAlertBlocksApproval
}

// GateApprovalLabels runs the gate when labels include an approval label
// (see approvalLabels) and is a no-op otherwise. The GitHub forge adapter's
// label writer calls it so the agents' label relay is gated as well.
func (c *Client) GateApprovalLabels(ctx context.Context, repo string, number int, labels []string) error {
	if c == nil || !c.approvalLabels(labels) {
		return nil
	}
	return c.gateApprovalLabelWriteWith(ctx, repo, number, changesRequestedGateOptions{})
}

// gateApprovalLabelWrite is what an `lgtm` / `approved` write must clear:
// the configured sentinel alert label (the same block QueuePRAutoMerge and
// the review swarm's approval apply; an operator's dashboard Approve is the
// path that acknowledges it) and an open change request. Writing either
// label hands the PR to Tide, which does not know about either.
func (c *Client) gateApprovalLabelWrite(ctx context.Context, repo string, number int) error {
	return c.gateApprovalLabelWriteWith(ctx, repo, number, changesRequestedGateOptions{allowOverride: true})
}

// gateApprovalLabelWriteWith is gateApprovalLabelWrite with the gate's
// options: the agents' label relay never honours an operator override.
func (c *Client) gateApprovalLabelWriteWith(ctx context.Context, repo string, number int, opts changesRequestedGateOptions) error {
	if c == nil || c.client == nil || number <= 0 {
		return nil
	}
	owner, name := c.splitRepo(repo)
	full := owner + "/" + name
	if c.sentinelAlertLabel() != "" {
		issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:approval_label_sentinel"), owner, name, number)
		if err != nil {
			return fmt.Errorf("approval label on %s#%d: reading labels for the sentinel check: %w", full, number, err)
		}
		if blocked := c.sentinelBlockedLabel(labelNames(issue.Labels)); blocked != "" {
			c.recordWriteAudit(AuditActionSentinelBlockedApproval, InvocationMeta{Agent: AttributionAgentGovernor},
				WriteTarget{Repo: full, Number: number}, "path", PRAuditPathRelay, "label", blocked)
			return fmt.Errorf("approval label on %s#%d: %w", full, number, sentinelBlockedApprovalError{label: blocked})
		}
	}
	return c.gateChangesRequested(ctx, full, number, ChangesRequestedGateActionLabel, PRAuditPathRelay, opts)
}

// The dashboard reaches the gate through pkg/github only (its import
// ratchet), so the pieces its operator-override path needs are re-exported.

// ChangeRequestBlock is one open change request (reviewgate.Block).
type ChangeRequestBlock = reviewgate.Block

// DescribeChangeRequests renders blocks as "alice (review 12), ...".
func DescribeChangeRequests(blocks []ChangeRequestBlock) string { return reviewgate.Describe(blocks) }

// ChangeRequestReviewers lists the blocks' reviewers for audit detail.
func ChangeRequestReviewers(blocks []ChangeRequestBlock) string { return reviewgate.Reviewers(blocks) }

// ChangeRequestReviewIDs lists the blocks' review IDs for audit detail.
func ChangeRequestReviewIDs(blocks []ChangeRequestBlock) string { return reviewgate.ReviewIDs(blocks) }

// RecordChangesRequestedOverride records an operator's audited override of
// exactly these open change requests (reviewgate.RecordOverride).
func RecordChangesRequestedOverride(repo string, number int, actor, reason string, blocks []ChangeRequestBlock) error {
	_, err := reviewgate.RecordOverride(repo, number, actor, reason, blocks)
	return err
}

// ClearChangesRequestedOverride drops any override for repo#number.
func ClearChangesRequestedOverride(repo string, number int) { reviewgate.ClearOverride(repo, number) }
