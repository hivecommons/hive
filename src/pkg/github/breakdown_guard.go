package github

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Repeat-breakdown guard (hivecommons/hive#21062).
//
// An agent splits a parent issue by filing each child through the relay with
// `parent: N`. Nothing stopped a later kick from splitting the same parent
// again: the parent stays in the scanner's work list while its children are
// open, so a second session seven hours after the first filed a second set of
// children with the same scope, two of whose twins already had PRs open.
//
// The relay now refuses a child for a parent that already has OPEN children
// from an earlier breakdown. "Hive-filed" is read from what survives a
// restart: the `<!-- hive:parent ... -->` marker the relay writes into every
// child body, or the split-parent ledger entry it records after linking.
// "Earlier" is measured against the newest such open child: the children of
// one breakdown are filed by one session within minutes of each other, so a
// request written more than breakdownBatchWindow after the newest open child
// starts a new breakdown rather than continuing the current one. Measuring
// from the request's write time (not the relay's clock) keeps a child that
// sat in retry backoff part of the breakdown it was written for.
const breakdownBatchWindow = 30 * time.Minute

// Concurrent breakdowns (hivecommons/hive#22614). The batch window alone let
// two agents split one parent at the same time: the second agent's first
// child landed within the window of the first agent's newest child, so both
// sets passed as "the same breakdown". Membership in the current breakdown is
// now per filing agent, read from the split-parent ledger's agent or the
// child's attribution trailer: the breakdown belongs to the agent whose open
// child came first, and another agent's child is refused while it is open.
// A child with no recorded filer (written before either existed) belongs to
// no agent and never decides between two. And a parent another principal
// has claimed is not broken down by an agent that has no children of its own
// under it yet: the claim holder is the one working it.

// breakdownBlock is the repeat-breakdown guard's verdict on one child
// request. Open lists the open hive-filed children the refusal names; Holder
// is the other agent whose breakdown (or claim on the parent) the request
// would collide with, empty for the sequential #21062 case; ClaimHeld says
// Holder holds the parent's claim rather than its open children. Own reports
// that the requesting agent is continuing a breakdown of its own, which the
// parent-claim check leaves alone.
type breakdownBlock struct {
	Open      []ChildRef
	Holder    string
	ClaimHeld bool
	Own       bool
}

// Blocked reports whether the request must be refused.
func (b breakdownBlock) Blocked() bool {
	return len(b.Open) > 0 || b.ClaimHeld
}

// priorBreakdownChildren decides whether req, a child request for its
// parent, may be filed: it is refused when the parent's open hive-filed
// children come from an earlier breakdown, from another agent's breakdown in
// progress, or when another principal holds the parent's claim. requestedAt
// is when the request was written. An error reading the parent's sub-issues
// is returned for the caller to log; the guard then lets the request
// through. A failed claim lookup is logged and lets the request through too,
// like an unreadable sub-issue list: the guard never stalls a breakdown on a
// transient read.
func (c *Client) priorBreakdownChildren(ctx context.Context, req IssueRequest, requestedAt time.Time) (breakdownBlock, error) {
	if req.Parent <= 0 {
		return breakdownBlock{}, nil
	}
	parentRepo := c.crossRepoParent(req)
	if parentRepo == "" {
		parentRepo = strings.TrimSpace(req.Repo)
	}
	owner, name := c.splitRepo(parentRepo)
	parentFull := strings.ToLower(owner + "/" + name)
	refs, err := c.listSubIssues(ctx, owner, name, req.Parent)
	if err != nil {
		return breakdownBlock{}, fmt.Errorf("listing sub-issues of %s#%d: %w", parentFull, req.Parent, err)
	}
	ledger, _ := LoadSplitParents("")
	block := earlierBreakdownChildren(refs, ledger, parentFull, req.Parent, req.Agent, requestedAt)
	if block.Blocked() || block.Own {
		return block, nil
	}
	claim, found, cErr := c.prRequestTargetClaim(ctx, owner, name, req.Parent, time.Now())
	if cErr != nil {
		if c.logger != nil {
			c.logger.Warn("issue-request watcher: could not read the parent's claim; breakdown claim check skipped",
				slog.String("repo", parentFull), slog.Int("parent", req.Parent), slog.String("error", cErr.Error()))
		}
		return block, nil
	}
	if found && !c.isOwnTargetClaim(claim, req.Agent) {
		block.Holder = claim.Identity
		block.ClaimHeld = true
	}
	return block, nil
}

// earlierBreakdownChildren is priorBreakdownChildren's decision over the
// parent's sub-issue list. parentFull is the parent's lowercased
// "owner/name"; agent is the requesting agent. A child a person linked (no
// relay marker, no ledger entry) is not a breakdown and never blocks.
func earlierBreakdownChildren(refs []subIssueRef, ledger map[string]SplitParent, parentFull string, parent int, agent string, requestedAt time.Time) breakdownBlock {
	agent = strings.TrimSpace(agent)
	var open []ChildRef
	var newest time.Time
	// The earliest open child per known filing agent decides who owns the
	// breakdown in progress.
	var ownFirst, otherFirst time.Time
	var other string
	for _, r := range refs {
		if r.Number <= 0 || strings.EqualFold(r.State, "closed") {
			continue
		}
		childFull := r.repo()
		if childFull == "" {
			childFull = parentFull
		}
		if childFull == parentFull && r.Number == parent {
			continue
		}
		if !relayFiledChildOf(r.Body, ledger, childFull, r.Number, parentFull, parent) {
			continue
		}
		ref := ChildRef{Number: r.Number}
		if childFull != parentFull {
			ref.Repo = childFull
		}
		open = append(open, ref)
		if r.CreatedAt.After(newest) {
			newest = r.CreatedAt
		}
		filer := breakdownChildFiler(r.Body, ledger, childFull, r.Number)
		switch {
		case filer == "" || agent == "":
		case strings.EqualFold(filer, agent):
			if ownFirst.IsZero() || r.CreatedAt.Before(ownFirst) {
				ownFirst = r.CreatedAt
			}
		default:
			if other == "" || r.CreatedAt.Before(otherFirst) {
				other, otherFirst = filer, r.CreatedAt
			}
		}
	}
	if len(open) == 0 || newest.IsZero() {
		return breakdownBlock{}
	}
	sortChildRefs(open)
	if requestedAt.Sub(newest) > breakdownBatchWindow {
		// Sequential repeat (#21062): every open child is from an earlier
		// breakdown, whoever filed it.
		return breakdownBlock{Open: open}
	}
	own := !ownFirst.IsZero()
	if other != "" && (!own || otherFirst.Before(ownFirst)) {
		// Another agent's breakdown of this parent is in progress and began
		// first: this agent works its children instead of filing a second set.
		return breakdownBlock{Open: open, Holder: other}
	}
	return breakdownBlock{Own: own}
}

// breakdownChildFiler names the agent that filed a relay child: the
// split-parent ledger's agent, else the agent in the child's attribution
// trailer; "" when neither records it.
func breakdownChildFiler(body string, ledger map[string]SplitParent, childFull string, child int) string {
	if sp, ok := ledger[splitParentKey(childFull, child)]; ok {
		if a := strings.TrimSpace(sp.Agent); a != "" {
			return a
		}
	}
	return trailerAgent(body)
}

// relayFiledChildOf reports whether the relay filed childFull#child under
// parentFull#parent: its body carries the parent marker (a bare marker means
// the child's own repo), or the split-parent ledger records the link.
func relayFiledChildOf(body string, ledger map[string]SplitParent, childFull string, child int, parentFull string, parent int) bool {
	if mRepo, n := ParseParentMarkerRef(body); n == parent {
		if strings.EqualFold(mRepo, parentFull) || (mRepo == "" && childFull == parentFull) {
			return true
		}
	}
	sp, ok := ledger[splitParentKey(childFull, child)]
	if !ok || sp.Parent != parent {
		return false
	}
	if sp.ParentRepo == "" {
		return childFull == parentFull
	}
	return strings.EqualFold(sp.ParentRepo, parentFull)
}

// repeatBreakdownRefusal is the result text for a refused child. It names the
// open children so the agent works them instead of re-splitting the parent,
// and the other agents breaking it down now, when there are any.
func repeatBreakdownRefusal(parentRepo string, parent int, open []ChildRef, others ...string) string {
	names := make([]string, len(open))
	for i, r := range open {
		names[i] = r.String()
	}
	if len(others) > 0 {
		return fmt.Sprintf("not filed: %s#%d is being broken down by %s and its sub-issues %s are open; do not split it again. Work or comment on those sub-issues, or comment on the parent if that breakdown misses something",
			parentRepo, parent, strings.Join(others, ", "), strings.Join(names, ", "))
	}
	return fmt.Sprintf("not filed: %s#%d was already broken down and its sub-issues %s are still open; do not split it again. Work or comment on those sub-issues, or comment on the parent if the earlier breakdown missed something. If that breakdown is wrong, a maintainer closes its children first",
		parentRepo, parent, strings.Join(names, ", "))
}

// concurrentBreakdownRefusal is the result text for a child refused because
// another agent is breaking the same parent down, or holds its claim
// (hivecommons/hive#22614). It names that agent and any open children so the
// requesting agent works those instead of filing a second set.
func concurrentBreakdownRefusal(parentRepo string, parent int, b breakdownBlock) string {
	if b.ClaimHeld && len(b.Open) == 0 {
		return fmt.Sprintf("not filed: %s#%d is claimed by %s, who is working it; do not break it down. Pick other work, or comment on the parent if you found something its holder should know",
			parentRepo, parent, b.Holder)
	}
	names := make([]string, len(b.Open))
	for i, r := range b.Open {
		names[i] = r.String()
	}
	return fmt.Sprintf("not filed: %s is already breaking %s#%d down and its sub-issues %s are open; do not split it again. Work or comment on those sub-issues, or comment on the parent if that breakdown missed something",
		b.Holder, parentRepo, parent, strings.Join(names, ", "))
}

// breakdownClaimedRefusal is the result text for a child of a parent another
// principal has claimed: that principal owns the parent's breakdown.
func breakdownClaimedRefusal(parentRepo string, parent int, holder string) string {
	return fmt.Sprintf("not filed: %s#%d is already claimed by %s, who owns its breakdown; do not split it. Work its sub-issues once they are filed, or pick other work",
		parentRepo, parent, holder)
}
