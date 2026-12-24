package automerge

import (
	"context"
	"errors"
	"fmt"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// A PR stacked on a person's PR head (hivecommons/hive#20635).
//
// Merging a PR whose base is the head branch of a PR a person opened writes
// its commits onto the person's branch, and a squash merge of the person's
// PR then ships them under the person's name. Every engine merge
// (executeMergeEffect) and every native-queue enqueue asks
// gatePersonPRBase first, reading the PR's base now rather than from the
// sweep's snapshot, since a PR can be retargeted while CI runs. The rule is
// the control-plane one (hgithub.Client.StackedOnPersonPRRefusal): a base
// that is the default branch, or the head of a hive or merge-method/merge
// PR, merges; a person stacking a PR on their own branch merges too. A
// failed read refuses (fail closed); the next sweep retries.

// personPRBaseTransport is the transport hook that applies the rule.
type personPRBaseTransport interface {
	StackedOnPersonPRRefusal(ctx context.Context, owner, repo string, pr *gh.PullRequest, sameAuthorOK bool) (string, error)
}

// Skip reasons for a merge the person's-PR base gate refused.
const (
	autoMergeReasonPersonPRBase           = "person-pr-base"
	autoMergeReasonPersonPRBaseUnreadable = "person-pr-base-unreadable"
)

// errPersonPRBase marks a gate refusal; errPersonPRBaseUnreadable marks a
// failed read. Both wrap the detail.
var (
	errPersonPRBase           = errors.New("merge refused: the PR is based on a person's PR branch")
	errPersonPRBaseUnreadable = errors.New("merge refused: could not confirm the PR's base is not a person's PR branch")
)

// personPRBaseCheck reads PR number and applies the rule. It is a variable
// only so this package's older tests, whose GitHub fakes predate the gate,
// can run without serving the reads; the gate's own tests restore it.
var personPRBaseCheck = func(ctx context.Context, c *Engine, owner, repo string, number int) (string, error) {
	t, ok := c.transport.(personPRBaseTransport)
	if !ok {
		return "", errors.New("the transport cannot check for a person's PR base")
	}
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:automerge_person_pr_base"), owner, repo, number)
	if err != nil {
		return "", err
	}
	return t.StackedOnPersonPRRefusal(ctx, owner, repo, pr, true)
}

// gatePersonPRBase refuses merging owner/repo#number when it is stacked on a
// person's PR head. A refusal or a failed read is an error that
// mergeGateSkipReason maps onto a skip reason.
func (c *Engine) gatePersonPRBase(ctx context.Context, owner, repo string, number int) error {
	if c == nil || c.gh == nil || number <= 0 {
		return nil
	}
	reason, err := personPRBaseCheck(ctx, c, owner, repo, number)
	if err != nil {
		c.warn("person's-PR base gate: read failed", "repo", owner+"/"+repo, "pr", number, "error", err)
		return fmt.Errorf("%w: %v", errPersonPRBaseUnreadable, err)
	}
	if reason == "" {
		return nil
	}
	// A deliberate policy refusal, repeated every sweep while the PR stays
	// stacked: INFO keeps it out of unclassified_error_repeated (#23830).
	c.info("person's-PR base gate: merge refused", "repo", owner+"/"+repo, "pr", number, "reason", reason)
	return fmt.Errorf("%w: %s", errPersonPRBase, reason)
}

// mergeGateSkipReason maps a refusal of the engine's last-word merge gates
// (the person's-PR base gate, then the open change-request gate) onto the
// sweep's skip reason. ok is false for any other error. A merge lane calls
// Engine.mergeGateRefusalReason instead, which refines a change request
// standing only on an older commit into re-review-requested
// (hivecommons/hive#26470).
func mergeGateSkipReason(err error) (reason string, ok bool) {
	if wait := preparationWaitReason(err); wait != "" {
		return wait, true // the merge train's stack no longer proves this merge
	}
	switch {
	case errors.Is(err, errPersonPRBaseUnreadable):
		return autoMergeReasonPersonPRBaseUnreadable, true
	case errors.Is(err, errPersonPRBase):
		return autoMergeReasonPersonPRBase, true
	}
	return changesRequestedSkipReason(err)
}
