package github

// The covered-remainder rest for trackers (hivecommons/hive#22571).
//
// A release or port tracker is the list of work, not the work: the PRs that
// reference it deliver its items. When every item it references is
// delivered - closed, or brought by an open pull request - the workable
// remainder is empty, yet the issue kept flapping between
// stage/040-covered-by-pr (an open referencing PR covered it) and
// stage/010-actionable (the newest referencing PR merged and the
// duplicate-PR guard released the issue back to the actionable set), a
// window in which agents claimed it with nothing to do and one tracker was
// advertised as a good first issue.
//
// This producer feeds the stage engine's IssueFacts.RemainderCovered from
// the same tracker evidence the auto-close reads (trackerEvidence, cached
// per tracker): every item delivered means the issue rests at 040 whatever
// its claim ledger says. It spends its reads only where they can change the
// answer - a tracker that would otherwise derive an unclaimed stage - and
// only when the cached evidence is due, so a tracker covered by an open PR
// or happily closed costs nothing.

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/gfi"
)

// withTrackerRemainderCovered sets IssueStageInput.RemainderCovered on an
// issue that announces itself as a tracker and would otherwise derive an
// unclaimed stage, when every item the tracker references is delivered.
// The read is the auto-close's evidence read under the same per-tracker
// cache, so the two never disagree; a read failure, a closed item or an
// unreadable reference leaves the verdict false (the issue stays
// actionable, exactly as before). It runs after the auto-close, so a
// policy-gated read that just happened is reused rather than repeated.
func (c *Client) withTrackerRemainderCovered(ctx context.Context, in IssueStageInput, key string, now time.Time, logger *slog.Logger) IssueStageInput {
	if in.Held || !in.TrackerSignal || in.Children != nil || in.RemainderCovered {
		return in
	}
	// Only where the verdict can change the stage: an issue already
	// covered by an open PR derives 040 without it, a claimed one stages
	// its claim, and a filtered one is out of the pipeline for its own
	// reason.
	switch in.Bucket {
	case "", workBucketReporterTriage:
	default:
		return in
	}
	// The same exemptions the auto-close applies, so the two paths cannot
	// disagree about what a tracker is.
	if HasHoldLabel(in.Labels) || gfi.IsTracking(in.Title, in.Labels, "") {
		return in
	}
	if trackerReadDue(key, now) {
		c.refreshTrackerRemainderCovered(ctx, in, key, now, logger)
	}
	in.RemainderCovered = trackerCoveredVerdict(key)
	return in
}

// refreshTrackerRemainderCovered takes one evidence read for the tracker
// and records its covered verdict in the shared per-tracker cache. Every
// outcome that is not a readable open tracker records the verdict as false,
// so a closed or unreadable one is never read as covered.
func (c *Client) refreshTrackerRemainderCovered(ctx context.Context, in IssueStageInput, key string, now time.Time, logger *slog.Logger) {
	owner, name := c.splitRepo(in.Repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, in.Number)
	if err != nil {
		if logger != nil {
			logger.Warn("issue stage labels: tracker unreadable, remainder verdict not refreshed", "repo", in.Repo, "issue", in.Number, "error", err)
		}
		trackerSettled(key, now, "", false, false)
		return
	}
	if !strings.EqualFold(issue.GetState(), "open") || issue.IsPullRequest() {
		trackerSettled(key, now, "", false, false)
		return
	}
	if _, tracking := isTrackingIssue(issue); tracking {
		trackerSettled(key, now, "", false, false)
		return
	}
	items, explicit, err := c.trackerEvidence(ctx, owner, name, in.Number, issue.GetBody())
	if err != nil {
		if logger != nil {
			logger.Warn("issue stage labels: tracker references unreadable, remainder verdict not refreshed", "repo", in.Repo, "issue", in.Number, "error", err)
		}
		trackerSettled(key, now, "", false, false)
		return
	}
	trackerSettled(key, now, trackerEvidenceHash(items), trackerAllDone(items), trackerCovered(items, explicit, issue.GetBody()))
}

// remainderMarks carries the covered-remainder fact the sweep learned back
// onto the enumeration result the good-first-issue sweep reads next: the
// actionable payload's items, indexed once per sweep
// (hivecommons/hive#22571).
type remainderMarks struct {
	items map[string]*Issue
}

func newRemainderMarks(result *ActionableResult) remainderMarks {
	m := remainderMarks{items: map[string]*Issue{}}
	if result == nil {
		return m
	}
	for i := range result.Issues.Items {
		if it := &result.Issues.Items[i]; it.Number > 0 {
			m.items[it.Repo+"#"+strconv.Itoa(it.Number)] = it
		}
	}
	return m
}

// mark records on the payload item that the issue's workable remainder is
// empty, so the candidate the good-first-issue sweep scores carries it.
func (m remainderMarks) mark(in IssueStageInput) {
	if it := m.items[in.Repo+"#"+strconv.Itoa(in.Number)]; it != nil {
		it.RemainderCovered = true
	}
}

// trackerCovered reports whether nothing a tracker lists is left to work on:
// every item it references is delivered, and no task-list box that names no
// issue or pull request is still unticked (hivecommons/hive#26682). A
// close_when checklist (explicit) is the author's exact list and its text
// lines are already in items, so boxes outside it do not count.
func trackerCovered(items []trackerItem, explicit bool, body string) bool {
	if !trackerAllDelivered(items) {
		return false
	}
	if explicit {
		return true
	}
	for _, t := range parseTrackerTasks(body) {
		if !t.HasRef && !t.Checked {
			return false
		}
	}
	return true
}

// partialRemainderIsWork reports an issue the covered rest must not keep at
// 040: a merged pull request covered part of it and it is no tracker
// (RendersAsTracker). trackerSignal is wider than that definition (a `roadmap`
// or `audit` label is enough), and the pull requests that reference an
// ordinary issue are not the list of its work: hivecommons/crux#289 rested at
// "PR in progress" with no pull request open. What is left goes back to the
// workers, who say so when it is nothing.
func partialRemainderIsWork(title string, labels []string, body string, children *IssueChildren) bool {
	return issueHasLabel(labels, PartiallyAddressedLabel) && !RendersAsTracker(isTracker(title, labels, body), children)
}
