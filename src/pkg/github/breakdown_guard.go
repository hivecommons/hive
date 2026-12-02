package github

import (
	"context"
	"fmt"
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

// priorBreakdownChildren returns the open, hive-filed children of req's
// parent when they come from an earlier breakdown than the one req belongs
// to, sorted; nil when req may be filed. requestedAt is when the request was
// written. An error reading the parent's sub-issues is returned for the
// caller to log; the guard then lets the request through.
func (c *Client) priorBreakdownChildren(ctx context.Context, req IssueRequest, requestedAt time.Time) ([]ChildRef, error) {
	if req.Parent <= 0 {
		return nil, nil
	}
	parentRepo := c.crossRepoParent(req)
	if parentRepo == "" {
		parentRepo = strings.TrimSpace(req.Repo)
	}
	owner, name := c.splitRepo(parentRepo)
	parentFull := strings.ToLower(owner + "/" + name)
	refs, err := c.listSubIssues(ctx, owner, name, req.Parent)
	if err != nil {
		return nil, fmt.Errorf("listing sub-issues of %s#%d: %w", parentFull, req.Parent, err)
	}
	ledger, _ := LoadSplitParents("")
	return earlierBreakdownChildren(refs, ledger, parentFull, req.Parent, requestedAt), nil
}

// earlierBreakdownChildren is priorBreakdownChildren's decision over the
// parent's sub-issue list. parentFull is the parent's lowercased
// "owner/name". A child a person linked (no relay marker, no ledger entry)
// is not a breakdown and never blocks.
func earlierBreakdownChildren(refs []subIssueRef, ledger map[string]SplitParent, parentFull string, parent int, requestedAt time.Time) []ChildRef {
	var open []ChildRef
	var newest time.Time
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
	}
	if len(open) == 0 || newest.IsZero() || requestedAt.Sub(newest) <= breakdownBatchWindow {
		return nil
	}
	sortChildRefs(open)
	return open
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
// open children so the agent works them instead of re-splitting the parent.
func repeatBreakdownRefusal(parentRepo string, parent int, open []ChildRef) string {
	names := make([]string, len(open))
	for i, r := range open {
		names[i] = r.String()
	}
	return fmt.Sprintf("not filed: %s#%d was already broken down and its sub-issues %s are still open; do not split it again. Work or comment on those sub-issues, or comment on the parent if the earlier breakdown missed something. If that breakdown is wrong, a maintainer closes its children first",
		parentRepo, parent, strings.Join(names, ", "))
}
