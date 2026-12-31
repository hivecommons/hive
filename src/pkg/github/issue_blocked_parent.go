package github

// A block on the issue's own parent (hivecommons/hive#29166).
//
// A decomposed issue is a sub-issue of its parent, and a parent closes only
// after every sub-issue has. A worker that reports such an issue blocked on
// the parent — "slice 1 is not merged yet" — means one part of the parent,
// but the marker names the whole: the sweep lifts the block when the named
// issue closes, the parent closes only after this issue does, and this issue
// is parked `blocked`, so each waits for the other forever (#28900 stayed
// blocked after the slice it needed merged in #28917).
//
// The block therefore ends differently when the blocker is the issue's own
// parent: once a pull request that belongs to the parent ("Refs #N", "Part of
// #N", a closing keyword — the same relation words parkRefersTo reads) has
// merged after the block began. While no such pull request has merged, the
// block stays: the part the worker meant has not landed.
//
// A contributor relay's verdict that names the parent has the same wait one
// step earlier: RecordVerdictBlocker would write a native GitHub "blocked by"
// link to it, and nothing lifts a native link until the parent closes. It
// writes the issue form of the blocked-on marker instead, which this sweep
// can end (verdict_blocker.go).

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// issueParentRef returns the issue repo#number is a sub-issue of: its parent's
// repository and number. GitHub's native link (parent_issue_url on the issue
// payload) is read first; a body parent marker (ParseParentMarkerRef) names a
// parent GitHub does not link natively. ok is false when the issue has no
// parent. The repository is the parent's full "owner/name".
func (c *Client) issueParentRef(ctx context.Context, repo string, number int) (parentRepo string, parent int, ok bool, err error) {
	owner, name := c.splitRepo(repo)
	path := fmt.Sprintf("repos/%s/%s/issues/%d", owner, name, number)
	req, reqErr := c.client.NewRequest(http.MethodGet, path, nil)
	if reqErr != nil {
		return "", 0, false, reqErr
	}
	var is issueWithDependencies
	if _, doErr := c.client.Do(ctx, req, &is); doErr != nil {
		return "", 0, false, doErr
	}
	ref := issueActivityParent(owner+"/"+name, is.ParentIssueURL, is.GetBody())
	pRepo, pNumber, found := splitParkRefKey(ref)
	if !found || pNumber <= 0 || strings.TrimSpace(pRepo) == "" {
		return "", 0, false, nil
	}
	return pRepo, pNumber, true, nil
}

// blockerIsOwnParent reports whether repo#number's own parent is the issue
// blockerRepo#blockerNumber names. A read failure is returned: guessing either
// way would either deadlock the issue or end a block that should hold.
func (c *Client) blockerIsOwnParent(ctx context.Context, repo string, number int, blockerRepo string, blockerNumber int) (bool, error) {
	parentRepo, parent, ok, err := c.issueParentRef(ctx, repo, number)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return parent == blockerNumber && strings.EqualFold(strings.TrimSpace(parentRepo), strings.TrimSpace(blockerRepo)), nil
}

// parentBelongingChanges lists the pull requests that belong to repo#number —
// their bodies refer to it with a relation word ("Refs #N", "Part of #N", …) —
// and that merged after start, oldest first. It reads the same timeline and
// the same relation the park re-check reads (parkRefsFromTimeline,
// parkRefersTo), so "belongs to the parent" means what those mean.
func (c *Client) parentBelongingChanges(ctx context.Context, repo string, number int, start time.Time) ([]parkChange, error) {
	owner, name := c.splitRepo(repo)
	events, err := c.listIssueTimelineAll(ctx, owner, name, number)
	if err != nil {
		return nil, err
	}
	return parkChanges(parkRefsFromTimeline(events), nil, owner+"/"+name, number, start), nil
}

// liftBlockedOnOwnParent ends a block whose blocker (blockerRepo#
// blockerNumber, still open) is the issue's own parent, once a pull request
// that belongs to the parent has merged after the block began. It reports
// whether the block ended (lifted) and whether the blocker is the issue's own
// parent (isParent), so the caller leaves the parent case entirely to this
// rule: while no such pull request has merged the block stays, and the caller
// must not apply its own cannot-hold checks (blocksNothing) to it. Every
// non-lift case — the blocker is not the parent, no such pull request has
// merged, a lookup failed — keeps the block, so the normal open-blocker path
// (wait for the parent to close) still applies. A blockerIsOwnParent lookup
// that fails reports isParent false, because the sweep could not tell: the
// caller's blocksNothing read then decides, and fails closed on its own error.
func (c *Client) liftBlockedOnOwnParent(ctx context.Context, t blockedIssueTarget, blockerRepo string, blockerNumber int, res *BlockedIssueResult, logger *slog.Logger) (lifted bool, isParent bool) {
	isParent, err := c.blockerIsOwnParent(ctx, t.repo, t.number, blockerRepo, blockerNumber)
	if err != nil {
		// The sweep cannot tell whether the blocker is the issue's own
		// parent. The block then stays exactly as it did before this lift
		// existed — the blocker is open, so the normal path keeps it — and
		// the next pass reads again. Not counted on res.Errors: the block's
		// state did not change, so nothing the sweep reports changed either.
		logger.Warn("blocked sweep: parent lookup failed; block kept", "repo", t.repo, "issue", t.number, "blocker", blockerRepo+"#"+strconv.Itoa(blockerNumber), "error", err)
		return false, false
	}
	if !isParent {
		return false, false
	}
	// When the block began: the label's own event. A label event GitHub does
	// not name leaves the start unknown, and every belonging pull request
	// counts — the alternative is a block nothing can end.
	applied, found, err := c.blockedLabelApplied(ctx, t.repo, t.number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: block start lookup failed; block on the parent kept", "repo", t.repo, "issue", t.number, "error", err)
		return false, true
	}
	start := applied.At
	if !found {
		start = time.Time{}
	}
	changes, err := c.parentBelongingChanges(ctx, blockerRepo, blockerNumber, start)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: parent timeline lookup failed; block kept", "repo", t.repo, "issue", t.number, "parent", blockerRepo+"#"+strconv.Itoa(blockerNumber), "error", err)
		return false, true
	}
	if len(changes) == 0 {
		return false, true
	}
	// parkChanges is oldest first: the newest merge is when the block was
	// answered, as a closed blocker's closing time is for another lift.
	c.noteBlockerClosedAt(t.repo, t.number, changes[len(changes)-1].at)
	if err := c.unblockIssue(ctx, t.repo, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: unblock failed", "repo", t.repo, "issue", t.number, "error", err)
		return false, true
	}
	ref := blockerRepo + "#" + strconv.Itoa(blockerNumber)
	c.postUnblockedNote(ctx, t.repo, t.number, blockedParentSettledNote(ref, changes, c.unblockAdmission(t.labels)), logger)
	res.Unblocked++
	logger.Info("blocked sweep: issue unblocked; a pull request belonging to its parent merged", "repo", t.repo, "issue", t.number, "parent", ref)
	return true, true
}

// blockedParentSettledNote is the note posted when a block on the issue's own
// parent is answered by a pull request that belongs to the parent merging.
// It names the parent right after "Unblocked: " so unblockAlreadyNoted
// recognises a repeat.
func blockedParentSettledNote(parent string, merged []parkChange, admission string) string {
	prs := make([]string, 0, len(merged))
	for _, ch := range merged {
		prs = append(prs, ch.ref)
	}
	lead := blockedUnblockedMarker + "\nUnblocked: " + parent + " is still open, but " + strings.Join(prs, ", ") + ", which belongs to it, merged after this block began; re-triaging."
	if admission != "" {
		return lead + " Unblocked (waiting for a maintainer to admit it): " + admission
	}
	return lead
}
