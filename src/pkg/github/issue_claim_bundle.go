package github

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Claim-time correlation gate (hivecommons/hive#22416).
//
// Dispatch-time bundling (#22364) groups same-file children of one root into
// one work package, but only in a kick's rendered list: a lane that claimed a
// child directly, through `hive-open-issue claim`, bypassed it and
// implemented the child on its own while its siblings went to other lanes -
// the merge train the bundle exists to avoid. The hub installs an
// IssueClaimBundle (backed by the scheduler's ClaimWorkPackage) and a `claim`
// request consults it first: when the child's bundle is formable now, the
// claim lands on the family root instead, and the result tells the agent it
// holds the bundle. When nothing is formable - the root or the siblings are
// claimed, listed to someone else, or parked - the claim proceeds on the
// issue asked for: the gate holds work for the bundle, it never refuses it.
// The one claim it refuses is on a child the family's lease already covers -
// a correlated child of a root another holder claimed, or of a root with an
// open bundle PR: that child is held for the bundle, and its holder takes it
// as the bundle's delta (#22411), so a second lane cannot start it alone.

// ClaimBundle is the work package a claim covers.
type ClaimBundle struct {
	// Root is the family root the claim lands on: the one item claimed.
	Root int
	// Children are the bundled children, in implementation order.
	Children []int
	// Note is the instruction returned to the agent with the claim: what the
	// one claim covers, the one-PR rule and the order.
	Note string
	// HeldFor, when set, refuses the claim: the issue is a correlated child
	// held for another holder's bundle, and HeldFor says whose.
	HeldFor string
}

// IssueClaimBundle reports the work package a claim of repo#number by agent
// must take, or false when the issue is claimed as asked. Root equal to
// number means the claimed issue is itself a root that anchors the package.
type IssueClaimBundle func(ctx context.Context, repo string, number int, agent string) (ClaimBundle, bool)

// SetIssueClaimBundle installs the claim-time correlation gate. nil (the
// default) claims every issue as asked.
func (c *Client) SetIssueClaimBundle(fn IssueClaimBundle) {
	if c == nil {
		return
	}
	c.issueClaimBundle = fn
}

// claimBundleFor asks the installed gate about req's claim.
func (c *Client) claimBundleFor(ctx context.Context, req IssueRequest) (ClaimBundle, bool) {
	if c == nil || c.issueClaimBundle == nil || req.Number <= 0 {
		return ClaimBundle{}, false
	}
	bundle, ok := c.issueClaimBundle(ctx, req.Repo, req.Number, req.Agent)
	if !ok {
		return ClaimBundle{}, false
	}
	if bundle.HeldFor != "" {
		return bundle, true
	}
	if bundle.Root <= 0 || len(bundle.Children) == 0 {
		return ClaimBundle{}, false
	}
	return bundle, true
}

// claimBundleRoot claims the bundle's root for req's agent, through the same
// gates a `claim` request on the root itself passes: the claim-target gate
// (another principal's claim, another author's open PR) and the dispatch
// block (needs-human, decision parks, never-claim labels), then the ledger's
// atomic claim. Any refusal returns false with no error and nothing written,
// so the caller claims the child as asked. A transient failure returns the
// error so the request is retried whole.
func (c *Client) claimBundleRoot(ctx context.Context, req IssueRequest, bundle ClaimBundle, nowFn func() time.Time) (bool, error) {
	rootReq := req
	rootReq.Number = bundle.Root
	skip := func(why string) (bool, error) {
		c.logger.Info("issue-request watcher: work bundle not formable at claim, claiming the issue as asked",
			slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.Int("root", bundle.Root),
			slog.String("agent", req.Agent), slog.String("reason", why))
		return false, nil
	}
	refusal, blocked, err := c.issueRequestStartTargetBlock(ctx, rootReq, nowFn())
	if err != nil {
		return false, err
	}
	if blocked {
		return skip("root is held: " + refusal.why())
	}
	reason, err := c.IssueStartBlockReason(ctx, req.Repo, bundle.Root, req.Agent)
	if err != nil {
		return false, err
	}
	if reason != "" {
		return skip("root refused: " + reason)
	}
	if err := c.claimIssueForAgent(ctx, req.Repo, bundle.Root, req.Agent, nowFn); err != nil {
		var held *IssueClaimRefusalError
		if errors.As(err, &held) {
			if held.Holder != "" {
				return skip("root claimed by " + held.Holder)
			}
			return skip("root claim refused: " + held.Error())
		}
		return false, err
	}
	c.logger.Info("issue-request watcher: claim redirected to the work bundle's root",
		slog.String("repo", req.Repo), slog.Int("asked", req.Number), slog.Int("root", bundle.Root),
		slog.Any("children", bundle.Children), slog.String("agent", req.Agent))
	return true, nil
}
