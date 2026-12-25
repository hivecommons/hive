package github

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
)

// Re-checking backlog findings on re-review (hivecommons/hive#23071). An
// item blocked on the PR it was filed from is listed in that PR's review
// prompt (PullRequest.BlockedBacklog), and the reviewer reports it fixed or
// still present at the reviewed head (PerspectiveReport.BacklogRechecks). A
// fixed report is noted on the item and recorded on its ledger entry with
// the head the relay posted the review on (never a head the reviewer
// supplied); when the PR merges at that same head,
// ReconcileReviewBacklogBlocks closes the item as completed even if its
// file is still on the base. A mark is good for one head only: a
// still-present report clears it, and so does any review of a later head
// that does not report the item fixed again, so an item must be
// re-confirmed after every push. A PR that merges at a head other than the
// marked one, and an item never reported fixed, go through the merge-time
// file-or-symbol self-check as before. Nothing
// closes before the PR merges, and a PR closed unmerged unblocks the item
// for re-triage exactly as it did.

// reviewBacklogFixedMarker tags the note posted on an item the re-review
// reported fixed; it carries the head so each head notes an item once.
const reviewBacklogFixedMarker = "<!-- hive:review-backlog-fixed "

// reviewBacklogFixedNoteMax bounds the reviewer's line quoted on the item.
const reviewBacklogFixedNoteMax = 400

// ReviewBacklogBlockedItems reads the backlog ledger once and returns a
// lookup of the items still blocked on a PR, for the review prompt. A ledger
// that cannot be read yields a lookup that returns nothing: the prompt then
// says nothing about backlog items, as before.
func ReviewBacklogBlockedItems() func(repo string, pr int) []review.BacklogItem {
	reviewBacklogLedgerMu.Lock()
	ledger, err := loadReviewBacklog("")
	reviewBacklogLedgerMu.Unlock()
	if err != nil || ledger == nil {
		return func(string, int) []review.BacklogItem { return nil }
	}
	index := map[string][]review.BacklogItem{}
	for repo, fps := range ledger.Fingerprints {
		for fp, rec := range fps {
			if rec.BlockState != reviewBacklogBlockBlocked || rec.BlockedOnPR <= 0 {
				continue
			}
			key := reviewBacklogRepoKey(repo) + "#" + strconv.Itoa(rec.BlockedOnPR)
			index[key] = append(index[key], review.BacklogItem{
				Number:      rec.ItemNumber,
				Key:         rec.ItemKey,
				Fingerprint: fp,
				File:        rec.File,
				Title:       rec.Title,
			})
		}
	}
	for _, items := range index {
		sort.Slice(items, func(i, j int) bool { return items[i].Fingerprint < items[j].Fingerprint })
	}
	return func(repo string, pr int) []review.BacklogItem {
		return index[reviewBacklogRepoKey(repo)+"#"+strconv.Itoa(pr)]
	}
}

// reviewBacklogRecheckCalls folds every report's backlog_rechecks into one
// call per fingerprint (or, when a recheck names no fingerprint, per item
// number). A still-present call from any report wins over a fixed one: one
// reviewer that still sees the finding is enough to keep the item open. A
// fixed call counts only from a report that names no head or names head,
// the head the review was posted on: a report about another head is no
// evidence about this one.
func reviewBacklogRecheckCalls(reports []review.PerspectiveReport, head string) (byFP map[string]review.BacklogRecheck, byItem map[int]review.BacklogRecheck) {
	byFP, byItem = map[string]review.BacklogRecheck{}, map[int]review.BacklogRecheck{}
	fold := func(prev review.BacklogRecheck, seen bool, rc review.BacklogRecheck) review.BacklogRecheck {
		if !seen || rc.Status == review.BacklogRecheckStillPresent {
			return rc
		}
		return prev
	}
	for _, r := range reports {
		reportHead := strings.TrimSpace(r.HeadSHA)
		atHead := head != "" && (reportHead == "" || strings.EqualFold(reportHead, head))
		for _, rc := range r.BacklogRechecks {
			rc.Status = strings.ToLower(strings.TrimSpace(rc.Status))
			if rc.Status != review.BacklogRecheckFixed && rc.Status != review.BacklogRecheckStillPresent {
				continue
			}
			if rc.Status == review.BacklogRecheckFixed && !atHead {
				continue
			}
			rc.Fingerprint = strings.TrimSpace(rc.Fingerprint)
			switch {
			case rc.Fingerprint != "":
				prev, seen := byFP[rc.Fingerprint]
				byFP[rc.Fingerprint] = fold(prev, seen, rc)
			case rc.Item > 0:
				prev, seen := byItem[rc.Item]
				byItem[rc.Item] = fold(prev, seen, rc)
			}
		}
	}
	return byFP, byItem
}

// recordReviewBacklogRechecks applies the accepted reports' backlog
// re-checks to the items blocked on req's PR. posted is the review the relay
// just created: its commit is the head the re-check is about. Without one
// the PR's current head is read. Failures are logged: the review itself is
// already recorded, and an item whose note could not be posted is left
// unmarked so the next review of the PR tries again.
//
// A fixed mark from an earlier head is cleared whenever this review does
// not report the item fixed at its own head, including when it reports no
// re-checks at all: the item was listed again at the new head, and only a
// fresh fixed call there may keep it.
//
// A fixed call that names only an item number counts only when one finding
// listed for this PR is filed in that item. When several share it, the call
// does not say which one was fixed, and marking them all would close the
// item on merge with findings still open (hivecommons/hive#26900). A
// still-present call by item number applies to every finding in the item, and
// wins over a fixed call under a finding's own fingerprint.
func (c *Client) recordReviewBacklogRechecks(ctx context.Context, req ReviewRequest, reports []review.PerspectiveReport, posted *gh.PullRequestReview, now time.Time) {
	reviewBacklogLedgerMu.Lock()
	defer reviewBacklogLedgerMu.Unlock()
	ledger, err := loadReviewBacklog("")
	if err != nil {
		c.logger.Warn("review backlog: re-check not recorded, ledger unreadable",
			slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
		return
	}
	repoKey := reviewBacklogRepoKey(req.Repo)
	fps := make([]string, 0, len(ledger.Fingerprints[repoKey]))
	for fp, rec := range ledger.Fingerprints[repoKey] {
		if rec.BlockState == reviewBacklogBlockBlocked && rec.BlockedOnPR == req.Number {
			fps = append(fps, fp)
		}
	}
	if len(fps) == 0 {
		return
	}
	sort.Strings(fps)
	findingsInItem := map[int]int{}
	for _, fp := range fps {
		findingsInItem[ledger.Fingerprints[repoKey][fp].ItemNumber]++
	}
	head := c.reviewBacklogRecheckHead(ctx, req, posted)
	byFP, byItem := reviewBacklogRecheckCalls(reports, head)
	routing, _ := c.reviewBacklogRoutingConfig()
	sink, _ := c.reviewBacklogTarget(routing)
	changed := false
	for _, fp := range fps {
		rec := ledger.Fingerprints[repoKey][fp]
		call, ok := byFP[fp]
		if !ok && rec.ItemNumber > 0 {
			call, ok = byItem[rec.ItemNumber]
			if ok && call.Status == review.BacklogRecheckFixed && findingsInItem[rec.ItemNumber] > 1 {
				c.logger.Info("review backlog: fixed re-check ignored, it names an item holding several findings and no fingerprint",
					slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.Int("item", rec.ItemNumber), slog.String("fingerprint", fp))
				ok = false
			}
		} else if byItem[rec.ItemNumber].Status == review.BacklogRecheckStillPresent {
			call = byItem[rec.ItemNumber]
		}
		fixedHere := ok && call.Status == review.BacklogRecheckFixed
		switch {
		case fixedHere && strings.EqualFold(rec.FixedAtHead, head):
			continue
		case fixedHere:
			if sink.Destination() != rec.Destination {
				if rec.FixedAtHead == "" {
					continue
				}
				rec.FixedAtHead, rec.FixedNote = "", ""
				break
			}
			note := reviewBacklogFixedQuote(call.Note)
			if err := sink.AppendToItem(ctx, req.Repo, rec.ref(), reviewBacklogFixedComment(req.Repo, req.Number, head, note)); err != nil {
				c.logger.Warn("review backlog: fixed note not posted; item left unmarked",
					slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("item", rec.ItemKey), slog.String("error", err.Error()))
				if rec.FixedAtHead == "" {
					continue
				}
				rec.FixedAtHead, rec.FixedNote = "", ""
				break
			}
			rec.FixedAtHead, rec.FixedNote = head, note
		case rec.FixedAtHead != "":
			// Reported still present, or not re-confirmed at this head.
			rec.FixedAtHead, rec.FixedNote = "", ""
		default:
			continue
		}
		rec.UpdatedAt = now.UTC()
		ledger.Fingerprints[repoKey][fp] = rec
		changed = true
	}
	if changed {
		if err := ledger.save("", now); err != nil {
			c.logger.Warn("review backlog: re-check not saved",
				slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
		}
	}
}

// reviewBacklogRecheckHead is the head a re-check is about: the commit the
// relay's posted review is on, else the PR's head now. Both come from
// GitHub, not from the reviewer's report. "" when neither can be read; no
// fixed call is accepted then, and any earlier mark is cleared.
func (c *Client) reviewBacklogRecheckHead(ctx context.Context, req ReviewRequest, posted *gh.PullRequestReview) string {
	if head := strings.TrimSpace(posted.GetCommitID()); head != "" {
		return head
	}
	if c.client == nil {
		return ""
	}
	owner, name := c.splitRepo(req.Repo)
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, req.Number)
	if err != nil {
		c.logger.Warn("review backlog: re-check head unreadable; fixed calls ignored",
			slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
		return ""
	}
	return strings.TrimSpace(pr.GetHead().GetSHA())
}

// reviewBacklogFixedQuote is the reviewer's line made safe to quote: one
// line, bounded, and unable to open an HTML comment that a sweep would read
// as one of the hive's markers.
func reviewBacklogFixedQuote(note string) string {
	note = strings.Join(strings.Fields(note), " ")
	note = strings.ReplaceAll(note, "<!--", "&lt;!--")
	if r := []rune(note); len(r) > reviewBacklogFixedNoteMax {
		note = string(r[:reviewBacklogFixedNoteMax]) + "…"
	}
	return note
}

// reviewBacklogFixedComment is the note on an item the re-review of its PR
// reported fixed.
func reviewBacklogFixedComment(repo string, pr int, head, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s -->\nReported fixed at %s: the re-review of %s#%d at that head found this finding fixed in the PR.", reviewBacklogFixedMarker, head, reviewBacklogShortHead(head), repo, pr)
	if note != "" {
		fmt.Fprintf(&b, "\n\n> %s", note)
	}
	fmt.Fprintf(&b, "\n\nWhen #%d merges the hive closes this item as completed. If a later review finds it still present, or the PR closes without merging, the item stays open as before.", pr)
	return b.String()
}

func reviewBacklogShortHead(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// reviewBacklogCloseReportedFixed closes an item a re-review of its merged
// PR reported fixed at mergedHead, the head the PR merged at. It reports
// false, and the caller falls through to the file-or-symbol self-check,
// when the item was never reported fixed, was reported fixed at another
// head, or the sink cannot close. A person's recorded decision naming the
// item (reviewBacklogOwnerKeepsOpen) keeps it open: that decision is
// returned and nothing is closed.
func (c *Client) reviewBacklogCloseReportedFixed(ctx context.Context, sink ReviewBacklogSink, repo string, rec reviewBacklogFingerprintRecord, mergedHead string, logger *slog.Logger) (bool, *reviewBacklogOwnerDecision, error) {
	head := strings.TrimSpace(rec.FixedAtHead)
	if head == "" || !strings.EqualFold(head, strings.TrimSpace(mergedHead)) {
		return false, nil, nil
	}
	closer, can := sink.(ReviewBacklogCloser)
	if !can {
		return false, nil, nil
	}
	if kept, err := c.reviewBacklogOwnerKeepsOpen(ctx, repo, rec); err != nil || kept != nil {
		return false, kept, err
	}
	note := fmt.Sprintf("%s\nClosed as completed: %s#%d merged, and its review at %s reported this finding fixed in that PR. Reopen if it still applies.", blockedUnblockedMarker, repo, rec.BlockedOnPR, reviewBacklogShortHead(head))
	if err := closer.CloseItem(ctx, repo, rec.ref(), note); err != nil {
		return false, nil, err
	}
	if rec.ItemNumber > 0 {
		c.recordWriteAudit(AuditActionReviewBacklogIssueClosed, hiveWriteMeta(),
			WriteTarget{Repo: repo, Number: rec.ItemNumber},
			"pr", strconv.Itoa(rec.BlockedOnPR),
			"why", "reported fixed at "+head)
	}
	if logger != nil {
		logger.Info("review backlog block sweep: finding reported fixed by the PR's review, item closed", "item", rec.ItemKey, "pr", repo+"#"+strconv.Itoa(rec.BlockedOnPR), "head", head)
	}
	return true, nil, nil
}

// reviewBacklogSharedItemPending reports whether another finding filed in
// rec's item is still unresolved, so closing the item would drop it. A
// finding counts as resolved when its own record is closed, or when a
// re-review reported it fixed at mergedHead, the head the PR merged at ("" when
// no fixed mark applies). A finding folded into the item later has no
// BlockedOnPR and is skipped: closing the item files it again on its own
// (review_backlog_split.go).
func reviewBacklogSharedItemPending(records map[string]reviewBacklogFingerprintRecord, fp string, rec reviewBacklogFingerprintRecord, mergedHead string) bool {
	if rec.ItemID == "" {
		return false
	}
	mergedHead = strings.TrimSpace(mergedHead)
	for other, o := range records {
		if other == fp || o.Destination != rec.Destination || o.ItemID != rec.ItemID || o.BlockedOnPR <= 0 {
			continue
		}
		if o.BlockState == reviewBacklogBlockClosed {
			continue
		}
		if mergedHead != "" && strings.EqualFold(strings.TrimSpace(o.FixedAtHead), mergedHead) {
			continue
		}
		return true
	}
	return false
}
