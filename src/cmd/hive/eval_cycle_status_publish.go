package main

import (
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
)

// statusPublisher is the slice of *dashboard.Server publishFirstListing
// touches, so it can be exercised without a live server.
type statusPublisher interface {
	BeginStatusSnapshot() uint64
	UpdateStatusIfFresh(status *dashboard.StatusPayload, buildEpoch uint64) bool
}

// publishFirstListing serves the first listing this process made as soon as it
// is in, when the board still shows the snapshot restored from disk (or none).
// The rest of that cycle runs for minutes, and until it ended every row was
// drawn from the previous process's reading (hivecommons/hive#27873). Later
// cycles publish at their end: a listing of this process is on the board.
//
// A copy is stored, because the cycle keeps working on listed; the cycle's own
// publish replaces it. stamp sets on the copy what the cycle stamps before that
// publish. A mutation racing the build drops this status, and the mutation's
// own refresh then draws the listing stored here. Returns whether a status was
// published.
func publishFirstListing(
	srv statusPublisher,
	last *atomic.Pointer[github.ActionableResult],
	listed *github.ActionableResult,
	stamp func(*github.ActionableResult),
	build func(*github.ActionableResult) *dashboard.StatusPayload,
	logger *slog.Logger,
) bool {
	if srv == nil || last == nil || listed == nil || build == nil {
		return false
	}
	if prev := last.Load(); prev != nil && prev.RestoredAt.IsZero() {
		return false
	}
	first := listed.Clone()
	// Clone shares each item's label list, and the cycle edits labels in place.
	for i := range first.Issues.Items {
		first.Issues.Items[i].Labels = slices.Clone(first.Issues.Items[i].Labels)
	}
	for _, prs := range [][]github.PullRequest{first.PRs.Items, first.PRs.Held, first.PRs.StaleDrafts, first.PRs.DraftFirst} {
		for i := range prs {
			prs[i].Labels = slices.Clone(prs[i].Labels)
		}
	}
	if stamp != nil {
		stamp(first)
	}
	publishEnumeratedSnapshot(last, first, logger)
	buildEpoch := srv.BeginStatusSnapshot()
	payload := build(last.Load())
	if payload == nil {
		return false
	}
	published := srv.UpdateStatusIfFresh(payload, buildEpoch)
	if logger != nil {
		logger.Info("first listing since the restart is on the board",
			"issues", first.Issues.Count, "prs", first.PRs.Count, "hold", first.Hold.Total,
			"listing_age", time.Since(first.GeneratedAt).Round(time.Second).String(), "published", published)
	}
	return published
}
