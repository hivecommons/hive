package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25983: the review queue was built from the last enumeration
// snapshot alone, so a PR whose head moved after that snapshot was offered at
// the stale head (a verdict for it refused as stale) or withheld as settled by
// a verdict recorded for the older head. The stage engine learns a push within
// seconds and records the head it saw (Record.ActivityHead, observed at
// Record.LastSeen), so the queue now takes each PR's head from the freshest
// source the hive knows.

// headRefreshRecord is one PR a headRefreshStore holds a 050 record for, with
// its ActivityHead set to Head.
type headRefreshRecord struct {
	repo   string
	number int
	head   string
}

// headRefreshStore returns a store whose clock reads at, holding the listed
// records.
func headRefreshStore(at time.Time, records ...headRefreshRecord) *stagelabels.Store {
	s := stagelabels.NewStore("", func() time.Time { return at })
	for _, r := range records {
		key := stagelabels.Key(r.repo, r.number)
		s.Observe(key, stagelabels.ReviewPending, "test")
		s.NoteActivity(key, stagelabels.Activity{Head: r.head, Comments: -1, Reviews: -1})
	}
	return s
}

func headRefreshActionable(generatedAt time.Time) *ActionableResult {
	opened := generatedAt.Add(-time.Hour)
	return &ActionableResult{
		GeneratedAt: generatedAt,
		PRs: PRResult{Items: []PullRequest{
			{Repo: "acme/a", Number: 1, Title: "fix: reviewed at the old head", Author: "alice", HeadSHA: "old1", CIStatus: "success", CreatedAt: opened},
			{Repo: "acme/a", Number: 2, Title: "fix: red at the old head", Author: "alice", HeadSHA: "old2", CIStatus: "failure", FailingChecks: []string{"unit"}, CreatedAt: opened},
		}},
	}
}

// A push the stage store recorded after the snapshot re-heads the row, so a
// verdict recorded for the old head no longer settles it and an unreviewed PR
// is offered at the new head, not the old one. The old head's CI facts do not
// follow the new head: the row reads pending until the next enumeration.
func TestReviewQueueFromActionable_RefreshesHeadFromStageStore(t *testing.T) {
	snapshotAt := reviewQueueTestNow.Add(-40 * time.Minute)
	pushSeenAt := reviewQueueTestNow.Add(-5 * time.Minute)
	actionable := headRefreshActionable(snapshotAt)
	store := headRefreshStore(pushSeenAt,
		headRefreshRecord{repo: "acme/a", number: 1, head: "new1"},
		headRefreshRecord{repo: "acme/a", number: 2, head: "new2"},
	)

	verdicts := review.Artifact{Items: []review.Aggregate{queueVerdict("acme/a", 1, "old1", 5)}}
	q := ReviewQueueFromActionable(actionable, ReviewQueueOptions{
		Org:        "acme",
		StageStore: store,
		Verdicts:   verdicts,
		Now:        reviewQueueTestNow,
	})

	reviewed := findEntry(t, q, "acme/a", 1)
	if reviewed.HeadSHA != "new1" {
		t.Fatalf("#1 head = %q, want the stage store's new1", reviewed.HeadSHA)
	}
	// The approve recorded for old1 must not settle the new head.
	if reviewed.Reviewed || reviewed.ConfidenceScore != nil {
		t.Fatalf("#1 settled by the old head's verdict: %+v", reviewed)
	}
	if !reviewed.SnapshotAt.Equal(snapshotAt) || !reviewed.HeadKnownAt.Equal(pushSeenAt) {
		t.Fatalf("#1 snapshot/head-known = %v/%v, want %v/%v", reviewed.SnapshotAt, reviewed.HeadKnownAt, snapshotAt, pushSeenAt)
	}
	if !hasReason(reviewed, "from a push the stage engine recorded after the snapshot") {
		t.Fatalf("#1 reasons = %v, want the head-refresh line", reviewed.Reasons)
	}

	unreviewed := findEntry(t, q, "acme/a", 2)
	if unreviewed.HeadSHA != "new2" {
		t.Fatalf("#2 head = %q, want the stage store's new2 (not the stale old2)", unreviewed.HeadSHA)
	}
	if unreviewed.Reviewed {
		t.Fatalf("#2 settled without any verdict: %+v", unreviewed)
	}
	if unreviewed.CIState != ReviewQueueCIPending || unreviewed.ReviewState == ReviewQueueStateReworkRequired {
		t.Fatalf("#2 CI = %q/%q, want the old head's red dropped for pending", unreviewed.CIState, unreviewed.ReviewState)
	}
	if !unreviewed.HeadKnownAt.Equal(pushSeenAt) {
		t.Fatalf("#2 head_known_at = %v, want %v", unreviewed.HeadKnownAt, pushSeenAt)
	}

	// The shared snapshot is not mutated by the refresh.
	if actionable.PRs.Items[0].HeadSHA != "old1" || actionable.PRs.Items[1].HeadSHA != "old2" {
		t.Fatalf("actionable heads mutated: %q %q", actionable.PRs.Items[0].HeadSHA, actionable.PRs.Items[1].HeadSHA)
	}
}

// The store's head is used only when the store observed it after the snapshot
// was generated: a snapshot newer than the last stage pass keeps its own head,
// and its verdicts keep settling it.
func TestReviewQueueFromActionable_NoRefreshWhenStoreOlderThanSnapshot(t *testing.T) {
	snapshotAt := reviewQueueTestNow.Add(-5 * time.Minute)
	pushSeenAt := reviewQueueTestNow.Add(-40 * time.Minute)
	actionable := headRefreshActionable(snapshotAt)
	store := headRefreshStore(pushSeenAt, headRefreshRecord{repo: "acme/a", number: 1, head: "new1"})

	verdicts := review.Artifact{Items: []review.Aggregate{queueVerdict("acme/a", 1, "old1", 5)}}
	q := ReviewQueueFromActionable(actionable, ReviewQueueOptions{
		Org:        "acme",
		StageStore: store,
		Verdicts:   verdicts,
		Now:        reviewQueueTestNow,
	})

	entry := findEntry(t, q, "acme/a", 1)
	if entry.HeadSHA != "old1" {
		t.Fatalf("head = %q, want the snapshot's own old1", entry.HeadSHA)
	}
	if !entry.Reviewed || entry.ConfidenceScore == nil || *entry.ConfidenceScore != 5 {
		t.Fatalf("old-head verdict no longer settles the snapshot head: %+v", entry)
	}
	if !entry.HeadKnownAt.Equal(snapshotAt) {
		t.Fatalf("head_known_at = %v, want the snapshot time %v", entry.HeadKnownAt, snapshotAt)
	}
}

// A record with the snapshot's head, no record at all, no store, or no
// snapshot time to compare against, all leave the queue exactly as it was.
func TestReviewQueueFromActionable_RefreshRequiresDifferentLaterHead(t *testing.T) {
	snapshotAt := reviewQueueTestNow.Add(-40 * time.Minute)
	pushSeenAt := reviewQueueTestNow.Add(-5 * time.Minute)

	sameHead := headRefreshStore(pushSeenAt, headRefreshRecord{repo: "acme/a", number: 1, head: "old1"})
	otherPR := headRefreshStore(pushSeenAt, headRefreshRecord{repo: "acme/a", number: 7, head: "new7"})

	cases := []struct {
		name string
		opts ReviewQueueOptions
	}{
		{name: "same head", opts: ReviewQueueOptions{Org: "acme", StageStore: sameHead}},
		{name: "no record for the PR", opts: ReviewQueueOptions{Org: "acme", StageStore: otherPR}},
		{name: "no store", opts: ReviewQueueOptions{Org: "acme"}},
	}
	for _, tc := range cases {
		actionable := headRefreshActionable(snapshotAt)
		q := ReviewQueueFromActionable(actionable, tc.opts)
		entry := findEntry(t, q, "acme/a", 1)
		if entry.HeadSHA != "old1" || entry.CIState != ReviewQueueCIGreen {
			t.Fatalf("%s: entry = %q/%q, want the untouched snapshot row old1/green", tc.name, entry.HeadSHA, entry.CIState)
		}
		if !entry.HeadKnownAt.Equal(snapshotAt) {
			t.Fatalf("%s: head_known_at = %v, want the snapshot time %v", tc.name, entry.HeadKnownAt, snapshotAt)
		}
	}

	// A zero snapshot time cannot be proven older than the store's
	// observation, so nothing is refreshed on its say-so.
	actionable := headRefreshActionable(time.Time{})
	q := ReviewQueueFromActionable(actionable, ReviewQueueOptions{Org: "acme", StageStore: sameHead})
	if entry := findEntry(t, q, "acme/a", 1); entry.HeadSHA != "old1" {
		t.Fatalf("zero snapshot time: head = %q, want old1", entry.HeadSHA)
	}
}
