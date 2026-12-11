package github

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// Re-checking backlog findings on re-review (hivecommons/hive#23071). An
// item blocked on the PR it was filed from is listed in that PR's review
// prompt (PullRequest.BlockedBacklog), and the reviewer reports it fixed or
// still present at the reviewed head (PerspectiveReport.BacklogRechecks). A
// fixed report is noted on the item and recorded on its ledger entry; when
// the PR merges, ReconcileReviewBacklogBlocks closes the item as completed
// even if its file is still on the base. A still-present report clears the
// mark. An item no report mentions keeps whatever it had, and an item never
// reported fixed goes through the merge-time self-check as before. Nothing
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
// reviewer that still sees the finding is enough to keep the item open.
func reviewBacklogRecheckCalls(reports []review.PerspectiveReport) (byFP map[string]review.BacklogRecheck, byItem map[int]review.BacklogRecheck) {
	byFP, byItem = map[string]review.BacklogRecheck{}, map[int]review.BacklogRecheck{}
	fold := func(prev review.BacklogRecheck, seen bool, rc review.BacklogRecheck) review.BacklogRecheck {
		if !seen || rc.Status == review.BacklogRecheckStillPresent {
			return rc
		}
		return prev
	}
	for _, r := range reports {
		for _, rc := range r.BacklogRechecks {
			rc.Status = strings.ToLower(strings.TrimSpace(rc.Status))
			if rc.Status != review.BacklogRecheckFixed && rc.Status != review.BacklogRecheckStillPresent {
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
// re-checks to the items blocked on req's PR. Failures are logged: the
// review itself is already recorded, and an item whose note could not be
// posted is left unmarked so the next review of the PR tries again.
func (c *Client) recordReviewBacklogRechecks(ctx context.Context, req ReviewRequest, reports []review.PerspectiveReport, now time.Time) {
	byFP, byItem := reviewBacklogRecheckCalls(reports)
	if len(byFP) == 0 && len(byItem) == 0 {
		return
	}
	head := reqHeadSHAFromReports(reports)
	routing, _ := c.reviewBacklogRoutingConfig()
	sink, _ := c.reviewBacklogTarget(routing)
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
	for fp := range ledger.Fingerprints[repoKey] {
		fps = append(fps, fp)
	}
	sort.Strings(fps)
	changed := false
	for _, fp := range fps {
		rec := ledger.Fingerprints[repoKey][fp]
		if rec.BlockState != reviewBacklogBlockBlocked || rec.BlockedOnPR != req.Number {
			continue
		}
		call, ok := byFP[fp]
		if !ok && rec.ItemNumber > 0 {
			call, ok = byItem[rec.ItemNumber]
		}
		if !ok {
			continue
		}
		switch call.Status {
		case review.BacklogRecheckStillPresent:
			if rec.FixedAtHead == "" {
				continue
			}
			rec.FixedAtHead, rec.FixedNote = "", ""
		case review.BacklogRecheckFixed:
			if head == "" || rec.FixedAtHead == head {
				continue
			}
			if sink.Destination() != rec.Destination {
				continue
			}
			note := reviewBacklogFixedQuote(call.Note)
			if err := sink.AppendToItem(ctx, req.Repo, rec.ref(), reviewBacklogFixedComment(req.Repo, req.Number, head, note)); err != nil {
				c.logger.Warn("review backlog: fixed note not posted; item left unmarked",
					slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("item", rec.ItemKey), slog.String("error", err.Error()))
				continue
			}
			rec.FixedAtHead, rec.FixedNote = head, note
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
// PR reported fixed. It reports false, and the caller falls through to the
// file-or-symbol self-check, when the item was never reported fixed or the
// sink cannot close.
func (c *Client) reviewBacklogCloseReportedFixed(ctx context.Context, sink ReviewBacklogSink, repo string, rec reviewBacklogFingerprintRecord, logger *slog.Logger) (bool, error) {
	head := strings.TrimSpace(rec.FixedAtHead)
	if head == "" {
		return false, nil
	}
	closer, can := sink.(ReviewBacklogCloser)
	if !can {
		return false, nil
	}
	note := fmt.Sprintf("%s\nClosed as completed: %s#%d merged, and its review at %s reported this finding fixed in that PR. Reopen if it still applies.", blockedUnblockedMarker, repo, rec.BlockedOnPR, reviewBacklogShortHead(head))
	if err := closer.CloseItem(ctx, repo, rec.ref(), note); err != nil {
		return false, err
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
	return true, nil
}
