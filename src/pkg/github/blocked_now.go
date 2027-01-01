package github

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Is this issue blocked, and by what (hivecommons/hive#29179).
//
// The `blocked` label only says "look for what it waits for". Whether the issue
// is blocked is read from GitHub each time somebody asks: it is while an item it
// names is open. Nothing remembers the answer, so a restart loses nothing, and a
// blocker that closes frees the issue at the next listing, before any sweep has
// taken the label off.

// blockedReadBudget bounds how many blocked issues have their comments read
// live in one repository's listing pass — fetchIssues gives each repository
// its own budget, like the cited-lines and person-comment budgets beside it,
// so an enumeration cycle across many repositories spends the bound per
// repository, not once for them all: the same bound the blocked sweep gives
// itself (blockedSweepCommentLookups), so a listing that asks every blocked
// issue costs no more than the sweep whose job it shares. A nil budget always
// allows the read (the claim gate and a webhook's row ask for one issue).
type blockedReadBudget struct{ spent int }

func (b *blockedReadBudget) allow() bool {
	if b == nil {
		return true
	}
	b.spent++
	return b.spent <= blockedSweepCommentLookups
}

// blockedNow returns why issue, which wears `blocked`, cannot be worked, in the
// words of the enumeration's filtered reason, or "" when nothing holds it. The
// claim gate asks it for one issue; the listing and a webhook's row ask
// blockedNowBudgeted through blockedRow. nativeOpen is GitHub's count of open
// "blocked by" links, -1 when unknown.
//
// What cannot be read is never "not blocked": then the answer is what the body
// says, or the bare `blocked`.
func (c *Client) blockedNow(ctx context.Context, repo string, issue *gh.Issue, nativeOpen int) string {
	reason, _ := c.blockedNowBudgeted(ctx, repo, issue, nativeOpen, nil)
	return reason
}

// blockedNowBudgeted is blockedNow with the listing pass's read budget, and
// also reports unread: a read the answer needed — the comments, a named
// blocker's state, the native links — failed (or the budget ended before
// it), so the reason is the body's or the bare `blocked` rather than
// GitHub's answer. A row carrying it must not overwrite the reason the stage
// record kept (keepRecordedBlockedReason): a transient 5xx, a secondary rate
// limit or a budget-exhaustion 403 is the #27631 bug's restart, fired by an
// API flap instead.
func (c *Client) blockedNowBudgeted(ctx context.Context, repo string, issue *gh.Issue, nativeOpen int, budget *blockedReadBudget) (reason string, unread bool) {
	body, number := issue.GetBody(), issue.GetNumber()
	said := blockedFilterReason(body)
	if c == nil || c.client == nil || !budget.allow() {
		return said, true
	}
	scan, err := c.blockedSweepComments(ctx, repo, number, time.Time{})
	if err != nil {
		return said, true
	}
	due, tracking := blockedRecheck(body)
	if scan.outside && !scan.outsideRecheck.IsZero() {
		due = scan.outsideRecheck
	}
	passed := !due.IsZero() && !blockedSweepNow().Before(due) && !tracking
	refs, _ := scan.namedBlockers(body)
	switch {
	case scan.artifact != "" && scan.artifactLanded, scan.outside && passed:
		return "", false
	case scan.artifact != "":
		return blockedArtifactReasonPrefix + scan.artifact, false
	case scan.owner:
		return blockedOwnerFilterReason(scan.ownerReason), false
	case scan.outside:
		return blockedOutsideFilterReason(blockedOutsideDated(scan.outsideReason, scan.outsideRecheck)), false
	case len(refs) > 0:
		// A comment names what it waits for; the loop below asks each one.
	case said != blockedFilterReasonPrefix:
		// The body waits for a date, an event, a file or a person.
		if _, owner := ParseBlockedOwnerReason(said); passed && !owner {
			return "", false
		}
		return said, false
	case nativeOpen == 0:
		return "", false
	default:
		owner, name := c.splitRepo(repo)
		links, err := c.fetchBlockedBy(ctx, owner, name, number)
		if nativeOpen < 0 && githubStatusError(err, http.StatusNotFound) {
			return "", false // a GitHub server without issue dependencies
		}
		if err != nil {
			return said, true
		}
		for _, link := range links {
			if link.State != "closed" {
				refs = append(refs, blockedOnRef{repo: link.Owner + "/" + link.Repo, number: link.Number, issue: true})
			}
		}
	}
	for _, ref := range refs {
		cur, holds, _, err := c.blockedOnRefState(ctx, blockedIssueTarget{repo: repo, number: number}, ref)
		if err != nil {
			// The blocker's state could not be read. The issue stays
			// blocked, but this pass cannot name what holds it as the
			// truth: the body's or bare reason, unread, so the record
			// keeps what it held rather than recording the named ref
			// as a wait a failed read never confirmed.
			return said, true
		}
		if holds {
			return blockedFilterReasonPrefix + " on " + cur.reasonRef(), false
		}
	}
	return "", false
}

// nativeBlockedOpen reads the listing's open-"blocked by" count for an
// issue. GitHub's payload carries the count only when it is nonzero, and
// the listing may be a cached snapshot, so an absent count is unknown
// (-1), never a zero to trust: the row then reads the links live, the same
// read the claim gate makes, instead of offering as work an issue that
// gained a native link the snapshot never counted.
func nativeBlockedOpen(counts map[int]int, number int) int {
	if n, ok := counts[number]; ok {
		return n
	}
	return -1
}

// blockedRow is the listed row of an issue blockedNow holds, or nil. rest is
// labels, without `blocked` when nothing holds the issue, so that everything
// reading the row agrees with the answer. budget bounds the pass's comment
// reads; nil always allows one.
func (c *Client) blockedRow(ctx context.Context, repo string, issue *gh.Issue, labels []string, nativeOpen int, budget *blockedReadBudget) (row *RepoWorkIssue, rest []string) {
	if !hasBlockedLabel(labels) {
		return nil, labels
	}
	reason, unread := c.blockedNowBudgeted(ctx, repo, issue, nativeOpen, budget)
	if reason == "" {
		return nil, withoutLabels(labels, []string{BlockedLabel})
	}
	work := c.workIssue(repo, issue, labels, "filtered", reason)
	work.BlockedUnread = unread
	// The row's facts carry a count of listed blockers; -1, which says the
	// count is unknown rather than zero, reads as none listed — every
	// reader of the row asks only whether any is.
	setBlockedRowFacts(&work, issue.GetBody(), max(nativeOpen, 0))
	return &work, labels
}

// keepRecordedBlockedReason returns the reason the stage record should carry
// for a blocked issue: reason, unless it is the bare `blocked` only because
// this pass could not read what the issue waits for (unread), and the record
// on disk still names it. The stage record is the one place a comment-held
// reason survives a failed read (stageTrackerBlockedReasonSource reads it
// back), and a pass that overwrote it with the bare label made the row ask
// "Blocked, and nobody recorded why" for a wait GitHub was merely not asked
// about (hivecommons/hive#27631, #29179). A bare reason from a pass that did
// read is the truth — the marker is gone — and it is recorded.
func keepRecordedBlockedReason(store *stagelabels.Store, key, reason string, unread bool) string {
	if !unread || !IsBareBlockedReason(reason) {
		return reason
	}
	if rec, ok := store.Get(key); ok && IsBlockedIssueReason(rec.Reason) && !IsBareBlockedReason(strings.TrimSpace(rec.Reason)) {
		return rec.Reason
	}
	return reason
}

// blocksNothing reports an open issue that cannot hold t: it does not exist, or
// it is t itself, t's parent or t's child. A parent closes only after its
// children, so either way both would wait for ever (hivecommons/hive#29166).
func (c *Client) blocksNothing(ctx context.Context, t blockedIssueTarget, ref blockedOnRef) (bool, error) {
	key := func(repo string, number int) string {
		owner, name := c.splitRepo(repo)
		return owner + "/" + name + "#" + strconv.Itoa(number)
	}
	self, blocker := key(t.repo, t.number), key(ref.repo, ref.number)
	if strings.EqualFold(self, blocker) {
		return true, nil
	}
	parent, found, err := c.issueParentOf(ctx, ref.repo, ref.number)
	if err != nil {
		return false, err
	}
	if !found || strings.EqualFold(parent, self) {
		return true, nil
	}
	parent, _, err = c.issueParentOf(ctx, t.repo, t.number)
	return strings.EqualFold(parent, blocker), err
}

// issueParentOf returns the parent of repo#number as "owner/repo#N", "" for
// none; found is false when the issue does not exist.
func (c *Client) issueParentOf(ctx context.Context, repo string, number int) (parent string, found bool, err error) {
	owner, name := c.splitRepo(repo)
	req, err := c.client.NewRequest(http.MethodGet, "repos/"+owner+"/"+name+"/issues/"+strconv.Itoa(number), nil)
	if err != nil {
		return "", false, err
	}
	var issue issueWithDependencies
	if _, err := c.client.Do(ctx, req, &issue); err != nil {
		if githubStatusError(err, http.StatusNotFound) || githubStatusError(err, http.StatusGone) {
			return "", false, nil
		}
		return "", false, err
	}
	return issueActivityParent(owner+"/"+name, issue.ParentIssueURL, issue.GetBody()), true, nil
}

// IsBareBlockedReason reports a blocked reason that names nothing: the label
// alone.
func IsBareBlockedReason(reason string) bool {
	return reason == blockedFilterReasonPrefix
}
